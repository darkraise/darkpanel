package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/agent/daemon"
	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/core/secret"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// The WireGuard commands' seams; tests replace them.
var (
	wireguardUp      = wireguard.Up
	wireguardDown    = wireguard.Down
	agentCredentials = daemon.LoadCredentials
)

// newAgentWireGuardCmd is the commands that the unit of a WireGuard network
// runs: up at boot and down at a stop. They open no database, because the
// agent starts after them. An operator starts and stops the unit instead.
func newAgentWireGuardCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "wireguard",
		Short:  "Bring the interface of a WireGuard network up or down",
		Hidden: true,
		RunE:   runGroup,
	}
	cmd.AddCommand(
		newAgentWireGuardStepCmd("up", "Make the interface of a network from this host's record of it", wireguardFromRecord),
		newAgentWireGuardStepCmd("down", "Take the interface of a network down", func(ctx context.Context, _ *cobra.Command, name string, log *slog.Logger) error {
			return wireguardDown(ctx, name, log)
		}),
	)
	return cmd
}

// wireguardFromRecord opens what Up needs of the agent: its key, which is not
// made anew when it is missing, and its certificate, which names the host.
func wireguardFromRecord(ctx context.Context, cmd *cobra.Command, name string, log *slog.Logger) error {
	p, err := selectPaths(cmd, false)
	if err != nil {
		return err
	}
	key, err := secret.LoadKey(p.AgentKey)
	if err != nil {
		return err
	}
	sealer, err := secret.NewSealer(key)
	if err != nil {
		return err
	}
	creds, err := agentCredentials(p.AgentTLSDir)
	if err != nil {
		return err
	}
	return wireguardUp(ctx, name, wireguard.Host{ID: creds.HostID(), Sealer: sealer, Log: log})
}

func newAgentWireGuardStepCmd(verb, short string, step func(ctx context.Context, cmd *cobra.Command, name string, log *slog.Logger) error) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <network>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		PreRunE: func(*cobra.Command, []string) error {
			if geteuid() != 0 {
				return errors.New("agent wireguard " + verb + " runs as root")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if !mesh.ValidName(args[0]) {
				return cli.ExitWith(cli.ExitUsage, fmt.Errorf("network %q: want up to 12 lower-case letters, digits and hyphens, starting with a letter and not ending with a hyphen", args[0]))
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return step(ctx, cmd, args[0], slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)))
		},
	}
}
