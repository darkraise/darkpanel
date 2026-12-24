package wireguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// putBackTime is how long a change that failed may take to put back what was
// there. It is time of its own, because that of the change may be over.
const putBackTime = 10 * time.Second

// present is a network as this host has it.
type present struct {
	file    []byte     // its record as it is on the disk, nil without one
	record  *record    // nil without one and for one that is damaged
	device  *wg.Device // nil without one
	foreign bool       // an interface of another kind has its name
	unit    unit
}

func (h host) present(ctx context.Context, env core.Env, name string) (present, error) {
	var p present
	file, err := os.ReadFile(filepath.Join(h.dir, recordFile(name)))
	switch {
	case err == nil:
		p.file = file
		if r, err := readRecord(name, file); err == nil {
			p.record = &r
		} else {
			env.Log.Warn("wireguard: a record cannot be read", "network", name, "error", err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return p, fmt.Errorf("wireguard: %w", err)
	}
	d, err := h.read(mesh.Interface(name))
	switch {
	case err == nil:
		p.device = &d
	case errors.Is(err, wg.ErrForeign):
		p.foreign = true
	case !errors.Is(err, wg.ErrNotFound):
		return p, err
	}
	p.unit, err = h.unit(ctx, env, name)
	return p, err
}

// hash stands for p. What the kernel counts and learns by itself is no part of
// it, or no plan would hold.
func (p present) hash() string {
	b := sha256.New()
	_, _ = fmt.Fprintf(b, "%d %s\n%+v\n", len(p.file), p.file, p.unit)
	if d := p.device; d != nil {
		_, _ = fmt.Fprintln(b, d.PublicKey.Text(), d.Port, d.MTU, d.Up, d.Addresses, d.Unrouted)
		for _, o := range d.Peers {
			_, _ = fmt.Fprintln(b, o.PublicKey.Text(), o.Keepalive, o.Preshared, o.Allowed)
		}
	}
	return hex.EncodeToString(b.Sum(nil))
}

// todo is what a change of an interface does.
type todo struct {
	present
	next   record
	newKey bool // next has none yet: the apply makes it
	gone   []wg.Key
	diff   []core.DiffLine
}

type interfaceApply struct{ h host }

func (a interfaceApply) Plan(ctx context.Context, env core.Env, in mesh.InterfaceApplyInput) (core.PlanOutcome, error) {
	t, err := a.h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return core.PlanOutcome{Diff: t.diff, Guards: []core.Guard{}, StateHash: t.hash()}, nil
}

func (a interfaceApply) Apply(ctx context.Context, env core.Env, in mesh.InterfaceApplyInput) (mesh.InterfaceApplied, error) {
	t, err := a.h.prepare(ctx, env, in)
	switch {
	case err != nil || len(t.diff) == 0:
	case in.Cut:
		err = a.h.take(ctx, env, t)
	default:
		if err = a.h.set(ctx, env, &t); err == nil {
			err = a.h.startAtBoot(ctx, env, in.Name, t.unit)
		}
	}
	if err != nil {
		return mesh.InterfaceApplied{}, err
	}
	return mesh.InterfaceApplied{Network: in.Network, PublicKey: t.next.PublicKey, Revision: t.next.Revision}, nil
}

// Verify reads everything back. Where the peers are reached does not count,
// because the kernel follows them.
func (a interfaceApply) Verify(ctx context.Context, env core.Env, in mesh.InterfaceApplyInput, _ mesh.InterfaceApplied) error {
	p, err := a.h.present(ctx, env, in.Name)
	if err != nil {
		return err
	}
	iface, wrong := mesh.Interface(in.Name), ""
	if in.Cut {
		if t := cut(in, p); len(t.diff) > 0 {
			wrong = iface + " still has a peer that it must not have"
		}
	} else if next, newKey := wanted(env, in, p.record); newKey || !next.same(*p.record) {
		wrong = "the record of the network " + in.Name + " is not as it was written"
	} else if p.device == nil {
		wrong = iface + " is missing"
	} else if d := differs(env, next, *p.device); d != "" {
		wrong = iface + " is not as it was set up: " + d
	} else if !p.unit.placed(in.Name) {
		wrong = unitName(in.Name) + " is not in place, so " + iface + " would be missing after a restart"
	}
	if wrong != "" {
		return errcode.New(errcode.Unavailable, wrong)
	}
	return nil
}

// prepare reads what the host has of the network, refuses what does not fit,
// and says what has to change.
func (h host) prepare(ctx context.Context, env core.Env, in mesh.InterfaceApplyInput) (todo, error) {
	if err := checkInput(in); err != nil {
		return todo{}, err
	}
	p, err := h.present(ctx, env, in.Name)
	if err != nil {
		return todo{}, err
	}
	iface, old := mesh.Interface(in.Name), p.record
	after := map[netip.Addr]string{}
	for _, o := range in.Peers {
		after[o.Address] = o.PublicKey
	}
	if in.Cut {
		t := cut(in, p)
		if p.device == nil || len(t.diff) == 0 {
			return t, nil
		}
		sockets, err := h.sockets()
		if err != nil {
			return todo{}, fmt.Errorf("wireguard: read the sockets: %w", err)
		}
		return t, h.keepsAgents(ctx, env, in.Guarded, sockets, loss{record: old, name: in.Name, device: *p.device, after: after})
	}

	t := todo{present: p}
	t.next, t.newKey = wanted(env, in, old)
	if p.device == nil {
		if err := unsupported(h.kernel()); err != nil {
			return todo{}, err
		}
	}
	switch {
	case old != nil && old.Network != in.Network:
		return todo{}, errcode.New(errcode.WireGuardNameInUse, iface+" belongs to a network this controller does not know: remove it on the host's WireGuard tab")
	case p.foreign || p.device != nil && p.file == nil:
		return todo{}, notOurs(iface)
	case p.file == nil:
		records, err := h.records(env)
		if err != nil {
			return todo{}, err
		}
		if len(records) >= mesh.MaxHostNetworks {
			return todo{}, tooMany()
		}
	}
	for i, o := range in.Peers {
		// The kernel passes over it without a word, and every change would find
		// it missing.
		if !t.newKey && o.PublicKey == t.next.PublicKey {
			return todo{}, invalid(errcode.FieldError{Path: fmt.Sprintf("/peers/%d/publicKey", i), Message: "is the key of this host"})
		}
	}
	sockets, err := h.sockets()
	if err != nil {
		return todo{}, fmt.Errorf("wireguard: read the sockets: %w", err)
	}
	if p.device == nil || p.device.Port != in.Port {
		if err := h.portTaken(sockets, in.Port, iface); err != nil {
			return todo{}, err
		}
	}
	moves := p.device != nil && !slices.Contains(p.device.Addresses, in.Address)
	if p.device == nil || moves {
		if err := h.takesRange(ctx, env, in, p, t.next, sockets); err != nil {
			return todo{}, err
		}
	}
	if d := p.device; d != nil {
		l := loss{record: old, name: in.Name, device: *d, gone: moves, whole: moves || t.newKey || d.PublicKey.Text() != t.next.PublicKey, after: after}
		if err := h.keepsAgents(ctx, env, in.Guarded, sockets, l); err != nil {
			return todo{}, err
		}
	}
	t.diff = h.diff(env, t)
	return t, nil
}

func invalid(fields ...errcode.FieldError) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: "these settings do not make an interface", Fields: fields}
}

// checkInput refuses what the schema cannot.
func checkInput(in mesh.InterfaceApplyInput) error {
	var wrong []errcode.FieldError
	add := func(ok bool, path, message string) {
		if !ok {
			wrong = append(wrong, errcode.FieldError{Path: path, Message: message})
		}
	}
	r := in.Address.Masked()
	_, no := mesh.ParseRange(r.String())
	add(no == "", "/address", "is no address of a private range from /22 to /27")
	keys, addresses := map[string]bool{}, map[netip.Addr]bool{in.Address.Addr(): true}
	for i, p := range in.Peers {
		at := fmt.Sprintf("/peers/%d", i)
		_, err := wg.ParseKey(p.PublicKey)
		add(err == nil && !keys[p.PublicKey], at+"/publicKey", "is no key, or that of another peer")
		add(r.Contains(p.Address) && !addresses[p.Address], at+"/address", "is outside the network, or taken by another peer or this host")
		a := p.Endpoint.Addr()
		add(!a.IsValid() || p.Endpoint.Port() != 0 && !a.IsUnspecified() && !a.Is4In6() && a.Zone() == "", at+"/endpoint", "is no place to send to")
		keys[p.PublicKey], addresses[p.Address] = true, true
	}
	if len(wrong) > 0 {
		return invalid(wrong...)
	}
	return nil
}

// wanted is the record that in asks for. Its key is still missing with newKey:
// where the host has none, may not use it any more, has it from the host that
// this one is a copy of, or cannot open it.
func wanted(env core.Env, in mesh.InterfaceApplyInput, old *record) (next record, newKey bool) {
	next = record{Version: recordVersion, Host: env.HostID, Network: in.Network, Name: in.Name, Revision: in.Revision,
		Address: in.Address, Port: in.Port, MTU: in.MTU,
		Peers: slices.SortedFunc(slices.Values(in.Peers), func(a, b mesh.InterfacePeer) int { return a.Address.Compare(b.Address) })}
	if old == nil || old.Host != env.HostID || old.PublicKey == in.RetireKey {
		return next, true
	}
	if _, err := old.config(env.Sealer); err != nil {
		return next, true
	}
	next.PublicKey, next.PrivateKey = old.PublicKey, old.PrivateKey
	return next, false
}

func (r record) same(o record) bool {
	a, errA := json.Marshal(r) //nolint:gosec // G117: compared here and kept nowhere
	b, errB := json.Marshal(o) //nolint:gosec // G117: as above
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// takesRange refuses the range of the network where something of this host has
// it already or needs an address of it.
func (h host) takesRange(ctx context.Context, env core.Env, in mesh.InterfaceApplyInput, p present, next record, sockets []netstat.Socket) error {
	guards := told(env, in.Guarded)
	if _, here, err := controllerHere(ctx, env); err != nil {
		return err
	} else if _, all := agents(guards); here && !all {
		return errUntold
	}
	_, networks := h.dockerNetworks(ctx, env)
	s, err := h.around(ctx, env, mesh.Interface(in.Name), networks, sockets, guards)
	if err != nil {
		return err
	}
	for _, o := range in.Peers {
		s.kept = append(s.kept, kept{o.Endpoint.Addr(), "the address of " + o.Name})
	}
	if old := p.record; old != nil && old.Host == next.Host && old.Address.Masked() == next.Address.Masked() {
		// The network was here, and only its interface is gone. Connections
		// that came through it may still seem to stand, and are no reason
		// against bringing it back.
		s.kept = slices.DeleteFunc(s.kept, func(k kept) bool {
			return k.addr == old.Address.Addr() || slices.ContainsFunc(slices.Concat(old.Peers, next.Peers), func(o mesh.InterfacePeer) bool { return o.Address == k.addr })
		})
	}
	return s.fits(in.Address.Masked())
}

func line(op, format string, args ...any) core.DiffLine {
	return core.DiffLine{Op: op, Text: fmt.Sprintf(format, args...)}
}

func peerText(p mesh.InterfacePeer) string {
	text := fmt.Sprintf("peer %s, %s", p.Name, p.Address)
	if p.Endpoint.IsValid() {
		text += ", at " + p.Endpoint.String()
	}
	return text
}

// diff names what t changes.
func (h host) diff(env core.Env, t todo) []core.DiffLine {
	out, iface, now := []core.DiffLine{}, mesh.Interface(t.next.Name), h.now()
	is := fmt.Sprintf("%s: %s, port %d, MTU %d", iface, t.next.Address, t.next.Port, t.next.MTU)
	var d wg.Device
	if t.device == nil {
		out = append(out, line("+", "%s", is))
	} else {
		d = *t.device
		bare, alone := t.next, d
		bare.Peers, alone.Peers = nil, nil
		if t.newKey { // which has a line of its own
			bare.PublicKey, bare.PrivateKey = t.record.keys()
		}
		if why := differs(env, bare, alone); why != "" {
			out = append(out, line("-", "%s: %s", iface, why), line("+", "%s", is))
		}
	}
	if t.newKey {
		out = append(out, line("+", "a new key"))
	}
	var before []mesh.InterfacePeer
	if t.record != nil {
		before = t.record.Peers
	}
	for _, have := range d.Peers {
		if !slices.ContainsFunc(t.next.Peers, func(p mesh.InterfacePeer) bool { return p.PublicKey == have.PublicKey.Text() }) {
			out = append(out, line("-", "%s", peerText(known(before, have))))
		}
	}
	for _, p := range t.next.Peers {
		i := slices.IndexFunc(d.Peers, func(o wg.Peer) bool { return o.PublicKey.Text() == p.PublicKey })
		if i < 0 {
			out = append(out, line("+", "%s", peerText(p)))
			continue
		}
		have := d.Peers[i]
		was := known(before, have)
		lost := p.Endpoint.IsValid() && have.Endpoint != p.Endpoint && have.Silent(now)
		set := !have.Preshared && have.Keepalive == p.Keepalive && slices.Equal(have.Allowed, []netip.Prefix{netip.PrefixFrom(p.Address, p.Address.BitLen())})
		if was.Endpoint != p.Endpoint || lost || !set {
			out = append(out, line("-", "%s", peerText(was)), line("+", "%s", peerText(p)))
		}
	}
	if !t.unit.placed(t.next.Name) {
		out = append(out, line("+", "%s, which brings %s up at boot", unitName(t.next.Name), iface))
	}
	if len(out) == 0 && !t.next.same(*t.record) {
		out = append(out, line("+", "settings of the network"))
	}
	return out
}

// known is the peer have of an interface as the record names it, or what the
// interface itself says of one that somebody added.
func known(before []mesh.InterfacePeer, have wg.Peer) mesh.InterfacePeer {
	for _, p := range before {
		if p.PublicKey == have.PublicKey.Text() {
			return p
		}
	}
	p := mesh.InterfacePeer{Name: "of unknown origin", PublicKey: have.PublicKey.Text(), Endpoint: have.Endpoint}
	if len(have.Allowed) > 0 {
		p.Address = have.Allowed[0].Addr()
	}
	return p
}

// keys are the keys of r, none for a record that is not there.
func (r *record) keys() (public string, private []byte) {
	if r == nil {
		return "", nil
	}
	return r.PublicKey, r.PrivateKey
}

// cut is the change that only takes the peers away which in does not name. It
// leaves the record without a revision, so that the whole change still follows.
// The peers of an interface go also while its record is damaged.
func cut(in mesh.InterfaceApplyInput, p present) todo {
	t := todo{present: p, diff: []core.DiffLine{}, next: record{Name: in.Name}}
	if p.file == nil || p.record != nil && p.record.Network != in.Network {
		return t
	}
	var before []mesh.InterfacePeer
	if r := p.record; r != nil {
		before, t.next = r.Peers, *r
	}
	stays := func(key string) bool {
		return slices.ContainsFunc(in.Peers, func(o mesh.InterfacePeer) bool { return o.PublicKey == key })
	}
	t.next.Peers = nil
	for _, o := range before {
		if stays(o.PublicKey) {
			t.next.Peers = append(t.next.Peers, o)
		} else {
			t.diff = append(t.diff, line("-", "%s", peerText(o)))
		}
	}
	if p.device != nil {
		for _, o := range p.device.Peers {
			if stays(o.PublicKey.Text()) {
				continue
			}
			t.gone = append(t.gone, o.PublicKey)
			if !slices.ContainsFunc(before, func(r mesh.InterfacePeer) bool { return r.PublicKey == o.PublicKey.Text() }) {
				t.diff = append(t.diff, line("-", "%s", peerText(known(nil, o))))
			}
		}
	}
	if len(t.diff) > 0 {
		t.next.Revision = ""
	}
	return t
}

// take makes the cut t. The record goes first, so that no restart brings a peer
// back, and it stays so when the kernel fails: whoever has to go is never put
// back.
func (h host) take(ctx context.Context, env core.Env, t todo) error {
	release, err := lockDir(ctx, h.dir)
	if err != nil {
		return err
	}
	defer release()
	if t.record != nil {
		if err := write(ctx, env, t.next); err != nil {
			return err
		}
	}
	if len(t.gone) == 0 {
		return nil
	}
	if err := h.cut(mesh.Interface(t.next.Name), t.gone); err != nil && !errors.Is(err, wg.ErrNotFound) {
		return h.refused(t.next, err)
	}
	return nil
}

func write(ctx context.Context, env core.Env, r record) error {
	b, err := json.Marshal(r) //nolint:gosec // G117: the host's own record, which root alone reads
	if err != nil {
		return err
	}
	return env.Files.WriteManaged(ctx, ID, recordDir, recordFile(r.Name), b, 0o600, 0, 0)
}

// set makes record and interface what t wants, or leaves both as they were.
func (h host) set(ctx context.Context, env core.Env, t *todo) error {
	if t.newKey {
		private, err := wg.NewPrivateKey()
		if err != nil {
			return err
		}
		public, err := private.Public()
		if err != nil {
			return err
		}
		if t.next.PrivateKey, err = sealKey(env.Sealer, t.next.Network, private); err != nil {
			return fmt.Errorf("wireguard: seal a private key: %w", err)
		}
		t.next.PublicKey = public.Text()
	}
	c, err := t.next.config(env.Sealer)
	if err != nil {
		return err
	}
	c.Changed = map[wg.Key]bool{}
	for i, p := range t.next.Peers {
		if t.record != nil && slices.ContainsFunc(t.record.Peers, func(o mesh.InterfacePeer) bool { return o.PublicKey == p.PublicKey && o.Endpoint != p.Endpoint }) {
			c.Changed[c.Peers[i].PublicKey] = true
		}
	}

	release, err := lockDir(ctx, h.dir)
	first := errors.Is(err, fs.ErrNotExist) // the first record makes the directory
	if err != nil && !first {
		return err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	err = write(ctx, env, t.next)
	if err == nil && first {
		release, err = lockDir(ctx, h.dir)
	}
	touched := false
	if err == nil {
		touched = true
		_, err = h.apply(c)
		if err == nil {
			err = ctx.Err()
		} else {
			err = h.refused(t.next, err)
		}
	}
	if err == nil {
		return nil
	}
	undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), putBackTime)
	defer cancel()
	if back := h.putBack(undo, env, *t, c.Changed, touched); back != nil {
		env.Log.Error("wireguard: a change that failed could not be put back", "network", t.next.Name, "error", back)
	}
	return err
}

// putBack undoes what set did of t: to the record, and to the interface too if
// it was touched.
func (h host) putBack(ctx context.Context, env core.Env, t todo, changed map[wg.Key]bool, touched bool) error {
	var file error
	if t.file == nil {
		file = env.Files.RemoveManaged(ctx, ID, recordDir, recordFile(t.next.Name))
	} else {
		file = env.Files.WriteManaged(ctx, ID, recordDir, recordFile(t.next.Name), t.file, 0o600, 0, 0)
	}
	switch {
	case !touched:
		return file
	case t.device == nil:
		return errors.Join(file, h.remove(mesh.Interface(t.next.Name)))
	case t.record == nil:
		return errors.Join(file, errors.New("the settings of the interface before are not known"))
	}
	c, err := t.record.config(env.Sealer)
	if err == nil {
		c.Changed = changed
		_, err = h.apply(c)
	}
	return errors.Join(file, err)
}

// refused is the error for people of a change that the kernel did not take.
func (h host) refused(r record, err error) error {
	switch {
	case errors.Is(err, unix.EADDRINUSE):
		if sockets, serr := h.sockets(); serr == nil {
			if by := h.portTaken(sockets, r.Port, mesh.Interface(r.Name)); by != nil {
				return by
			}
		}
		return errcode.Wrap(errcode.WireGuardPortInUse, err, fmt.Sprintf("%d/udp is in use", r.Port))
	case errors.Is(err, wg.ErrUnsupported):
		if kernel := h.kernel(); kernel != mesh.KernelYes {
			return unsupported(kernel)
		}
		return unsupported(mesh.KernelNo)
	case errors.Is(err, wg.ErrForeign):
		return notOurs(mesh.Interface(r.Name))
	}
	return errcode.Wrap(errcode.Unavailable, err, fmt.Sprintf("the kernel did not take the settings of %s: %s", mesh.Interface(r.Name), strings.TrimPrefix(err.Error(), "wg: ")))
}
