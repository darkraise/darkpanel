package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/darkraise/darkpanel/internal/controller/auth"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
)

// The operations of an action route, its last path segment.
const (
	opPlan   = "plan"
	opApply  = "apply"
	opRead   = "read"
	opReveal = "reveal"
)

// answerWriteMargin is how long past an action's AnswerLimit its answer may
// still be written.
const answerWriteMargin = 30 * time.Second

// maxChangeLimit is the largest limit of GET /api/v1/changes; the engine
// lists no more. defaultChangeLimit is the limit when the query names none,
// the engine's default.
const (
	maxChangeLimit     = 500
	defaultChangeLimit = 100
)

// maxExtraChangeFetches bounds the further pages GET /api/v1/changes fetches
// to fill a page that hidden changes thinned out. Each asks for
// maxChangeLimit changes, so a page comes back short only after a run of
// more than 2,000 hidden changes.
const maxExtraChangeFetches = 4

var changeStates = []string{
	core.StateApplying, core.StatePending, core.StateConfirmed, core.StateReverted,
	core.StateCompleted, core.StateFailed, core.StateInterrupted,
	core.StateAwaitingConfirmation, core.StateUndoing, core.StateNeedsRepair, core.StateRecovering,
	core.StateRepaired, core.StateKept, core.StateAbandoned, core.StateQuarantined, core.StateReleasing,
}

// planResponse is the Plan shape of spec section 12.
type planResponse struct {
	PlanID       string          `json:"planId"`
	HostID       *string         `json:"hostId"`
	Action       string          `json:"action"`
	Version      int             `json:"version"`
	InputHash    string          `json:"inputHash"`
	Diff         []core.DiffLine `json:"diff"`
	Guards       []core.Guard    `json:"guards"`
	ExpiresAt    time.Time       `json:"expiresAt"`
	Confirmation *string         `json:"confirmation"`
}

type changeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Cause   string `json:"cause,omitempty"`
}

// changeResponse is the Change shape of spec section 12, with the lifecycle
// fields of spec 1.3.
type changeResponse struct {
	ID             string          `json:"id"`
	HostID         *string         `json:"hostId"`
	Action         string          `json:"action"`
	Version        int             `json:"version"`
	Class          core.Class      `json:"class"`
	State          string          `json:"state"`
	Actor          string          `json:"actor"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	RevertDeadline *time.Time      `json:"revertDeadline"`
	Output         json.RawMessage `json:"output"`
	Error          *changeError    `json:"error"`
	CompensatedBy  *string         `json:"compensatedBy"`
	ParentChangeID *string         `json:"parentChangeId"`
	Owner          *string         `json:"owner"`
	RepairedBy     *string         `json:"repairedBy"`
	RepairOutcome  *string         `json:"repairOutcome"`
	Override       json.RawMessage `json:"override"`
	CompositeUndo  bool            `json:"compositeUndo,omitempty"`
	Object         string          `json:"object,omitempty"`      // what it is about, by name where one is known
	NoUndo         bool            `json:"noUndo,omitempty"`      // compensable, but its action has no undo handler, or it failed and nothing is left to undo
	NothingLeft    bool            `json:"nothingLeft,omitempty"` // it failed, and nothing that it did is left on the host
	NeedsAdmin     bool            `json:"needsAdmin,omitempty"`  // only an admin may decide, undo or repair it, see authorizeChange
}

// changesResponse is a page of changes. MissingHosts are the hosts it may lack
// changes of, see core.ChangePage.
type changesResponse struct {
	Changes      []changeResponse `json:"changes"`
	MissingHosts []string         `json:"missingHosts,omitempty"`
}

type readResponse struct {
	Output json.RawMessage `json:"output"`
}

// inputRequest is the body of plan and read.
type inputRequest struct {
	Input json.RawMessage `json:"input"`
}

type applyRequest struct {
	PlanID                string `json:"planId"`
	ConfirmTimeoutSeconds int64  `json:"confirmTimeoutSeconds"`
	Confirmation          string `json:"confirmation"`
	ConfirmNow            bool   `json:"confirmNow"`
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func orNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// toPlan converts a plan; its diff and guards are [] rather than null.
func toPlan(v core.PlanView) planResponse {
	diff, guards := v.Diff, v.Guards
	if diff == nil {
		diff = []core.DiffLine{}
	}
	if guards == nil {
		guards = []core.Guard{}
	}
	return planResponse{PlanID: v.PlanID, HostID: nullable(v.HostID), Action: v.Action, Version: v.Version,
		InputHash: v.InputHash, Diff: diff, Guards: guards, ExpiresAt: v.ExpiresAt, Confirmation: nullable(v.Confirmation)}
}

func toChange(v core.ChangeView) changeResponse {
	c := changeResponse{ID: v.ID, HostID: nullable(v.HostID), Action: v.Action, Object: v.Object, Version: v.Version, Class: v.Class,
		State: v.State, Actor: v.Actor, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, RevertDeadline: v.RevertDeadline,
		Output: orNull(v.Output), CompensatedBy: nullable(v.CompensatedBy), ParentChangeID: nullable(v.ParentChangeID),
		Owner: nullable(v.Owner), RepairedBy: nullable(v.RepairedBy), RepairOutcome: nullable(v.RepairOutcome),
		Override: orNull(v.Override), CompositeUndo: v.CompositeUndo}
	if v.Error != nil {
		c.Error = &changeError{Code: v.Error.Code, Message: v.Error.Message, Cause: v.Error.Cause}
	}
	return c
}

func invalidField(path, message string) *errcode.Error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: "invalid request",
		Fields: []errcode.FieldError{{Path: path, Message: message}}}
}

// options checks an apply body. The confirm timeout is bounded here too, so
// a huge value cannot overflow the duration.
func (a applyRequest) options() (core.ApplyOptions, error) {
	if a.PlanID == "" {
		return core.ApplyOptions{}, invalidField("/planId", "required")
	}
	lo, hi := int64(lifecycle.MinConfirmTimeout/time.Second), int64(lifecycle.MaxConfirmTimeout/time.Second)
	if a.ConfirmTimeoutSeconds != 0 && (a.ConfirmTimeoutSeconds < lo || a.ConfirmTimeoutSeconds > hi) {
		return core.ApplyOptions{}, invalidField("/confirmTimeoutSeconds", fmt.Sprintf("must be %d to %d", lo, hi))
	}
	return core.ApplyOptions{ConfirmTimeout: time.Duration(a.ConfirmTimeoutSeconds) * time.Second,
		Confirmation: a.Confirmation, ConfirmNow: a.ConfirmNow}, nil
}

// lookupAction resolves an action route's {name} and {version} to an action
// that side serves with op (servesOp).
func (s *Server) lookupAction(name, version string, side core.Side, op string) (core.ActionDef, error) {
	unknown := errcode.New(errcode.ActionUnknown, fmt.Sprintf("no action %s/%s with a %s operation at this route", name, version, op))
	v, err := core.ParseVersion(version)
	if err != nil {
		return core.ActionDef{}, unknown
	}
	def, ok := s.cfg.Registry.Action(core.ActionRef{Name: name, Version: v})
	if !ok || def.Spec.Side != side || !servesOp(def.Spec, op) {
		return core.ActionDef{}, unknown
	}
	return def, nil
}

// servesOp reports whether an action route's op serves the action of s: a
// reveal action has only reveal, any other read action only read, a
// mutating action only plan and apply, and an Internal or ServiceOnly action
// no route at all, because only the controller itself dispatches it (spec
// 1.7).
func servesOp(s core.ActionSpec, op string) bool {
	switch {
	case s.Internal, s.ServiceOnly:
		return false
	case s.Reveal:
		return op == opReveal
	case s.Class == core.ClassRead:
		return op == opRead
	}
	return op == opPlan || op == opApply
}

// actionHandler serves op of the network's action routes: agent-side
// actions under /api/v1/hosts/{host}, controller-side ones without a host.
// Break-glass actions are refused here; only the controller socket serves
// them (spec section 10).
func (s *Server) actionHandler(side core.Side, op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, _ := callerFrom(r.Context())
		def, err := s.lookupAction(r.PathValue("name"), r.PathValue("version"), side, op)
		if err == nil && def.Spec.BreakGlass {
			err = errcode.New(errcode.Forbidden, "break-glass actions are served only on the controller socket")
		}
		if err == nil {
			err = authorizeAction(c.principal, def, r.PathValue("host"))
		}
		if err == nil && def.Spec.StepUp {
			err = s.requireElevated(r.Context(), c)
		}
		if err != nil {
			writeProblem(w, s.log, err)
			return
		}
		s.runAction(w, r, c.principal, r.PathValue("host"), def, op)
	}
}

// requireElevated refuses a caller that has no step-up window: a session
// outside it gets auth.step_up_required, which the web client answers with
// the code dialog; any other caller, an API token, can never step up.
func (s *Server) requireElevated(ctx context.Context, c caller) error {
	if !c.identity.FromSession {
		return auth.ErrStepUpToken()
	}
	ok, err := s.cfg.Auth.Elevated(ctx, c.session)
	if err != nil {
		return err
	}
	if !ok {
		return auth.ErrStepUpRequired()
	}
	return nil
}

// awaitAnswer moves the write deadline past what the listener's write timeout
// leaves an operation of action s that may take longer. Every other answer
// keeps the listener's, which bounds how long a client that does not read
// holds its connection.
func awaitAnswer(w http.ResponseWriter, s core.ActionSpec, op string) {
	limit := s.AnswerLimit()
	if limit == 0 {
		return
	}
	if op == opApply {
		// It plans again before it starts the change.
		limit += lifecycle.SyncAnswer
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(limit + answerWriteMargin))
}

// runAction decodes op's body and dispatches it. Apply answers the change
// with 200 whatever its outcome (spec section 12), or with 202 while it is
// still applying: an asynchronous action, or a synchronous one still running
// when the engine answers (spec 1.3).
func (s *Server) runAction(w http.ResponseWriter, r *http.Request, p core.Principal, hostID string, def core.ActionDef, op string) {
	ctx := r.Context()
	if op == opApply {
		var in applyRequest
		if err := decodeBody(w, r, &in); err != nil {
			s.refuse(w, p, hostID, err)
			return
		}
		opts, err := in.options()
		if err != nil {
			s.refuse(w, p, hostID, err)
			return
		}
		awaitAnswer(w, def.Spec, op)
		v, err := s.cfg.Dispatcher.Apply(ctx, p, hostID, def.Ref(), in.PlanID, opts)
		if err != nil {
			s.refuse(w, p, hostID, err)
			return
		}
		status := http.StatusOK
		if v.State == core.StateApplying {
			status = http.StatusAccepted
		}
		writeJSON(w, s.log, status, s.ownChange(p, v))
		return
	}
	var in inputRequest
	if err := decodeBody(w, r, &in); err != nil {
		s.refuse(w, p, hostID, err)
		return
	}
	if len(in.Input) == 0 {
		writeProblem(w, s.log, invalidField("/input", "required"))
		return
	}
	if op == opRead {
		if err := authorizeInputHosts(p, def, in.Input); err != nil {
			s.refuse(w, p, hostID, err)
			return
		}
		awaitAnswer(w, def.Spec, op)
		out, err := s.cfg.Dispatcher.Read(ctx, p, hostID, def.Ref(), in.Input)
		if err != nil {
			s.refuse(w, p, hostID, err)
			return
		}
		writeJSON(w, s.log, http.StatusOK, readResponse{Output: orNull(out)})
		return
	}
	if key, ok := suppliedGuard(in.Input); ok {
		writeProblem(w, s.log, invalidField("/input/"+key, "the controller fills the guard context; leave it out"))
		return
	}
	awaitAnswer(w, def.Spec, op)
	v, err := s.cfg.Dispatcher.Plan(ctx, p, hostID, def.Ref(), in.Input, core.PlanOptions{})
	if err != nil {
		s.refuse(w, p, hostID, err)
		return
	}
	writeJSON(w, s.log, http.StatusOK, toPlan(v))
}

// suppliedGuard returns the top-level member of a plan input that would be
// decoded as the guard context, which only the dispatcher fills (spec 1.5).
// encoding/json matches a member to a field ignoring case, so this does too.
// An input that is not an object has none; the validator refuses it.
func suppliedGuard(input json.RawMessage) (string, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(input, &obj) != nil {
		return "", false
	}
	for key := range obj {
		if strings.EqualFold(key, "guard") {
			return key, true
		}
	}
	return "", false
}

// handleResource answers a resource's output as it is.
func (s *Server) handleResource(w http.ResponseWriter, r *http.Request) {
	c, _ := callerFrom(r.Context())
	name := r.PathValue("module") + "." + r.PathValue("resource")
	var err error
	if _, ok := s.cfg.Registry.Resource(name); !ok {
		err = errcode.New(errcode.NotFound, "no resource "+name)
	} else {
		err = authorizeHost(c.principal, r.PathValue("host"), core.ScopeRead)
	}
	if err != nil {
		s.refuse(w, c.principal, r.PathValue("host"), err)
		return
	}
	out, err := s.cfg.Dispatcher.Resource(r.Context(), c.principal, r.PathValue("host"), name)
	if err != nil {
		s.refuse(w, c.principal, r.PathValue("host"), err)
		return
	}
	writeJSON(w, s.log, http.StatusOK, orNull(out))
}

// changeFilter reads the query of GET /api/v1/changes.
func changeFilter(q url.Values) (core.ChangeFilter, error) {
	f := core.ChangeFilter{State: q.Get("state"), HostID: q.Get("hostId"), Before: q.Get("before")}
	if f.State != "" && !slices.Contains(changeStates, f.State) {
		return f, invalidField("state", fmt.Sprintf("must be one of %v", changeStates))
	}
	if _, err := ulid.ParseStrict(f.Before); f.Before != "" && err != nil {
		return f, invalidField("before", "must be the id of a change")
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxChangeLimit {
			return f, invalidField("limit", fmt.Sprintf("must be 1 to %d", maxChangeLimit))
		}
		f.Limit = n
	}
	return f, nil
}

// handleChanges lists the changes the caller may see.
func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request) {
	c, _ := callerFrom(r.Context())
	f, err := changeFilter(r.URL.Query())
	if err != nil {
		writeProblem(w, s.log, err)
		return
	}
	if f.Limit == 0 {
		f.Limit = defaultChangeLimit
	}
	f.Rows = changeRows(c.principal)
	want := f.Limit
	out := changesResponse{Changes: make([]changeResponse, 0, want)}
	for range 1 + maxExtraChangeFetches {
		page, err := s.cfg.Dispatcher.Changes(r.Context(), c.principal, f)
		if err != nil {
			writeProblem(w, s.log, err)
			return
		}
		views := page.Changes
		for _, h := range page.Missing {
			if !slices.Contains(out.MissingHosts, h) {
				out.MissingHosts = append(out.MissingHosts, h)
			}
		}
		for _, v := range views {
			if len(out.Changes) == want {
				break
			}
			if s.changeVisible(r.Context(), c.principal, v) {
				out.Changes = append(out.Changes, s.changeFor(c.principal, v))
			}
		}
		if len(out.Changes) == want || len(views) < f.Limit {
			break
		}
		f.Before, f.Limit = views[len(views)-1].ID, maxChangeLimit
	}
	writeJSON(w, s.log, http.StatusOK, out)
}

func (s *Server) handleChange(w http.ResponseWriter, r *http.Request) {
	c, _ := callerFrom(r.Context())
	id := r.PathValue("id")
	v, err := s.cfg.Dispatcher.Change(r.Context(), c.principal, id)
	if err == nil && !s.changeVisible(r.Context(), c.principal, v) {
		err = errHiddenChange(id)
	}
	if err != nil {
		s.refuse(w, c.principal, v.HostID, err)
		return
	}
	writeJSON(w, s.log, http.StatusOK, s.changeFor(c.principal, v))
}

// networkVisible reports whether the network listeners show change v. They
// hide changes of break-glass actions, whose inputs and outputs are the
// controller socket's alone (owner decision), and controller-side changes
// whose action is no longer registered, because whether it was break-glass
// cannot be known. Show, confirm and revert answer a hidden change with
// errHiddenChange.
func (s *Server) networkVisible(v core.ChangeView) bool {
	return NetworkVisible(s.cfg.Registry, v)
}

// NetworkVisible is the rule of networkVisible over reg, for the publishers
// of the network event stream.
func NetworkVisible(reg *core.Registry, v core.ChangeView) bool {
	def, ok := reg.Action(core.ActionRef{Name: v.Action, Version: v.Version})
	if ok {
		return !def.Spec.BreakGlass
	}
	return v.HostID != ""
}

// errHiddenChange is the answer to a change the network hides: the lifecycle
// engine's own answer for a missing change, so the two cannot be told apart.
func errHiddenChange(id string) error {
	return errcode.New(errcode.ChangeNotFound, fmt.Sprintf("no change %s", id))
}

// authorizeChange applies to an operation on a change the access its own
// action needs, never the route's: core.RequiredScope of its spec, MinScope
// included, on the change's host. A change whose action the registry no
// longer has needs admin: its MinScope is unknown and the engine checks
// nothing further on confirm, revert or undo, so the check fails closed.
func (s *Server) authorizeChange(p core.Principal, v core.ChangeView) error {
	if def, ok := s.cfg.Registry.Action(core.ActionRef{Name: v.Action, Version: v.Version}); ok {
		return authorizeAction(p, def, v.HostID)
	}
	return authorizeAdmin(p)
}

// changeOp serves confirm or revert. It reads the change first, as the
// caller, answers a change the network hides as missing, and authorizes
// against the change's action.
func (s *Server) changeOp(confirm bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, _ := callerFrom(r.Context())
		id := r.PathValue("id")
		v, err := s.cfg.Dispatcher.Change(r.Context(), c.principal, id)
		if err == nil && !s.changeVisible(r.Context(), c.principal, v) {
			err = errHiddenChange(id)
		}
		if err == nil {
			err = s.authorizeChange(c.principal, v)
		}
		if err == nil && !confirm {
			err = s.requireChangeStepUp(r.Context(), v, revertNeedsStepUp)
		}
		if err != nil {
			writeProblem(w, s.log, err)
			return
		}
		run := s.cfg.Dispatcher.Revert
		if confirm {
			run = s.cfg.Dispatcher.Confirm
		}
		host := v.HostID
		v, err = run(r.Context(), c.principal, v.Ref())
		if err != nil {
			s.refuse(w, c.principal, host, err)
			return
		}
		writeJSON(w, s.log, http.StatusOK, s.ownChange(c.principal, v))
	}
}
