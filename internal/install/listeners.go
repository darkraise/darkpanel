package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/darkraise/darkpanel/internal/controller/listen"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/update"
)

// command is what the controller's unit tells serve to listen on.
type command struct {
	file  string // the drop-in that sets the command; "" for none
	web   []listen.Spec
	agent []netip.AddrPort
	// port is that of the loopback web listener, by the last command that
	// names one.
	port uint16
	// unread is why the command's listeners are not known, such as a value
	// that systemd fills in from a variable; web and agent are then empty.
	unread error
}

// overridden reports whether a drop-in other than the installer's own decides:
// systemd reads them in the order of their names, and the last command counts.
func (c command) overridden() bool { return c.file != "" && filepath.Base(c.file) > DropInName }

// loopback is the first plain-HTTP loopback listener.
func (c command) loopback() (netip.AddrPort, bool) {
	for _, s := range c.web {
		switch {
		case s.Kind == listen.KindLoopback:
			return netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), listen.LoopbackPort), true
		case s.Kind == listen.KindHTTP && s.Addr.Addr().IsLoopback():
			return s.Addr, true
		}
	}
	return netip.AddrPort{}, false
}

// controllerCommand reads the command from the drop-ins of the controller's
// unit. Without any it is serve's defaults.
func controllerCommand(l Layout) (command, error) {
	defaults, err := listen.ParseSpecs(nil)
	if err != nil {
		return command{}, err
	}
	dir := filepath.Join(l.UnitDir, DropInDir)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return command{}, err
	}
	c := command{web: defaults, port: listen.LoopbackPort}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".conf" {
			continue
		}
		path := filepath.Join(dir, e.Name())
		text, err := os.ReadFile(path) //nolint:gosec // G304: a drop-in of the controller's unit
		if err != nil {
			return command{}, err
		}
		for line := range strings.Lines(strings.ReplaceAll(string(text), "\\\n", " ")) {
			key, value, _ := strings.Cut(line, "=")
			if fields := strings.Fields(value); strings.TrimSpace(key) == "ExecStart" && len(fields) > 0 {
				c = parseCommand(path, fields, c.port)
			}
		}
	}
	return c, nil
}

// parseCommand reads the command args of the drop-in file; port is that of the
// command it replaces.
func parseCommand(file string, args []string, port uint16) command {
	web, err := listen.ParseSpecs(flagValues(args, "--listen"))
	if err != nil {
		return command{file: file, port: port, unread: err}
	}
	agent, err := listen.ParseAgentListen(flagValues(args, "--agent-listen"))
	if err != nil {
		return command{file: file, port: port, unread: err}
	}
	c := command{file: file, web: web, agent: agent, port: port}
	if addr, ok := c.loopback(); ok {
		c.port = addr.Port()
	}
	return c
}

// flagValues are the values of every --flag value and --flag=value in args.
func flagValues(args []string, flag string) []string {
	var out []string
	for i, a := range args {
		a = strings.Trim(a, `"'`)
		if v, ok := strings.CutPrefix(a, flag+"="); ok {
			out = append(out, v)
		} else if a == flag && i+1 < len(args) {
			out = append(out, strings.Trim(args[i+1], `"'`))
		}
	}
	return out
}

// LocalURL is where a client on this host reaches the web API of the
// controller that is installed here, by the unit's drop-ins; on a host
// without a controller it is serve's default.
func LocalURL(l Layout) (string, error) {
	c, err := controllerCommand(l)
	if err != nil {
		return "", err
	}
	if c.unread != nil {
		return "", fmt.Errorf("%s: %w", c.file, c.unread)
	}
	addr, ok := c.loopback()
	if !ok {
		return "", fmt.Errorf("%s gives the controller no plain-HTTP listener on loopback", c.file)
	}
	return "http://" + addr.String(), nil
}

// loopbackValues are the --listen values of the loopback web listener on
// port, nil for serve's own default. A version before --web-port does not
// start when a listed [::1] is missing, so it is left out without ipv6.
func loopbackValues(port uint16, ipv6 bool) []string {
	if port == listen.LoopbackPort {
		return nil
	}
	p := strconv.Itoa(int(port))
	values := []string{"http://127.0.0.1:" + p}
	if ipv6 {
		values = append(values, "http://[::1]:"+p)
	}
	return values
}

// listenValues are the --listen values serve needs for the loopback listener,
// the tailscale one and the --web-listen values, as serve writes them; nil
// when its defaults are enough.
func listenValues(loopback, web []string) ([]string, error) {
	for _, v := range web {
		if v == "loopback" || v == "tailscale" {
			return nil, fmt.Errorf("--web-listen %q: want http://<ip>:<port> or https://<ip>:<port>", v)
		}
	}
	if len(loopback) == 0 && len(web) == 0 {
		return nil, nil
	}
	if len(loopback) == 0 {
		loopback = []string{"loopback"}
	}
	specs, err := listen.ParseSpecs(slices.Concat(loopback, []string{"tailscale"}, web))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.String())
	}
	return out, nil
}

// CheckWebListen refuses --web-listen values serve would refuse beside a
// loopback listener on webPort, 0 for the default port.
func CheckWebListen(webPort uint16, values []string) error {
	if webPort == 0 {
		webPort = listen.LoopbackPort
	}
	_, err := listenValues(loopbackValues(webPort, true), values)
	return err
}

// planListeners works out what the controller will listen on after this run
// and refuses, before anything on the host changes, what it could not bind.
func (in *installer) planListeners(ctx context.Context) error {
	if in.cfg.Role != RoleController {
		return nil
	}
	cur, err := controllerCommand(in.cfg.Layout)
	if err != nil {
		return err
	}
	port := in.cfg.WebPort
	if port == 0 {
		if cur.unread != nil && !cur.overridden() {
			return fmt.Errorf("%s: %w; name the port of the web UI on loopback with --web-port", cur.file, cur.unread)
		}
		port = cur.port
	}
	in.loopback = loopbackValues(port, in.free(ctx, netip.AddrPortFrom(netip.IPv6Loopback(), 0)))
	in.command = cur
	if !cur.overridden() {
		values, err := listenValues(in.loopback, in.cfg.WebListen)
		if err != nil {
			return err
		}
		in.command = command{file: in.cfg.Layout.DropInPath()}
		if in.command.web, err = listen.ParseSpecs(values); err != nil {
			return err
		}
		if in.command.agent, err = listen.ParseAgentListen(in.cfg.AgentListen); err != nil {
			return err
		}
	}
	return in.checkAddresses(ctx, port)
}

// free reports whether addr can be bound now.
func (in *installer) free(ctx context.Context, addr netip.AddrPort) bool {
	return in.tryBind(ctx, listen.Endpoint{Addr: addr}) == nil
}

func (in *installer) tryBind(ctx context.Context, e listen.Endpoint) error {
	ln, err := in.cfg.Bind(ctx, e)
	if err != nil {
		return err
	}
	return ln.Close()
}

// checkAddresses fails when an address without which the controller does not
// start, or one this run asks for, cannot be bound and it is not the running
// controller that holds it.
func (in *installer) checkAddresses(ctx context.Context, webPort uint16) error {
	list, _, err := in.cfg.Interfaces(listen.TailscaleInterface)
	if err != nil {
		return err
	}
	tailscale := listen.TailscaleAddrs(list)
	st, err := in.cfg.Systemd.State(ctx, update.ControllerUnit)
	if err != nil {
		return err
	}
	web := listen.Endpoints(in.command.web, tailscale)
	var problems []string
	webHeld := map[netip.AddrPort]bool{}
	check := func(e listen.Endpoint, advice string) {
		// The IPv6 loopback listener shares the port of the IPv4 one, so one
		// line says it.
		if e.Addr.Addr() == netip.IPv6Loopback() && webHeld[netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), e.Addr.Port())] {
			return
		}
		// The controller starts without these and tries them again; only the
		// ones this run is asked for have to work now.
		if e.Retry && in.command.overridden() {
			return
		}
		err := in.tryBind(ctx, e)
		switch {
		case err == nil:
		case errors.Is(err, syscall.EADDRINUSE):
			holder, own := in.holder(e.Addr, int(st.MainPID))
			if own {
				return
			}
			webHeld[e.Addr] = true
			problems = append(problems, fmt.Sprintf("%s is in use by %s: %s", e.Addr, holder, advice))
		case e.Optional && (errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT)):
		case errors.Is(err, syscall.EADDRNOTAVAIL):
			problems = append(problems, fmt.Sprintf("%s is not an address of this host: %s", e.Addr, advice))
		default:
			problems = append(problems, err.Error())
		}
	}
	const stop = "the controller always needs it, so stop that program or move it to another port"
	for _, e := range web {
		advice := "choose another address or port in --web-listen"
		switch {
		case in.command.overridden():
			advice = "change it in " + in.command.file
		case e.FreeBind:
			advice = stop
		case e.Addr.Addr().IsLoopback() && e.Addr.Port() == webPort:
			advice = "choose another port for the web UI with --web-port"
			if next := in.nextFree(ctx, webPort); next != 0 {
				advice += " " + strconv.Itoa(int(next))
			}
		}
		check(e, advice)
	}
	for _, e := range listen.AgentEndpoints(in.command.agent, tailscale) {
		advice := "choose another address or port in --agent-listen"
		switch {
		case e.FreeBind || e.Addr.Addr().IsLoopback() && e.Addr.Port() == listen.AgentPort:
			advice = stop
		case in.command.overridden():
			advice = "change it in " + in.command.file
		}
		if slices.ContainsFunc(web, func(w listen.Endpoint) bool { return w.Addr == e.Addr }) {
			problems = append(problems, fmt.Sprintf("%s is the address of the agent listener: choose another one for the web UI", e.Addr))
			continue
		}
		check(e, advice)
	}
	if len(problems) > 0 {
		return fmt.Errorf("nothing was changed, because the controller could not listen here:\n%s", strings.Join(problems, "\n"))
	}
	return nil
}

// nextFree is the first port after port that is free on loopback and that the
// command does not use there itself, 0 for none.
func (in *installer) nextFree(ctx context.Context, port uint16) uint16 {
	used := map[uint16]bool{listen.AgentPort: true}
	for _, s := range in.command.web {
		used[s.Addr.Port()] = used[s.Addr.Port()] || s.Addr.Addr().IsLoopback()
	}
	for _, a := range in.command.agent {
		used[a.Port()] = used[a.Port()] || a.Addr().IsLoopback()
	}
	for p := int(port) + 1; p <= 65535; p++ {
		v4 := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(p)) //nolint:gosec // G115: at most 65535
		v6 := netip.AddrPortFrom(netip.IPv6Loopback(), v4.Port())
		if used[v4.Port()] || !in.free(ctx, v4) || errors.Is(in.tryBind(ctx, listen.Endpoint{Addr: v6}), syscall.EADDRINUSE) {
			continue
		}
		return v4.Port()
	}
	return 0
}

// holder names the program that listens on addr, and reports whether it is
// the process controller.
func (in *installer) holder(addr netip.AddrPort, controller int) (name string, own bool) {
	const unknown = "another program"
	name = unknown
	socks, err := in.cfg.Sockets()
	if err != nil {
		return name, false
	}
	for _, s := range socks {
		local := s.Local.Addr().Unmap()
		if s.Proto != netstat.ProtoTCP || !s.Listening() || s.Local.Port() != addr.Port() || local != addr.Addr() && !local.IsUnspecified() {
			continue
		}
		for _, p := range s.Processes {
			if p.PID == controller {
				return "", true
			}
			if name == unknown {
				name = fmt.Sprintf("%s (process %d)", p.Comm, p.PID)
			}
		}
	}
	return name, false
}

// webListeners reports what the controller's unit makes it serve, which a
// drop-in made by hand may decide; the agent role has no web listeners.
func (in *installer) webListeners(context.Context) (string, error) {
	if in.cfg.Role != RoleController {
		return "", nil
	}
	const noEffect = "which replaces the controller's command: the options of system install have no effect while it is there"
	if in.command.unread != nil {
		return fmt.Sprintf("unknown, because they could not be read from %s (%v), %s", in.command.file, in.command.unread, noEffect), nil
	}
	names := make([]string, 0, len(in.command.web))
	for _, s := range in.command.web {
		names = append(names, s.String())
	}
	line := strings.Join(names, ", ")
	if in.command.overridden() {
		line += fmt.Sprintf(" (from %s, %s)", in.command.file, noEffect)
	}
	return line, nil
}

// defaultListen fills in how the installer looks at the host's addresses.
func (c *Config) defaultListen() {
	if c.Bind == nil {
		c.Bind = listen.Bind
	}
	if c.Interfaces == nil {
		c.Interfaces = listen.SystemInterfaceAddrs
	}
	if c.Sockets == nil {
		c.Sockets = netstat.Sockets
	}
}
