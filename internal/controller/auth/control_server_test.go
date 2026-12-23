package auth

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

const headscaleServer = "https://hs.example.com"

// controlEnv is mia, linked to tailnet user 42, with her laptop remembered,
// under the control server that stored names.
func controlEnv(t *testing.T, stored string) *tsEnv {
	t.Helper()
	e := newTSEnv(t, false)
	e.active("mia", "mia@github", 7)
	e.remember("mia", "nL", "laptop", e.clock.Now())
	exec(t, e.s, `UPDATE core_users SET tailnet_user_id = '42' WHERE username = 'mia'`)
	exec(t, e.s, `UPDATE auth_settings SET tailscale_control = ?`, stored)
	return e
}

func (e *tsEnv) storedControl() string {
	e.t.Helper()
	st, err := loadSettings(context.Background(), e.s.db.Read())
	if err != nil {
		e.t.Fatal(err)
	}
	return st.Control
}

func (e *tsEnv) pins() (users, devices int) {
	return e.count(`SELECT count(*) FROM core_users WHERE tailnet_user_id IS NOT NULL`), e.count(`SELECT count(*) FROM core_user_tailnet_devices`)
}

// forgotten are the audit entries of a control server that changed.
func (e *tsEnv) forgotten() []core.AuditEntry {
	e.t.Helper()
	entries, _, err := e.audit.List(context.Background(), core.AuditQuery{Limit: 1000, Action: AuditTailnetAction})
	if err != nil {
		e.t.Fatal(err)
	}
	return entries
}

func whoisFrom(server string) TailscaleRequest {
	w := miaWhois()
	w.ControlServer = server
	return tsReq(w)
}

func TestControlServerGate(t *testing.T) {
	if tailscaleControl != tslocal.TailscaleControl {
		t.Errorf("the gate lets %s through, and an agent names Tailscale %s", tailscaleControl, tslocal.TailscaleControl)
	}
	ctx := context.Background()
	for name, server := range map[string]string{
		"a Headscale server": headscaleServer, "an agent that names no server, or one that changed during the whois": "",
		"Tailscale's older name, which no agent answers": "https://login.tailscale.com",
	} {
		t.Run(name, func(t *testing.T) {
			// Remembered, the node would sign in without a code.
			e := controlEnv(t, "")
			if m, err := e.s.TailscaleMatchFor(ctx, whoisFrom(server)); errcode.From(err).Code != errcode.InvalidCredentials || m.Username != "" {
				t.Errorf("match %+v, %v; want auth.invalid_credentials", m, err)
			}
			res, err := e.s.SignInTailscale(ctx, whoisFrom(server))
			if errcode.From(err).Code != errcode.InvalidCredentials || res.SessionID != "" || res.Ticket != "" || e.sessions() != 0 {
				t.Errorf("sign-in %+v, %v; want auth.invalid_credentials and no session", res, err)
			}
			if a := e.lastAudit(); a["refused"] != "control" {
				t.Errorf("audit %v, want the cause control", a)
			}
		})
	}
}

func TestControlServerChange(t *testing.T) {
	ctx := context.Background()
	e := controlEnv(t, tailscaleControl)
	// Without her pin mia gets a ticket that would set it.
	exec(t, e.s, `DELETE FROM core_user_tailnet_devices`)
	ticket := e.miaTicket()
	e.remember("mia", "nL", "laptop", e.clock.Now())

	for range 2 {
		if _, err := e.s.SignInTailscale(ctx, whoisFrom(headscaleServer)); err == nil {
			t.Fatal("a Headscale network signed mia in")
		}
	}
	if users, devices := e.pins(); users != 0 || devices != 0 || e.storedControl() != headscaleServer {
		t.Errorf("%d linked users, %d devices, server %q; want none under %s", users, devices, e.storedControl(), headscaleServer)
	}
	entries := e.forgotten()
	if len(entries) != 1 || entries[0].Actor != "system:auth.tailscale" {
		t.Fatalf("audit %+v, want one entry of system:auth.tailscale", entries)
	}
	var got map[string]any
	if err := json.Unmarshal(entries[0].Input, &got); err != nil || got["from"] != tailscaleControl || got["to"] != headscaleServer || got["users"] != 1.0 || got["devices"] != 1.0 {
		t.Errorf("audit input %s, %v; want both servers and the counts", entries[0].Input, err)
	}

	code := TOTPStepRequest{Ticket: ticket, Code: e.code("mia"), Source: "100.64.0.5", UserAgent: "test", Remote: tsReq(miaWhois()).Remote}
	if _, err := e.s.FinishTOTPStep(ctx, code); errcode.From(err).Code != errcode.InvalidCredentials {
		t.Errorf("a ticket from before the change: %v, want auth.invalid_credentials", err)
	}
	if a := e.lastAudit(); a["refused"] != "control" || a["step"] != "totp" {
		t.Errorf("audit %v, want the code step refused for control", a)
	}
	if users, devices := e.pins(); users != 0 || devices != 0 || e.sessions() != 0 {
		t.Errorf("%d linked users, %d devices, %d sessions after the old ticket; want none", users, devices, e.sessions())
	}

	// An answer without a server stores and forgets nothing. Back at Tailscale mia links her laptop again with her code.
	e.remember("mia", "nL", "laptop", e.clock.Now())
	if _, err := e.s.TailscaleMatchFor(ctx, whoisFrom("")); err == nil {
		t.Error("an answer without a server matched")
	}
	if _, devices := e.pins(); devices != 1 || e.storedControl() != headscaleServer || len(e.forgotten()) != 1 {
		t.Errorf("%d devices under %q after an answer without a server", devices, e.storedControl())
	}
	if m, err := e.s.TailscaleMatchFor(ctx, whoisFrom(tailscaleControl)); err != nil || m.Remembered || !m.CodeReady {
		t.Errorf("match %+v, %v; want mia, ready for her code and not remembered", m, err)
	}
	if len(e.forgotten()) != 2 {
		t.Errorf("%d audit entries, want one for each change", len(e.forgotten()))
	}
}

// A database from an earlier release holds pins and names no server.
// A ticket that names no server, as the release before sealed them, or another one than Tailscale's never went through the
// gate, whatever server is on record.
func TestControlServerOfTicket(t *testing.T) {
	ctx := context.Background()
	for _, named := range []string{"", headscaleServer} {
		for _, stored := range []string{named, tailscaleControl} {
			e := controlEnv(t, tailscaleControl)
			exec(t, e.s, `DELETE FROM core_user_tailnet_devices`)
			exec(t, e.s, `UPDATE core_users SET tailnet_user_id = NULL`)
			var ticket signInTicket
			if !e.s.openJSON(signInTicketAD, e.miaTicket(), &ticket) {
				t.Fatal("the ticket does not open")
			}
			ticket.Control = named
			sealed, err := e.s.sealJSON(signInTicketAD, ticket)
			if err != nil {
				t.Fatal(err)
			}
			exec(t, e.s, `UPDATE auth_settings SET tailscale_control = ?`, stored)
			_, err = e.s.FinishTOTPStep(ctx, stepReq(sealed, e.code("mia"), "100.64.0.5"))
			if errcode.From(err).Code != errcode.InvalidCredentials || e.lastAudit()["refused"] != "control" {
				t.Errorf("a ticket of %q with %q on record: %v, audit %v; want it refused for control", named, stored, err, e.lastAudit())
			}
			if users, devices := e.pins(); users != 0 || devices != 0 || e.sessions() != 0 {
				t.Errorf("a ticket of %q with %q on record left %d linked users, %d devices and %d sessions", named, stored, users, devices, e.sessions())
			}
		}
	}
}

func TestControlServerFirstSeen(t *testing.T) {
	e := controlEnv(t, "")
	res, err := e.s.SignInTailscale(context.Background(), whoisFrom(tailscaleControl))
	if err != nil || res.SessionID == "" {
		t.Fatalf("sign-in %+v, %v; want the remembered device to sign in", res, err)
	}
	if users, devices := e.pins(); users != 1 || devices != 1 || e.storedControl() != tailscaleControl || len(e.forgotten()) != 0 {
		t.Errorf("%d linked users, %d devices, server %q, %d audit entries; want all kept", users, devices, e.storedControl(), len(e.forgotten()))
	}
}
