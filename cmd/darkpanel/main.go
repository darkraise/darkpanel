// Command darkpanel is the Darkpanel controller, agent and CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/controller/listen"
	"github.com/darkraise/darkpanel/internal/controller/server"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/install"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/registry"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/internal/update/trustedkeys"
	"github.com/darkraise/darkpanel/web"
)

// startupCancelled turns the cancellation of a command that was still starting
// into a clean stop. The service units count exit status 0, and 70 through
// SuccessExitStatus=, as success; any other exit is a failure that systemd
// restarts and, once the start limit is reached, answers with the rollback
// service through OnFailure=. So a stop signal that arrives during startup
// must exit 0: it is a stop, not a failure. Both conditions
// are needed: a cancellation error from another context, or a real failure
// after the signal, still exits 1.
func startupCancelled(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// stopTimeout is how long serve and agent run may take to end once they were
// asked to. systemd kills a service that has not ended TimeoutStopSec after that
// and calls it a failure, which starts the rollback service. Tests shorten it.
var stopTimeout = 8 * time.Second

// endInTime runs a service and returns its error. One that has not ended
// stopTimeout after ctx did ends with the process, which is a stop and no
// failure: the next start finds what still ran as after a power cut.
func endInTime(ctx context.Context, log *slog.Logger, service func() error) error {
	ended := make(chan error, 1)
	go func() { ended <- service() }()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-ended:
		return err
	case <-time.After(stopTimeout):
		log.Warn("Something still ran when this process was asked to stop, and was cut off. The next start takes it up.", "after", stopTimeout)
		return nil
	}
}

// serveRun runs the server for serve; tests replace it.
var serveRun = server.Run

// geteuid is the effective uid serve checks; tests replace it.
var geteuid = os.Geteuid

// trustedKeys lists the release keys version and selftest report; tests
// replace it.
var trustedKeys = trustedkeys.Keys

// The harness's faulty builds set these in init (harness_broken.go,
// harness_crash.go); they are zero in every other build.
var (
	healthStatus   string // serve's /healthz status; empty is ok
	neverConnected bool   // agent run's Hello never reports a live session
	crashAtStart   bool   // serve and agent run exit at once
)

// errCrashAtStart is how a harnesscrash build's services exit.
var errCrashAtStart = errors.New("harnesscrash: exiting at start")

type versionInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Go      string `json:"go"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	UI      bool   `json:"ui"`
	// TestBuild and TrustedKeys are what the release workflow checks before
	// it publishes a binary.
	TestBuild   bool     `json:"testBuild"`
	TrustedKeys []string `json:"trustedKeys"`
}

func currentVersion() versionInfo {
	ids := []string{}
	for _, k := range trustedKeys() {
		ids = append(ids, k.ID)
	}
	return versionInfo{
		Version: buildinfo.Version,
		Commit:  buildinfo.Commit,
		Go:      runtime.Version(),
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,
		// Reading web.Dist here is what keeps the UI in the binary: the linker
		// drops an embed.FS that no reachable code reads.
		UI:          uiEmbedded(web.Dist),
		TestBuild:   trustedkeys.TestBuild(),
		TrustedKeys: ids,
	}
}

func uiEmbedded(dist fs.FS) bool {
	_, err := fs.Stat(dist, "dist/index.html")
	return err == nil
}

// newRoot returns the command tree: the commands generated from
// registry.Build() plus the hand-written serve, version, selftest, agent,
// update, system and uninstall; update adopts the generated update and
// rollout commands, and system adopts the system module's commands.
func newRoot(opts cli.Options) (*cobra.Command, error) {
	reg, err := registry.Build()
	if err != nil {
		return nil, err
	}
	opts.Registry = reg
	opts.Commands = []*cobra.Command{
		newServeCmd(), newVersionCmd(), newSelftestCmd(), newAgentCmd(), newUpdateCmd(), newSystemCmd(), newUninstallCmd(),
	}
	opts.Adopt = map[string][]string{"update": updateActions}
	opts.AdoptModules = []string{"system"}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	opts.LocalFallbacks = map[string]cli.LocalFallback{update.ActionRollback: rollbackFallback(stderr)}
	opts.SelectPaths = selectPaths
	root, err := cli.NewRoot(opts)
	if err != nil {
		return nil, err
	}
	addRootFlags(root)
	if err := addDirectRollback(root); err != nil {
		return nil, err
	}
	return root, nil
}

// serviceCommands are the processes that stay up.
var serviceCommands = [][]string{{"serve"}, {"agent", "run"}, {"agent", "task"}, {"agent", "backup"}}

// commandTree returns the command tree for the command line args: newRoot's,
// or for a service only the services' own commands. A service would hold the
// tree with every generated command until it ends, at the cost of megabytes
// (TestFootprint).
func commandTree(args []string, opts cli.Options) (*cobra.Command, error) {
	if !slices.ContainsFunc(serviceCommands, func(c []string) bool {
		return len(args) >= len(c) && slices.Equal(args[:len(c)], c)
	}) {
		return newRoot(opts)
	}
	var err error
	if opts.Registry, err = core.NewRegistry(); err != nil {
		return nil, err
	}
	opts.Commands = []*cobra.Command{newServeCmd(), newAgentCmd()}
	opts.SelectPaths = selectPaths
	root, err := cli.NewRoot(opts)
	if err != nil {
		return nil, err
	}
	addRootFlags(root)
	return root, nil
}

func newVersionCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the version, commit, Go version and platform",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return writeVersion(cmd.OutOrStdout(), currentVersion(), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the version as a JSON object")
	return cmd
}

func newServeCmd() *cobra.Command {
	var (
		dev            bool
		embeddedAgent  bool
		listenFlags    []string
		agentFlags     []string
		agentAdvertise string
		specs          []listen.Spec
		agentListen    []netip.AddrPort
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the controller",
		Args:  cobra.NoArgs,
		// cli marks only RunE errors as run errors, so these refusals of the
		// command line exit 2 like cobra's own flag errors.
		PreRunE: func(*cobra.Command, []string) error {
			var err error
			if specs, err = listen.ParseSpecs(listenFlags); err != nil {
				return err
			}
			if agentListen, err = listen.ParseAgentListen(agentFlags); err != nil {
				return err
			}
			if agentAdvertise != "" {
				if err := install.CheckAgentAddress(agentAdvertise); err != nil {
					return err
				}
			}
			if embeddedAgent && !dev {
				return errors.New("--embedded-agent runs the M1 in-process agent and needs --dev")
			}
			if embeddedAgent && len(agentListen) > 0 {
				return errors.New("--agent-listen does not apply with --embedded-agent, which opens no agent listener")
			}
			// Run as root, serve would create controller files that the
			// darkpanel user's unit could not open afterwards.
			if !dev && geteuid() == 0 {
				return errors.New("serve runs as the darkpanel user in production; start it with systemctl start darkpanel-controller, or add --dev to use per-user development paths")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if crashAtStart {
				return errCrashAtStart
			}
			p, err := selectPaths(cmd, dev)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// Releasing the signals once shutdown starts lets a second
			// interrupt end a shutdown that hangs.
			context.AfterFunc(ctx, stop)
			log := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
			keepSmall(ctx, log)
			return endInTime(ctx, log, func() error {
				return startupCancelled(ctx, serveRun(ctx, server.Options{
					Paths: p, Listen: specs, Dev: dev, Log: log,
					EmbeddedAgent: embeddedAgent, AgentListen: agentListen, AgentAdvertise: agentAdvertise,
					HealthStatus: healthStatus,
				}))
			})
		},
	}
	cmd.Flags().BoolVar(&dev, "dev", false, "use per-user development paths under $XDG_STATE_HOME/darkpanel-dev")
	cmd.Flags().StringArrayVar(&listenFlags, "listen", nil,
		"listener to open instead of the defaults (repeatable): loopback, tailscale, https://<ip>:<port> or http://<ip>:<port>")
	cmd.Flags().StringArrayVar(&agentFlags, "agent-listen", nil,
		"extra address of this host for the agent listener, <ip>:<port> (repeatable); 127.0.0.1:7443 and the Tailscale addresses are always bound")
	cmd.Flags().StringVar(&agentAdvertise, "agent-advertise", "",
		"<host>:<port> that enrollment tokens tell agents to connect to when the request names none")
	cmd.Flags().BoolVar(&embeddedAgent, "embedded-agent", false,
		"run the M1 in-process agent over this user's agent database instead of the agent listener (needs --dev)")
	return cmd
}

// keepSmall keeps a service that stays up small until ctx ends. It serves without.
func keepSmall(ctx context.Context, log *slog.Logger) {
	if err := platform.DisableHugePages(); err != nil {
		log.Warn("The service may use more memory than it needs.", "error", err)
	}
	go platform.KeepSmall(ctx, log)
}

func writeVersion(w io.Writer, v versionInfo, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(v)
	}
	_, err := fmt.Fprintf(w, "darkpanel %s (commit %s, %s, %s/%s)\n", v.Version, v.Commit, v.Go, v.OS, v.Arch)
	return err
}

// run executes the command line args and returns the process exit code
// (spec section 15). Nil fields of opts are the process's own.
func run(args []string, opts cli.Options) int {
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	root, err := commandTree(args, opts)
	if err != nil {
		cli.PrintError(stderr, err)
		return cli.ExitError
	}
	root.SetArgs(args)
	if err := root.ExecuteContext(context.Background()); err != nil {
		cli.PrintError(stderr, err)
		return cli.ExitCode(err)
	}
	return cli.ExitOK
}

func main() {
	os.Exit(run(os.Args[1:], cli.Options{}))
}
