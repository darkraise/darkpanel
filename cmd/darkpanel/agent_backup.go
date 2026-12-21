package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/agent/daemon"
	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The backup commands' seams; tests replace them.
var (
	backupRun    = backups.Run
	backupFinish = backups.Finish
	backupPoke   = pokeAgent
)

// backupSlug is a plan name, as backups.plan.create takes it.
var backupSlug = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,39}$`)

// newAgentBackupCmd is the commands a backup plan's units run (spec 1.4):
// run takes one backup in the plan's service, finish is its ExecStopPost.
// The units start them; an operator never runs them.
func newAgentBackupCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "backup",
		Short:  "Run a backup plan in its own unit",
		Hidden: true,
		RunE:   runGroup,
	}
	cmd.AddCommand(newAgentBackupStepCmd("run", "Take one backup of a plan and record it", func(ctx context.Context, d backups.RunDeps, slug string) error {
		rec, err := backupRun(ctx, d, slug)
		if err != nil {
			return err
		}
		if rec.State == backups.RunFailed {
			return fmt.Errorf("backup of plan %s failed: %s: %s", slug, rec.ErrorCode, rec.Cause)
		}
		return nil
	}), newAgentBackupStepCmd("finish", "Put back what a backup run of a plan left changed", backupFinish))
	return cmd
}

func newAgentBackupStepCmd(name, short string, step func(ctx context.Context, d backups.RunDeps, slug string) error) *cobra.Command {
	var dev bool
	cmd := &cobra.Command{
		Use:     name + " <plan>",
		Short:   short,
		Args:    cobra.ExactArgs(1),
		PreRunE: requireRoot("backup "+name, &dev),
		RunE: func(cmd *cobra.Command, args []string) error {
			slug := args[0]
			if !backupSlug.MatchString(slug) {
				return cli.ExitWith(cli.ExitUsage, fmt.Errorf("plan %q: want lower case letters, digits and hyphens, at most 40", slug))
			}
			p, err := selectPaths(cmd, dev)
			if err != nil {
				return err
			}
			// systemd stops the unit with SIGTERM at its timeout; the run
			// still records how it ended.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
			host, err := openAgent(ctx, p, log)
			if err != nil {
				return err
			}
			var hostID string
			switch c, err := daemon.LoadCredentials(p.AgentTLSDir); {
			case err == nil:
				hostID = c.HostID()
			case !errors.Is(err, daemon.ErrNotEnrolled):
				log.Warn("backup: read the agent's credentials", "error", err)
			}
			hostName, _ := os.Hostname()
			docker := dockerapi.New(dockerapi.DefaultSocket)
			defer docker.Close()
			d := backups.RunDeps{
				DB: host.DB, Sealer: host.Sealer, Exec: platform.NewRunner(platform.ProductionRules()), Docker: docker,
				Tools: platform.NewTools(), Clock: core.SystemClock{}, HostID: hostID, HostName: hostName, Lock: backups.HostLock,
			}
			stepErr := step(ctx, d, slug)
			if name == "run" {
				// Reads refresh on the agent's next look; a lost poke loses
				// nothing.
				if err := backupPoke(ctx, p.AgentSocket); err != nil {
					log.Warn("backup: poke the agent", "error", err)
				}
			}
			return errors.Join(stepErr, host.Close())
		},
	}
	addDevFlag(cmd, &dev)
	return cmd
}

// pokeAgent tells the agent on socket that a run recorded its outcome.
func pokeAgent(ctx context.Context, socket string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}}
	defer c.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent"+daemon.BackupsPokePath, nil)
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("the agent answered %s", res.Status)
	}
	return nil
}
