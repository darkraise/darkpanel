package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/agent/api"
	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/controller/listen"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/install"
	"github.com/darkraise/darkpanel/internal/modules"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/platform"
)

// runInstall and runInstallCheck are system install's installer, without and
// with --check; tests replace them.
var (
	runInstall      = install.Install
	runInstallCheck = install.Check
)

// joinTailnet is the agent role's tailnet join; tests replace it.
var joinTailnet = tailscale.Join

// socketRequestTimeout bounds one request on the controller socket, as the
// CLI's own socket client does.
const socketRequestTimeout = 90 * time.Second

// agentHelloTimeout bounds the hello that tells whether the agent already
// holds a live controller session.
const agentHelloTimeout = 10 * time.Second

func newSystemCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "system",
		Short: "Install system services and manage packages, reboots and Docker",
		RunE:  runGroup,
	}
	cmd.AddCommand(newSystemInstallCmd())
	return cmd
}

// interfaceAddrs lists this host's interface addresses, unmapped.
var interfaceAddrs = func() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out, nil
}

// checkWebListen refuses --web-listen values system install cannot write:
// any for a role other than the controller, any serve would refuse, and an
// address this host lacks, such as the public address of a NAT in front of
// it.
func checkWebListen(role install.Role, webPort uint16, values []string) error {
	if len(values) == 0 {
		return nil
	}
	if role != install.RoleController {
		return errors.New("--web-listen is for the controller role")
	}
	if err := install.CheckWebListen(webPort, values); err != nil {
		return err
	}
	have, err := interfaceAddrs()
	if err != nil {
		return fmt.Errorf("read this host's addresses: %w", err)
	}
	specs, err := listen.ParseSpecs(values)
	if err != nil {
		return err
	}
	for _, s := range specs {
		// Linux binds all of 127.0.0.0/8, but the interface list names only
		// 127.0.0.1.
		if a := s.Addr.Addr(); !a.IsLoopback() && !slices.Contains(have, a) {
			return fmt.Errorf("--web-listen: %s is not an address of this host; behind NAT, give the server's own address", a)
		}
		// The controller runs as the darkpanel user, without the capability to
		// bind a privileged port, so such a listener would never bind.
		if port := s.Addr.Port(); port < 1024 {
			return fmt.Errorf("--web-listen: port %d needs root to bind and the controller runs as darkpanel; use port 1024 or higher, such as 8080", port)
		}
	}
	return nil
}

func newSystemInstallCmd() *cobra.Command {
	var (
		roleFlag       string
		role           install.Role
		agentListen    []string
		agentAdvertise string
		webListen      []string
		webPort        uint16
		check          bool
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install or repair the controller or agent role on this host",
		Long: "Install or repair the controller or agent role on this host: directories, users, keys, units, " +
			"enrollment and the started services. Rerun it to finish or repair an install. For the agent role " +
			"the enrollment token or bootstrap bundle is read from standard input when it is not a terminal; " +
			"install.sh pipes it. A bootstrap bundle joins this host to the tailnet before it enrolls.",
		Args: cobra.NoArgs,
		// cli marks only RunE errors as run errors, so these refusals of the
		// command line exit 2 like cobra's own flag errors.
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			var err error
			if role, err = install.ParseRole(roleFlag); err != nil {
				return err
			}
			if role != install.RoleController && (len(agentListen) > 0 || agentAdvertise != "") {
				return errors.New("--agent-listen and --agent-advertise are for the controller role")
			}
			addrs := slices.Clone(agentListen)
			if agentAdvertise != "" {
				addrs = append(addrs, agentAdvertise)
			}
			for _, a := range addrs {
				if err := install.CheckAgentAddress(a); err != nil {
					return err
				}
			}
			if role != install.RoleController && (webPort != 0 || check) {
				return errors.New("--web-port and --check are for the controller role")
			}
			if cmd.Flags().Changed("web-port") && webPort < 1024 {
				return errors.New("--web-port: want a port from 1024 to 65535")
			}
			if err := checkWebListen(role, webPort, webListen); err != nil {
				return err
			}
			if geteuid() != 0 {
				return errors.New("system install runs as root; run it with sudo")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			var token string
			if in := cmd.InOrStdin(); role == install.RoleAgent && !stdinTerminal(in) {
				data, err := io.ReadAll(io.LimitReader(in, maxStdinToken+1))
				if err != nil {
					return fmt.Errorf("read the token from standard input: %w", err)
				}
				if len(data) > maxStdinToken {
					return errors.New("standard input is larger than an enrollment token")
				}
				token = strings.TrimSpace(string(data))
			}
			sd, err := newSystemd(cmd.Context())
			if err != nil {
				return err
			}
			l := installLayout()
			cfg := install.Config{
				Layout: l, Role: role, AgentListen: agentListen, AgentAdvertise: agentAdvertise,
				WebListen: webListen, WebPort: webPort, Token: token,
				Modules: manifests(modules.All()), BinaryVersion: buildinfo.Version,
				Systemd: sd, Exec: platform.NewRunner(platform.ProductionRules()), Users: install.SystemUsers{},
				Agent: installAgent{socket: l.Paths.AgentSocket, tlsDir: l.Paths.AgentTLSDir},
				Clock: core.SystemClock{}, Out: cmd.OutOrStdout(),
			}
			switch role {
			case install.RoleController:
				cfg.Controller = newSocketController(l.Paths.ControllerSocket)
			case install.RoleAgent:
				cfg.Tailnet = installTailnet{dbPath: l.Paths.AgentDB(), modules: cfg.Modules, out: cmd.OutOrStdout()}
			}
			if check {
				if err = runInstallCheck(cmd.Context(), cfg); err == nil {
					_, err = fmt.Fprintln(cmd.OutOrStdout(), "The controller can listen on its addresses; nothing was changed.")
				}
			} else {
				err = runInstall(cmd.Context(), cfg)
			}
			return errors.Join(err, sd.Close())
		},
	}
	cmd.Flags().StringVar(&roleFlag, "role", "", "controller or agent")
	cmd.Flags().StringArrayVar(&agentListen, "agent-listen", nil,
		"controller role: extra address of this host for the agent listener, <ip>:<port> (repeatable)")
	cmd.Flags().StringArrayVar(&webListen, "web-listen", nil,
		"controller role: plain-HTTP or HTTPS web listener on an address of this host, http://<ip>:<port> or https://<ip>:<port> (repeatable)")
	cmd.Flags().Uint16Var(&webPort, "web-port", 0,
		"controller role: `port` of the web UI on 127.0.0.1 and [::1] (default the one this host uses already, else 8080)")
	cmd.Flags().BoolVar(&check, "check", false,
		"controller role: only check that the controller can listen on its addresses, and change nothing")
	cmd.Flags().StringVar(&agentAdvertise, "agent-advertise", "",
		"controller role: <host>:<port> that enrollment tokens tell agents to connect to")
	return cmd
}

func manifests(mods []core.Module) []core.Manifest {
	out := make([]core.Manifest, 0, len(mods))
	for _, m := range mods {
		out = append(out, m.Manifest())
	}
	return out
}

// socketController is install.Controller over the controller socket, whose
// peer credentials are the authentication.
type socketController struct {
	client *http.Client
}

func newSocketController(path string) socketController {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, "unix", path)
		if err != nil {
			return nil, fmt.Errorf("controller socket %s: %w", path, err)
		}
		return c, nil
	}}
	return socketController{client: &http.Client{Transport: tr, Timeout: socketRequestTimeout}}
}

func (c socketController) Healthy(ctx context.Context) error {
	var health struct {
		Status string `json:"status"`
	}
	if err := c.do(ctx, http.MethodGet, "/healthz", nil, &health); err != nil {
		return err
	}
	if health.Status != "ok" {
		return fmt.Errorf("the controller reports status %q", health.Status)
	}
	return nil
}

// EnrollLocal plans core.host.enroll-local and applies it with the plan's
// confirmation phrase: the action is irreversible, and the installer stands
// for the operator who would type it.
func (c socketController) EnrollLocal(ctx context.Context) (string, error) {
	const route = "/api/v1/actions/core.host.enroll-local/v1/"
	var plan struct {
		PlanID       string  `json:"planId"`
		Confirmation *string `json:"confirmation"`
	}
	if err := c.do(ctx, http.MethodPost, route+"plan", map[string]any{"input": map[string]any{}}, &plan); err != nil {
		return "", err
	}
	apply := struct {
		PlanID       string `json:"planId"`
		Confirmation string `json:"confirmation"`
	}{PlanID: plan.PlanID}
	if plan.Confirmation != nil {
		apply.Confirmation = *plan.Confirmation
	}
	var change struct {
		State  string `json:"state"`
		Output struct {
			Token string `json:"token"`
		} `json:"output"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := c.do(ctx, http.MethodPost, route+"apply", apply, &change); err != nil {
		return "", err
	}
	switch {
	case change.Error != nil:
		return "", fmt.Errorf("core.host.enroll-local %s: %s (%s)", change.State, change.Error.Message, change.Error.Code)
	case change.Output.Token == "":
		return "", fmt.Errorf("core.host.enroll-local %s without a token", change.State)
	}
	return change.Output.Token, nil
}

// do sends body as JSON (nil sends none) and decodes a 2xx answer into out;
// any other answer fails with the problem's detail and code.
func (c socketController) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://controller"+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		var p struct {
			Detail string `json:"detail"`
			Code   string `json:"code"`
		}
		if json.Unmarshal(data, &p) == nil && p.Detail != "" {
			return fmt.Errorf("%s %s: %s (%s)", method, path, p.Detail, p.Code)
		}
		return fmt.Errorf("%s %s: %s", method, path, resp.Status)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// installAgent is install.Agent over this host's agent. Its Check asks the
// running agent first: a handshake beside a live session would replace that
// session, taking the host offline for a moment on every installer rerun.
type installAgent struct {
	socket string
	tlsDir string
}

func (a installAgent) Check(ctx context.Context) (install.CheckResult, error) {
	helloCtx, cancel := context.WithTimeout(ctx, agentHelloTimeout)
	defer cancel()
	client := api.NewClient(api.ClientConfig{Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", a.socket)
	}})
	if h, err := client.Hello(helloCtx); err == nil && h.ControllerConnected != nil && *h.ControllerConnected {
		return install.CheckAccepted, nil
	}
	return daemonCheck(ctx, a.tlsDir)
}

func (a installAgent) Enroll(ctx context.Context, token string) error {
	_, err := daemonEnroll(ctx, a.tlsDir, token)
	return err
}

// installTailnet is install.TailnetJoiner over the tailscale module, writing
// to the agent database the installer has migrated.
type installTailnet struct {
	dbPath  string
	modules []core.Manifest
	out     io.Writer
}

func (j installTailnet) Join(ctx context.Context, authKey string) error {
	db, err := store.Open(ctx, j.dbPath)
	if err != nil {
		return fmt.Errorf("open agent.db: %w", err)
	}
	deps := tailscale.JoinDeps{
		Exec: platform.NewRunner(platform.ProductionRules()),
		Files: platform.NewFiles(platform.FilesConfig{
			Owned: platform.OwnedPaths(j.modules), Ownership: platform.NewOwnership(db), Clock: core.SystemClock{},
		}),
		DB:    db,
		Clock: core.SystemClock{},
		Out:   j.out,
	}
	_, err = joinTailnet(ctx, deps, authKey)
	return errors.Join(err, db.Close())
}
