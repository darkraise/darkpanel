package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/records"
)

// usedNames is the controller's core.Names: the names its agents dial, the
// one it advertises to new agents, and those its modules use. It reads them
// on every call and keeps nothing.
type usedNames struct {
	db         *store.DB
	advertise  string // --agent-advertise
	modules    []core.Module
	unmigrated map[string]bool // the modules whose controller tables may be missing
	hosts      core.HostDirectory
	log        *slog.Logger
}

// InUse answers the names in use. A source that cannot be read is logged and
// listed as unread: a caller must not take its names for unused.
func (u *usedNames) InUse(ctx context.Context) core.UsedNames {
	out, err := u.ofAgents(ctx)
	if err != nil {
		u.log.Error("server: the names the agents dial are unknown", "error", err)
		out.Unread = append(out.Unread, "the fleet")
	}
	for _, m := range u.modules {
		user, ok := m.(core.NameUser)
		if !ok {
			continue
		}
		id := m.Manifest().ID
		names, err := u.ofModule(ctx, id, user)
		if err != nil {
			u.log.Error("server: the names a module uses are unknown", "module", id, "error", err)
			out.Unread = append(out.Unread, moduleWords(id))
		}
		out.Names = append(out.Names, names...)
	}
	return out
}

func (u *usedNames) ofModule(ctx context.Context, id string, user core.NameUser) ([]core.UsedName, error) {
	if u.unmigrated[id] {
		return nil, errors.New("its controller migrations failed")
	}
	names, err := user.NamesInUse(ctx, u.db)
	if err != nil {
		return nil, err
	}
	var out []core.UsedName
	for _, n := range names {
		if n.Name, n.Source = publicName(n.Name), id; n.Name != "" {
			out = append(out, n)
		}
	}
	return out, nil
}

// moduleWords names a module in a sentence.
func moduleWords(id string) string {
	switch id {
	case "derp":
		id = "DERP"
	case "headscale":
		id = "Headscale"
	}
	return "the " + id + " module"
}

// enrolledHost is an enrolled host. dials is the address its agent dials, ""
// when it has not said it.
type enrolledHost struct {
	id, name, dials  string
	local, connected bool
}

// enrolled answers the enrolled hosts by name. It asks which are connected
// before it reads what they dial: that greets an agent that has just
// connected, and the greeting stores what the agent says.
func (u *usedNames) enrolled(ctx context.Context) ([]enrolledHost, error) {
	hosts, err := u.stored(ctx)
	if err != nil {
		return nil, err
	}
	offline := u.offline(ctx, hosts)
	if hosts, err = u.stored(ctx); err != nil {
		return nil, err
	}
	for i := range hosts {
		hosts[i].connected = !offline[hosts[i].id]
	}
	return hosts, nil
}

func (u *usedNames) stored(ctx context.Context) ([]enrolledHost, error) {
	rows, err := u.db.Read().QueryContext(ctx,
		`SELECT id, name, is_local, coalesce(controller_address, '') FROM core_hosts WHERE state = ? ORDER BY name`, core.HostEnrolled)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []enrolledHost
	for rows.Next() {
		var h enrolledHost
		if err := rows.Scan(&h.id, &h.name, &h.local, &h.dials); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

const (
	// connectedWait bounds asking the hosts, all of them together: a plan asks
	// for the names in use, and it has only seconds for everything it reads.
	connectedWait = 2 * time.Second
	// connectedParallel is how many hosts are asked at once. Greeting an agent
	// takes a round trip for each module, so with fewer the wait would end
	// before a larger fleet of far hosts was asked.
	connectedParallel = 32
)

// offline answers which of hosts have no session, by id. An agent that does
// not answer its greeting in time has one all the same.
func (u *usedNames) offline(ctx context.Context, hosts []enrolledHost) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, connectedWait)
	defer cancel()
	var (
		out   = map[string]bool{}
		mu    sync.Mutex
		wg    sync.WaitGroup
		slots = make(chan struct{}, connectedParallel)
	)
	for _, h := range hosts {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if _, err := u.hosts.Agent(ctx, h.id); errcode.From(err).Code == errcode.HostOffline {
				mu.Lock()
				defer mu.Unlock()
				out[h.id] = true
			}
		})
	}
	wg.Wait()
	return out
}

// ofAgents answers the names the enrolled agents dial, by name, then the
// advertised one, and the hosts that have not said what they dial. The
// controller's own agent is not among those: it dials the loopback address.
func (u *usedNames) ofAgents(ctx context.Context) (core.UsedNames, error) {
	hosts, err := u.enrolled(ctx)
	if err != nil {
		return core.UsedNames{}, err
	}
	var out core.UsedNames
	var silent []enrolledHost
	dialled := map[string][]enrolledHost{}
	for _, h := range hosts {
		switch name := dialledName(h.dials); {
		case name != "":
			dialled[name] = append(dialled[name], h)
		case h.dials == "" && !h.local:
			silent = append(silent, h)
			out.Silent = append(out.Silent, h.name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(dialled)) {
		out.Names = append(out.Names, dialledBy(name, dialled[name]))
	}
	if name := dialledName(u.advertise); name != "" {
		out.Names = append(out.Names, advertised(name, silent))
	}
	return out, nil
}

// dialledBy is the name that the agents of hosts dial.
func dialledBy(name string, hosts []enrolledHost) core.UsedName {
	agents, them := "the agents of ", "them"
	if len(hosts) == 1 {
		agents, them = "the agent of ", "it"
	}
	return core.UsedName{
		Name: name, User: agents + hostList(hosts), Direct: true, Source: core.ModuleIDCore,
		Idle: !slices.ContainsFunc(hosts, func(h enrolledHost) bool { return h.connected }),
		Advice: "enroll " + them + " again with another controller address first; " +
			"to move the controller, change the record on the restored one or at Cloudflare",
	}
}

// advertised is the name that new agents are told to dial. A connected agent
// among silent, which do not say what they dial, may well dial it too.
func advertised(name string, silent []enrolledHost) core.UsedName {
	n := core.UsedName{Name: name, User: core.NewAgents, Direct: true, Idle: true, Source: core.ModuleIDCore}
	live := slices.DeleteFunc(silent, func(h enrolledHost) bool { return !h.connected })
	switch len(live) {
	case 0:
		return n
	case 1:
		n.Advice = "update its agent first, so that it says which address it dials"
	default:
		n.Advice = "update their agents first, so that they say which address they dial"
	}
	n.User, n.Idle = n.User+" and perhaps "+hostList(live), false
	return n
}

// hostList names hosts in a sentence, three of them at most.
func hostList(hosts []enrolledHost) string {
	const most = 3
	var names []string
	for _, h := range hosts[:min(len(hosts), most)] {
		names = append(names, h.name)
	}
	if n := len(hosts) - most; n > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(names, ", "), n)
	}
	last := len(names) - 1
	if last == 0 {
		return names[0]
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// dialledName is the public name in a host:port, "" when there is none.
func dialledName(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ""
	}
	return publicName(host)
}

// publicName is the normal form of name, "" when it is an address or no name
// that a DNS record could have.
func publicName(name string) string {
	name, err := records.ParseHost("", name)
	if err != nil {
		return ""
	}
	return name
}
