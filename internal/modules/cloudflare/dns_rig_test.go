package cloudflare

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/cloud/cloudfake"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/cloudflare/fake"
)

// dnsRig is a controller with every action of the module. Its Cloudflare
// account is the fake, which holds the domain example.com.
type dnsRig struct {
	*testing.T
	h     *cfHost
	srv   *fake.Server
	c     cf
	eng   *lifecycle.Engine
	names *dnsNames
	zone  string // the id of example.com
}

// dnsNames answers the names in use that a test sets.
type dnsNames struct {
	mu    sync.Mutex
	used  core.UsedNames
	asked chan struct{} // closed by the next question, which then hangs; nil answers
}

func (n *dnsNames) InUse(ctx context.Context) core.UsedNames {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.asked == nil {
		return n.used
	}
	close(n.asked)
	n.asked = nil
	<-ctx.Done()
	return core.UsedNames{Unread: []string{"the DERP module"}}
}

// hang makes the next question wait until its context ends, as a database
// does that answers too late.
func (n *dnsNames) hang() (asked <-chan struct{}) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = make(chan struct{})
	return n.asked
}

func (n *dnsNames) set(used core.UsedNames) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.used = used
}

func newDNSRig(t *testing.T) *dnsRig {
	t.Helper()
	r := &dnsRig{T: t, h: newCFHost(t), srv: fake.New(t), names: &dnsNames{}}
	r.c = cfWith(r.srv)
	acConnect(t, r.h, r.srv)
	r.zone = r.srv.AddZone("example.com")
	reg, err := core.NewRegistry(acModule{r.c.actions()})
	if err != nil {
		t.Fatal(err)
	}
	r.eng, err = lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: core.Env{DB: r.h.db, Sealer: coretest.Sealer{}, Clock: r.h.clock, Log: slog.New(slog.DiscardHandler), Names: r.names},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.eng.Close)
	return r
}

// add stores records in example.com, or in the domain of the first one's name
// when that is another one, and answers their ids.
func (r *dnsRig) add(list ...fake.Record) []string {
	var ids []string
	for _, rec := range list {
		ids = append(ids, r.srv.AddRecord(r.zone, rec))
	}
	return ids
}

// path is a request path below the domain example.com.
func (r *dnsRig) path(rest string) string { return "/zones/" + r.zone + rest }

// requests names the requests that the fake got since the first n of them.
func (r *dnsRig) requests(n int) []string {
	var out []string
	for _, req := range r.srv.Cloud().Requests()[n:] {
		out = append(out, req.Method+" "+strings.ReplaceAll(req.Path, r.zone, "{zone}"))
	}
	return out
}

func (r *dnsRig) read(action, input string, out any) error {
	r.Helper()
	raw, err := r.eng.Read(context.Background(), acAdmin, core.ActionRef{Name: action, Version: 1}, json.RawMessage(input))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		r.Fatal(err)
	}
	return nil
}

func (r *dnsRig) mustRead(action, input string, out any) {
	r.Helper()
	if err := r.read(action, input, out); err != nil {
		r.Fatalf("%s %s: %v", action, input, err)
	}
}

// list reads the records of example.com.
func (r *dnsRig) list() RecordList {
	r.Helper()
	var out RecordList
	r.mustRead("cloudflare.record.list", `{"zone":"example.com"}`, &out)
	return out
}

// record is the listed record with the id.
func (r *dnsRig) record(id string) RecordView {
	r.Helper()
	list := r.list().Records
	i := slices.IndexFunc(list, func(v RecordView) bool { return v.ID == id })
	if i < 0 {
		r.Fatalf("no record %s is listed", id)
	}
	return list[i]
}

// down makes Cloudflare fail every attempt of the next request.
func (r *dnsRig) down(method, path string) {
	r.srv.Cloud().Fail(method, r.path(path), cloudfake.Fault{Status: http.StatusServiceUnavailable, Times: 4})
}

// journal stores a change of the module with one effect. A test uses it for
// what no action of the module leaves by itself.
func (r *dnsRig) journal(changeID, action, state string, e core.Effect) {
	r.Helper()
	at := cfT0.Format(storeTimeFormat)
	cfWrite(r.T, r.h.db, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash,
			diff_json, guards_json, confirmation, created_at, expires_at)
			VALUES (?, '', ?, 1, 'user:u1', '', '', '[]', '[]', '', ?, ?)`, "p-"+changeID, action, at, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by,
			actor, state, input_json, created_at, updated_at)
			VALUES (?, ?, '', ?, 1, 'compensable', '', 'user:u1', ?, '{}', ?, ?)`, changeID, "p-"+changeID, action, state, at, at); err != nil {
			return err
		}
		before := cmp.Or(string(e.Before.State), "null")
		_, err := tx.ExecContext(ctx, `INSERT INTO core_effects (change_id, seq, kind, resource, local, inverse_local, undo_resource, before_json,
			state, created_at, updated_at) VALUES (?, 1, ?, ?, 0, 0, ?, ?, ?, ?, ?)`,
			changeID, string(e.Kind), e.Resource, e.UndoResource, fmt.Sprintf(`{"state":%s}`, before), string(e.State), at, at)
		return err
	})
}

func dnsCode(err error) errcode.Code {
	if err == nil {
		return ""
	}
	return errcode.From(err).Code
}

// dnsWait fails the test when done is not closed soon.
func dnsWait(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not happen", what)
	}
}
