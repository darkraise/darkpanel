package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/oklog/ulid/v2"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
)

// addConnFlags adds the flags that choose the server: --socket and --dev
// for break-glass commands, which use the controller socket (spec section
// 14), --url for every other; and --host for agent-side commands.
func addConnFlags(cmd *cobra.Command, breakGlass, agent bool) {
	if breakGlass {
		cmd.Flags().String("socket", "", "controller socket path (default: the production path, or the development path with --dev)")
		cmd.Flags().Bool("dev", false, "use the development controller socket under $XDG_RUNTIME_DIR or $XDG_STATE_HOME")
	} else {
		cmd.Flags().String("url", "", "API URL (default: $"+EnvURL+", then the config file, then this host's controller, "+DefaultURL+" unless it was installed with another port)")
	}
	if agent {
		cmd.Flags().String("host", "", "host id or name; may be omitted when there is exactly one host")
	}
}

// socketAccess is access(2). It is a variable so tests can refuse it.
var socketAccess = unix.Access

// connect returns the client cmd's connection flags choose. It refuses who may
// not use the controller socket, so call it before asking for a secret.
func (a *app) connect(cmd *cobra.Command) (*client, error) {
	if cmd.Flags().Lookup("socket") != nil {
		path, _ := cmd.Flags().GetString("socket")
		if path == "" {
			dev, _ := cmd.Flags().GetBool("dev")
			p, err := a.opts.SelectPaths(cmd, dev)
			if err != nil {
				return nil, err
			}
			path = p.ControllerSocket
		}
		if err := socketAccess(path, unix.W_OK); errors.Is(err, fs.ErrPermission) {
			return nil, usagef("only root on the controller's host may run %s; run it with sudo", cmd.CommandPath())
		}
		return newSocketClient(path), nil
	}
	u, _ := cmd.Flags().GetString("url")
	return connectNetwork(u, a.opts.Getenv, a.opts.UserHomeDir, a.opts.LocalURL, cmd.ErrOrStderr())
}

// actionPath is the API path of op on def: under the host for an
// agent-side action, without one for a controller-side action.
func actionPath(def core.ActionDef, hostID, op string) string {
	tail := fmt.Sprintf("/actions/%s/v%d/%s", url.PathEscape(def.Spec.Name), def.Spec.Version, op)
	if def.Spec.Side == core.SideAgent {
		return "/api/v1/hosts/" + url.PathEscape(hostID) + tail
	}
	return "/api/v1" + tail
}

// hostRef is the part of core.host.list's Host the CLI reads.
type hostRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// listHosts returns the hosts of core.host.list.
func listHosts(ctx context.Context, c *client) ([]hostRef, error) {
	var resp struct {
		Output struct {
			Hosts []hostRef `json:"hosts"`
		} `json:"output"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/actions/core.host.list/v1/read", map[string]any{"input": map[string]any{}}, &resp); err != nil {
		return nil, err
	}
	return resp.Output.Hosts, nil
}

// resolveHost returns the id of the host --host names, by id or name, or
// of the only host when want is empty (spec section 15).
func resolveHost(ctx context.Context, c *client, want string) (string, error) {
	hosts, err := listHosts(ctx, c)
	if err != nil {
		return "", err
	}
	return pickHost(hosts, want)
}

// pickHost is resolveHost among hosts.
func pickHost(hosts []hostRef, want string) (string, error) {
	var listed []string
	for _, h := range hosts {
		listed = append(listed, h.ID+" ("+h.Name+")")
	}
	if want == "" {
		switch len(hosts) {
		case 0:
			return "", fmt.Errorf("the controller lists no hosts")
		case 1:
			return hosts[0].ID, nil
		}
		return "", usagef("there are %d hosts; choose one with --host: %s", len(hosts), strings.Join(listed, ", "))
	}
	var named []string
	for _, h := range hosts {
		if h.ID == want {
			return h.ID, nil
		}
		if h.Name == want {
			named = append(named, h.ID)
		}
	}
	switch len(named) {
	case 0:
		return "", usagef("no host %q; hosts: %s", want, strings.Join(listed, ", "))
	case 1:
		return named[0], nil
	}
	return "", usagef("several hosts are named %q; give the host id: %s", want, strings.Join(named, ", "))
}

// hostFlag is cmd's --host, "" when it was left out. An empty one is an unset
// variable of a script, which must not act on whatever host there is.
func hostFlag(cmd *cobra.Command) (string, error) {
	want, _ := cmd.Flags().GetString("host")
	if want == "" && cmd.Flags().Changed("host") {
		return "", usagef("--host is empty; give a host id or name, or leave it out")
	}
	return want, nil
}

// hostFor resolves cmd's --host for an agent-side action; a
// controller-side action has no host.
func hostFor(cmd *cobra.Command, c *client, side core.Side) (string, error) {
	if side != core.SideAgent {
		return "", nil
	}
	want, err := hostFlag(cmd)
	if err != nil {
		return "", err
	}
	return resolveHost(cmd.Context(), c, want)
}

// hostFields are the fields with which a controller-side action takes the ids of
// hosts.
var hostFields = []string{"hostId", "serverHostId", "hostIds", "hosts", "placeId", "agents"}

// hostIDs is input with the ids of the hosts that its hostFields name. A value
// that can be an id is left to the controller.
func hostIDs(ctx context.Context, c *client, side core.Side, input json.RawMessage) (json.RawMessage, error) {
	if side == core.SideAgent {
		return input, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(input, &obj); err != nil {
		return nil, fmt.Errorf("cli: read the input: %w", err)
	}
	var hosts []hostRef
	for _, field := range hostFields {
		var one string
		var many []string
		if json.Unmarshal(obj[field], &one) == nil {
			many = []string{one}
		} else if json.Unmarshal(obj[field], &many) != nil {
			continue
		}
		named := false
		for i, want := range many {
			if _, err := ulid.ParseStrict(want); err == nil || want == "" {
				continue
			}
			if hosts == nil {
				var err error
				if hosts, err = listHosts(ctx, c); err != nil {
					return nil, err
				}
			}
			id, err := pickHost(hosts, want)
			if err != nil {
				return nil, err
			}
			many[i], named = id, true
		}
		if !named {
			continue
		}
		var err error
		if obj[field][0] == '"' {
			obj[field], err = json.Marshal(many[0])
		} else {
			obj[field], err = json.Marshal(many)
		}
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(obj)
}

// runRead runs a read action and shows its output; with --local the agent
// socket runs it.
func (a *app) runRead(cmd *cobra.Command, def core.ActionDef, fields []inputField, secrets []string) error {
	local, err := a.useLocal(cmd)
	if err != nil {
		return err
	}
	input, err := collectInput(cmd, fields, a.term, checkKnown(def))
	if err != nil {
		return err
	}
	if local {
		return a.localRead(cmd, def, input, secrets)
	}
	c, err := a.connect(cmd)
	if err != nil {
		return err
	}
	host, err := hostFor(cmd, c, def.Spec.Side)
	if err != nil {
		return err
	}
	if input, err = hostIDs(cmd.Context(), c, def.Spec.Side, input); err != nil {
		return err
	}
	var resp struct {
		Output json.RawMessage `json:"output"`
	}
	if err := c.waiting(def.Spec).do(cmd.Context(), http.MethodPost, actionPath(def, host, "read"), map[string]any{"input": input}, &resp); err != nil {
		return err
	}
	return a.showRead(cmd, def, resp.Output, secrets)
}

// showRead shows the output of the read action def, for people with what they need
// of it alone.
func (a *app) showRead(cmd *cobra.Command, def core.ActionDef, out json.RawMessage, secrets []string) error {
	if asJSON, _ := cmd.Flags().GetBool("json"); !asJSON {
		if def.Spec.Name == journalQuery {
			return printJournal(cmd, out)
		}
		var err error
		if out, err = pickColumns(def.Spec.Name, out); err != nil {
			return err
		}
	}
	return a.show(cmd, out, secrets)
}

// resourceCommand builds `<module> <resource> get`.
func (a *app) resourceCommand(e entry) (*cobra.Command, error) {
	res := *e.Resource
	secrets, err := secretOutputs(res.OutputType)
	if err != nil {
		return nil, err
	}
	cmd := &cobra.Command{
		Use:         "get",
		Short:       "Read the " + res.Name + " resource of a host",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{AnnotationResource: e.Name, annotationLocal: "true"},
	}
	addConnFlags(cmd, false, true)
	cmd.Flags().Bool("json", false, "print the raw JSON output")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		local, err := a.useLocal(cmd)
		if err != nil {
			return err
		}
		if local {
			return a.localResource(cmd, res, secrets)
		}
		c, err := a.connect(cmd)
		if err != nil {
			return err
		}
		host, err := hostFor(cmd, c, core.SideAgent)
		if err != nil {
			return err
		}
		module, name, _ := strings.Cut(res.Name, ".")
		var raw json.RawMessage
		path := "/api/v1/hosts/" + url.PathEscape(host) + "/resources/" + url.PathEscape(module) + "/" + url.PathEscape(name)
		if err := c.do(cmd.Context(), http.MethodGet, path, nil, &raw); err != nil {
			return err
		}
		return a.show(cmd, raw, secrets, res.Columns...)
	}
	return cmd, nil
}

// show writes an output: the raw JSON with --json, else rendered for
// people, a table with columns alone if there are any, with the note on secret
// outputs.
func (a *app) show(cmd *cobra.Command, raw json.RawMessage, secrets []string, columns ...string) error {
	w := cmd.OutOrStdout()
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		_, err := fmt.Fprintf(w, "%s\n", raw)
		return err
	}
	if err := render(w, raw, columns...); err != nil {
		return err
	}
	noteSecrets(w, secrets, raw)
	return nil
}
