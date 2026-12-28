package tailnet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

const (
	enrollKeyPrefix = "darkpanel-enroll-"
	// enrollKeySeconds is also the enrollment token's life, so the key
	// expires with the token it travels beside.
	enrollKeySeconds = 3600
)

// enrollHostID is a host id the key sweep recognises in a description: a
// ULID.
var enrollHostID = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

// PlanJoin checks that the connected account can create req's enroll key,
// writing nothing and calling no provider.
func (m module) PlanJoin(ctx context.Context, env core.Env, req core.JoinRequest) ([]core.DiffLine, string, error) {
	return m.t.planJoin(ctx, env, req)
}

// PrepareJoin creates the one-use enroll key of req.HostID and answers its
// secret.
func (m module) PrepareJoin(ctx context.Context, env core.Env, req core.JoinRequest) (string, error) {
	return m.t.prepareJoin(ctx, env, req)
}

// enrollKey loads the account and answers req's tags sorted and
// de-duplicated, refusing tags the account cannot assign.
func (t tn) enrollKey(ctx context.Context, env core.Env, req core.JoinRequest) (*api, account, []string, error) {
	a, acct, err := t.connected(ctx, env.DB, env.Sealer, env.Clock)
	if err != nil {
		return nil, account{}, nil, err
	}
	in, err := normalizeAuthKey(AuthKeyInput{Tags: req.Tags, Preauthorized: true, ExpirySeconds: enrollKeySeconds}, acct.TagsAllowed)
	if err != nil {
		return nil, account{}, nil, err
	}
	return a, acct, in.Tags, nil
}

// controllerNodeWait is how long the controller's host has to say which network it is in.
const controllerNodeWait = 5 * time.Second

// refuseOtherControl refuses a join while the controller's own host is signed in to another control server than
// Tailscale's: the key would put the new host in the tailnet of the connected account, where it never finds the
// controller. While that host is not connected to the server it names, it can still be in the network of another one. A
// host that does not answer, or an agent that does not say, holds up no join.
func refuseOtherControl(ctx context.Context, env core.Env) error {
	if env.Agents == nil {
		return nil
	}
	var id string
	err := env.DB.Read().QueryRowContext(ctx, `SELECT id FROM core_hosts WHERE is_local = 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return core.Definite(fmt.Errorf("tailnet: read the controller's host: %w", err))
	}
	ctx, cancel := context.WithTimeout(ctx, controllerNodeWait)
	defer cancel()
	agent, err := env.Agents.Agent(ctx, id)
	if err != nil {
		return nil
	}
	raw, err := agent.Resource(ctx, env.Principal, "tailscale.status")
	if err != nil {
		return nil
	}
	var node struct {
		ControlServer string          `json:"controlServer"`
		Connected     *bool           `json:"connected"`
		Self          json.RawMessage `json:"self"`
	}
	if json.Unmarshal(raw, &node) != nil || node.ControlServer == "" || len(node.Self) == 0 || string(node.Self) == "null" {
		return nil
	}
	var detail string
	switch {
	case node.ControlServer != tslocal.TailscaleControl:
		detail = "the controller's host is signed in to " + strings.TrimPrefix(node.ControlServer, "https://") +
			", not to Tailscale; enrol the host first, then add it to that network"
	case node.Connected != nil && !*node.Connected:
		detail = "the controller's host is not connected to Tailscale now, so it may be in another network; look at its Tailscale tab"
	default:
		return nil
	}
	return core.Definite(&errcode.Error{Code: errcode.InvalidInput, Detail: detail,
		Fields: []errcode.FieldError{{Path: "/tailnetJoin", Message: detail}}})
}

func (t tn) planJoin(ctx context.Context, env core.Env, req core.JoinRequest) ([]core.DiffLine, string, error) {
	if err := refuseOtherControl(ctx, env); err != nil {
		return nil, "", err
	}
	_, acct, tags, err := t.enrollKey(ctx, env, req)
	if err != nil {
		return nil, "", err
	}
	host := req.HostID
	if host == "" {
		host = "<host id>"
	}
	diff := []core.DiffLine{
		{Op: "+", Text: fmt.Sprintf("tailnet auth key with tags %s; one use, preauthorized, not ephemeral; expires after %s",
			strings.Join(tags, ", "), core.InWords(authkeyExpiry(enrollKeySeconds)))},
		{Op: "+", Text: "description " + enrollKeyPrefix + host},
		{Op: "+", Text: "the key is recorded in tailnet_keys before it is requested"},
	}
	return diff, accountHash(acct.ID, strings.Join(tags, ",")), nil
}

func (t tn) prepareJoin(ctx context.Context, env core.Env, req core.JoinRequest) (string, error) {
	if !enrollHostID.MatchString(req.HostID) {
		return "", core.Definite(fmt.Errorf("tailnet: enroll key host id %q is not a ULID", req.HostID))
	}
	if err := refuseOtherControl(ctx, env); err != nil {
		return "", err
	}
	a, _, tags, err := t.enrollKey(ctx, env, req)
	if err != nil {
		return "", core.Definite(err)
	}
	description := enrollKeyPrefix + req.HostID
	now := env.Clock.Now().UTC()
	row := keyRow{
		Description: description, Kind: "enroll", OwnerID: req.HostID, State: "requested",
		RequestedAt: now, UpdatedAt: now, ExpirySeconds: enrollKeySeconds, Tags: tags,
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error { return insertKey(ctx, tx, row) }); err != nil {
		return "", err
	}
	// The outcome is recorded even when ctx ended during the call that
	// preceded it.
	record := context.WithoutCancel(ctx)
	setRow := func(state, keyID string) error {
		return env.DB.Write(record, func(tx *sql.Tx) error {
			return settleKey(record, tx, description, state, keyID, env.Clock.Now().UTC())
		})
	}

	ck, err := a.CreateKey(ctx, KeyRequest{
		Description: description, Tags: tags, Reusable: false, Ephemeral: false,
		Preauthorized: true, ExpirySeconds: enrollKeySeconds,
	})
	if err == nil && (ck.ID == "" || ck.Key == "") {
		err = errcode.New(errcode.CloudUncertainOutcome, "Tailscale answered a created auth key without its id or secret; the key may still exist")
	}
	if err != nil {
		// A refusal created nothing; any other failure may have, and the
		// sweep deletes that key by its description.
		state := "uncertain"
		if core.IsDefinite(err) {
			state = "deleted"
		}
		if rerr := setRow(state, ""); rerr != nil {
			return "", errors.Join(err, rerr)
		}
		return "", err
	}
	if err := setRow("live", ck.ID); err != nil {
		return "", err
	}
	return ck.Key, nil
}
