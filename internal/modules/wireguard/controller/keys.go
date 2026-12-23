package controller

import (
	"context"
	"encoding/json"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// keyNote is a key that changed without anybody asking for it, as the audit log
// has it. Its entry belongs to no host, because the note may name another one.
type keyNote struct {
	Network string `json:"network"`
	Host    string `json:"host"`
	Key     string `json:"key"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

const (
	keyTaken    = "taken over"
	keyReplaced = "to be replaced"
)

func (k keeper) audit(ctx context.Context, notes []keyNote) {
	for _, note := range notes {
		raw, _ := json.Marshal(note) // texts always marshal
		err := k.Audit.Record(context.WithoutCancel(ctx), core.AuditEntry{Actor: syncPrincipal.Actor, Action: serviceName, Phase: "check", Result: "ok",
			At: k.Clock.Now(), Input: raw})
		if err != nil {
			k.Log.Error("wireguard: a key is missing in the audit log", "network", note.Network, "host", note.Host, "error", err)
		}
	}
}

// outdated reports whether m got its key before it was enrolled the last time:
// it was revoked in between, because somebody else may have that key. The
// controller's own host is only revoked until its agent is enrolled again.
func (m *member) outdated() bool {
	return !m.local && m.publicKey != "" && m.keySince.Before(m.enrolledAt.Truncate(time.Second))
}

// renew has m replace a key that is outdated. The others do not get that any
// more anyhow.
func (n *network) renew(m *member) []keyNote {
	if !m.outdated() || m.renewFrom == m.publicKey {
		return nil
	}
	// Its next change is asked for, and no repair of what it had taken before.
	m.renewFrom, m.confirmed = m.publicKey, ""
	m.forgive()
	return []keyNote{{n.name, m.name, m.publicKey, keyReplaced, "the host was revoked since it got this key"}}
}

// settleKey decides about the key that m says it uses. asked reports that it was
// just told to make a new one.
//
// A key that nobody asked for is taken over once the known one is a day old, so
// a host that keeps changing its key makes the others change once a day at most.
func (n *network) settleKey(m *member, asked bool, now time.Time) []keyNote {
	uses, unusable := m.observed.status().PublicKey, !m.usableKey()
	if uses == "" || uses == m.renewFrom {
		return nil
	}
	if uses == m.publicKey {
		m.renewFrom = ""
		return nil
	}
	owner, reason := n.hadKey(uses), ""
	switch {
	case m.observed.Status.Foreign:
		reason = "the host is a copy of the one that has this key"
	case owner == m.name:
		reason = "the host had this key before"
	case owner != "":
		reason = "this is a key of " + owner
	case unusable && m.publicKey != "" && !asked:
		reason = "the host had this key before it was enrolled again"
	}
	switch {
	case reason != "":
		if m.publicKey != "" && unusable {
			m.takeKey("", now) // neither of the two may come back
		}
		m.renewFrom = uses
		if m.keyError.waits(now) { // nobody tells it to yet
			return nil
		}
		return []keyNote{{n.name, m.name, uses, keyReplaced, reason}}
	case unusable || asked:
		if !unusable { // the others knew a good one, and have to learn this one now
			m.keyError.again(now)
		}
		m.takeKey(uses, now)
	case now.Sub(m.keySince) >= mesh.Takeover:
		m.takeKey(uses, now)
		return []keyNote{{n.name, m.name, uses, keyTaken, "the host uses this key, and nobody told it to"}}
	}
	return nil
}
