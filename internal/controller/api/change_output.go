package api

import (
	"encoding/json"
	"net/http"
)

// handleChangeOutput serves POST /api/v1/changes/{id}/output: the
// unredacted output of a completed top-level composite or LongRunning
// change, once, to the principal that applied it. Both answer their apply
// before they complete, so this is where a secret the output carries, such
// as a recovery kit's password or a new database password, reaches its
// caller. It asks for no step-up of its own: the value is new and only its
// applier can take it. Every other case is change_not_found.
func (s *Server) handleChangeOutput(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c, _ := callerFrom(r.Context())
	id := r.PathValue("id")
	// Not visibleChange: it hides a host-less composite with a controller
	// step from a principal limited to some hosts, even its own, and the
	// engine already serves only the principal that applied the change.
	v, err := s.cfg.Dispatcher.Change(r.Context(), c.principal, id)
	if err == nil && !s.networkVisible(v) {
		err = errHiddenChange(id)
	}
	// The actor's scope may have dropped since the apply.
	if err == nil {
		err = s.authorizeChange(c.principal, v)
	}
	var out json.RawMessage
	if err == nil {
		out, err = s.cfg.Dispatcher.TakeOutput(r.Context(), c.principal, v.Ref())
	}
	if err != nil {
		s.refuse(w, c.principal, v.HostID, err)
		return
	}
	writeJSON(w, s.log, http.StatusOK, revealResponse{Value: orNull(out)})
}
