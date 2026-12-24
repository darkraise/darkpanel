package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// maxReleaseReason is the longest release reason, in characters (spec 1.3).
const maxReleaseReason = 500

// repairRequest is the body of POST /api/v1/changes/{id}/repair: input for
// a RepairedBy plan, or a composite step decision, or neither.
type repairRequest struct {
	Input json.RawMessage `json:"input"`
	Step  string          `json:"step"`
	As    string          `json:"as"`
}

// repairResponse holds the change a repair started or the plan it made.
type repairResponse struct {
	Change *changeResponse `json:"change,omitempty"`
	Plan   *planResponse   `json:"plan,omitempty"`
}

type releaseRequest struct {
	Reason string `json:"reason"`
}

type releaseResponse struct {
	Change    changeResponse    `json:"change"`
	Abandoned []core.EffectView `json:"abandoned"`
}

type effectsResponse struct {
	Effects []core.EffectView `json:"effects"`
}

type stepsResponse struct {
	Steps []core.StepView `json:"steps"`
}

type resolveRequest struct {
	Resolution string `json:"resolution"`
	Resource   string `json:"resource"`
}

// request checks a repair body. An input must be an object, and a step
// decision names the step and reverted or applied, never with an input.
func (b repairRequest) request() (core.RepairRequest, error) {
	input := bytes.TrimSpace(b.Input)
	if bytes.Equal(input, []byte("null")) {
		input = nil
	}
	switch {
	case len(input) > 0 && input[0] != '{':
		return core.RepairRequest{}, invalidField("/input", "must be an object")
	case len(input) > 0 && b.Step != "":
		return core.RepairRequest{}, invalidField("/input", "not allowed with step")
	case b.Step == "" && b.As != "":
		return core.RepairRequest{}, invalidField("/step", "required with as")
	case b.Step != "" && b.As != "reverted" && b.As != "applied":
		return core.RepairRequest{}, invalidField("/as", "must be reverted or applied")
	}
	return core.RepairRequest{Input: input, Step: b.Step, As: b.As}, nil
}

// visibleChange reads the route's change as the caller, first refusing a
// caller without admin access when need is admin; a change the network
// hides, or whose host the caller cannot see, is answered as missing. A
// visible change's host grants read, so need read is met once it is read;
// any other need is a caller's bug, refused rather than left unchecked.
func (s *Server) visibleChange(r *http.Request, need core.Scope) (core.Principal, core.ChangeView, error) {
	c, _ := callerFrom(r.Context())
	switch need {
	case core.ScopeRead:
	case core.ScopeAdmin:
		if err := authorizeAdmin(c.principal); err != nil {
			return c.principal, core.ChangeView{}, err
		}
	default:
		return c.principal, core.ChangeView{}, errcode.New(errcode.Internal, "a change route checked an unsupported scope "+string(need))
	}
	id := r.PathValue("id")
	v, err := s.cfg.Dispatcher.Change(r.Context(), c.principal, id)
	if err == nil && !s.changeVisible(r.Context(), c.principal, v) {
		err = errHiddenChange(id)
	}
	return c.principal, v, err
}

// effectSeq reads an effect route's {seq}, a positive integer.
func effectSeq(r *http.Request) (int, error) {
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 {
		return 0, invalidField("seq", "must be a positive integer")
	}
	return seq, nil
}

// handleUndo needs the scope of the change's own action, as confirm and
// revert do. It answers 202 with the change while it is undoing, and 200
// with the change otherwise, as when it was already reverted.
func (s *Server) handleUndo(w http.ResponseWriter, r *http.Request) {
	p, v, err := s.visibleChange(r, core.ScopeRead)
	if err == nil {
		err = s.authorizeChange(p, v)
	}
	if err == nil {
		err = s.requireChangeStepUp(r.Context(), v, undoNeedsStepUp)
	}
	host := v.HostID
	if err == nil {
		v, err = s.cfg.Dispatcher.Undo(r.Context(), p, v.Ref())
	}
	if err != nil {
		s.refuse(w, p, host, err)
		return
	}
	status := http.StatusOK
	if v.State == core.StateUndoing {
		status = http.StatusAccepted
	}
	writeJSON(w, s.log, status, s.ownChange(p, v))
}

// handleRepair needs the scope of the change's own action and of every
// registered version of its RepairedBy action, which the repair plans. It
// answers 202 with the change a repair started, or 200 with the plan it
// made, which the client applies through the ordinary apply route.
func (s *Server) handleRepair(w http.ResponseWriter, r *http.Request) {
	p, v, err := s.visibleChange(r, core.ScopeRead)
	if err == nil {
		err = s.authorizeRepair(p, v)
	}
	if err == nil {
		err = s.requireChangeStepUp(r.Context(), v, s.repairNeedsStepUp)
	}
	var body repairRequest
	if err == nil {
		err = decodeBody(w, r, &body)
	}
	var req core.RepairRequest
	if err == nil {
		req, err = body.request()
	}
	var res core.RepairResult
	if err == nil {
		res, err = s.cfg.Dispatcher.Repair(r.Context(), p, v.Ref(), req)
	}
	if err != nil {
		s.refuse(w, p, v.HostID, err)
		return
	}
	switch {
	case res.Change != nil:
		ch := s.ownChange(p, *res.Change)
		writeJSON(w, s.log, http.StatusAccepted, repairResponse{Change: &ch})
	case res.Plan != nil:
		pl := toPlan(*res.Plan)
		writeJSON(w, s.log, http.StatusOK, repairResponse{Plan: &pl})
	default:
		writeProblem(w, s.log, fmt.Errorf("api: the repair of change %s answered neither a change nor a plan", r.PathValue("id")))
	}
}

// authorizeRepair is authorizeChange, raised to the scope of the change's
// RepairedBy action: the registry does not bound that action's MinScope by
// the change's.
func (s *Server) authorizeRepair(p core.Principal, v core.ChangeView) error {
	if err := s.authorizeChange(p, v); err != nil {
		return err
	}
	def, ok := s.cfg.Registry.Action(core.ActionRef{Name: v.Action, Version: v.Version})
	if !ok || def.Spec.RepairedBy == "" {
		return nil
	}
	for _, a := range s.cfg.Registry.Actions() {
		if a.Spec.Name == def.Spec.RepairedBy {
			if err := authorizeAction(p, a, v.HostID); err != nil {
				return err
			}
		}
	}
	return nil
}

// requireChangeStepUp asks the caller for a step-up when need holds for the
// definition of the change's action. A definition the controller lacks needs
// none here: authorizeChange has already held such a change to admin.
func (s *Server) requireChangeStepUp(ctx context.Context, v core.ChangeView, need func(core.ActionDef) bool) error {
	def, ok := s.cfg.Registry.Action(core.ActionRef{Name: v.Action, Version: v.Version})
	if !ok || !need(def) {
		return nil
	}
	c, _ := callerFrom(ctx)
	return s.requireElevated(ctx, c)
}

// undoNeedsStepUp is undo's rule. An action with no undo handler is never
// undone, so the engine's change.not_pending answers it, not a code prompt.
func undoNeedsStepUp(def core.ActionDef) bool {
	return def.Handler.Inverse != nil && def.UndoNeedsStepUp()
}

// revertNeedsStepUp is revert's rule: the reverted action's own StepUp.
func revertNeedsStepUp(def core.ActionDef) bool { return def.Spec.StepUp }

// repairNeedsStepUp is repair's rule: the change's action needs step-up to
// undo, or any registered version of its RepairedBy action needs step-up.
func (s *Server) repairNeedsStepUp(def core.ActionDef) bool {
	if def.UndoNeedsStepUp() {
		return true
	}
	if def.Spec.RepairedBy == "" {
		return false
	}
	for _, a := range s.cfg.Registry.Actions() {
		if a.Spec.Name == def.Spec.RepairedBy && a.Spec.StepUp {
			return true
		}
	}
	return false
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	p, v, err := s.visibleChange(r, core.ScopeAdmin)
	var body releaseRequest
	if err == nil {
		err = decodeBody(w, r, &body)
	}
	if n := utf8.RuneCountInString(body.Reason); err == nil && (n < 1 || n > maxReleaseReason) {
		err = invalidField("/reason", fmt.Sprintf("must be 1 to %d characters", maxReleaseReason))
	}
	var res core.ReleaseResult
	if err == nil {
		res, err = s.cfg.Dispatcher.Release(r.Context(), p, v.Ref(), body.Reason)
	}
	if err != nil {
		s.refuse(w, p, v.HostID, err)
		return
	}
	abandoned := res.Abandoned
	if abandoned == nil {
		abandoned = []core.EffectView{}
	}
	writeJSON(w, s.log, http.StatusOK, releaseResponse{Change: s.ownChange(p, res.Change), Abandoned: abandoned})
}

func (s *Server) handleEffects(w http.ResponseWriter, r *http.Request) {
	p, v, err := s.visibleChange(r, core.ScopeRead)
	var effects []core.EffectView
	if err == nil {
		effects, err = s.cfg.Dispatcher.Effects(r.Context(), p, v.Ref())
	}
	if err != nil {
		s.refuse(w, p, v.HostID, err)
		return
	}
	if effects == nil {
		effects = []core.EffectView{}
	}
	if !s.recordVisible(p, v) {
		hideStates(effects)
	}
	writeJSON(w, s.log, http.StatusOK, effectsResponse{Effects: effects})
}

func (s *Server) handleObserve(w http.ResponseWriter, r *http.Request) {
	p, v, err := s.visibleChange(r, core.ScopeAdmin)
	var seq int
	if err == nil {
		seq, err = effectSeq(r)
	}
	var res core.ObserveResult
	if err == nil {
		res, err = s.cfg.Dispatcher.Observe(r.Context(), p, v.Ref(), seq)
	}
	if err != nil {
		s.refuse(w, p, v.HostID, err)
		return
	}
	writeJSON(w, s.log, http.StatusOK, res)
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	p, v, err := s.visibleChange(r, core.ScopeAdmin)
	var seq int
	if err == nil {
		seq, err = effectSeq(r)
	}
	var body resolveRequest
	if err == nil {
		err = decodeBody(w, r, &body)
	}
	if err == nil && body.Resolution != core.ResolutionAccept && body.Resolution != core.ResolutionReconcile {
		err = invalidField("/resolution", "must be accept or reconcile")
	}
	var e core.EffectView
	if err == nil {
		e, err = s.cfg.Dispatcher.Resolve(r.Context(), p, v.Ref(), seq,
			core.ResolveRequest{Resolution: body.Resolution, Resource: body.Resource})
	}
	if err != nil {
		s.refuse(w, p, v.HostID, err)
		return
	}
	writeJSON(w, s.log, http.StatusOK, e)
}

func (s *Server) handleSteps(w http.ResponseWriter, r *http.Request) {
	p, v, err := s.visibleChange(r, core.ScopeRead)
	var steps []core.StepView
	if err == nil {
		steps, err = s.cfg.Dispatcher.Steps(r.Context(), p, v.Ref())
	}
	if err != nil {
		s.refuse(w, p, v.HostID, err)
		return
	}
	if steps == nil {
		steps = []core.StepView{}
	}
	hideStepChildren(s.cfg.Registry, steps)
	for i := range steps {
		hideWords(p, steps[i].Host, steps[i].Error)
	}
	writeJSON(w, s.log, http.StatusOK, stepsResponse{Steps: steps})
}

// hideStepChildren blanks, in place, the child and earlier children of every
// step whose child change the network hides. A step's child runs the step's
// action on the step's host (a controller-side step stores host "", as a
// controller-side change does), so this is the rule handleChange applies when
// the link is followed. The step's state, attempt, deadline and error stay.
func hideStepChildren(reg *core.Registry, steps []core.StepView) {
	for i := range steps {
		st := &steps[i]
		if NetworkVisible(reg, core.ChangeView{Action: st.Action.Name, Version: st.Action.Version, HostID: st.Host}) {
			continue
		}
		st.ChildChangeID = ""
		st.EarlierChildChangeIDs = []string{}
	}
}
