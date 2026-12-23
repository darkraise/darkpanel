package npm

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// While a backup run or a restore works on a volume of the instance, neither
// an action nor an undo removes or recreates its container and volumes.
func TestHeldByABackup(t *testing.T) {
	ctx := context.Background()
	busy := func(n nm, volume string) nm {
		n.d.held = func(_ context.Context, _ string, volumes ...string) error {
			if slices.Contains(volumes, volume) {
				return errcode.New(errcode.BackupsBusy, "the run of backup plan nightly keeps the containers of volume "+volume+" stopped until it ends")
			}
			return nil
		}
		return n
	}
	refused := func(t *testing.T, h *thHost, mark int, what string, err error) {
		t.Helper()
		if errcode.From(err).Code != errcode.BackupsBusy {
			t.Errorf("%s: %v, want %s", what, err, errcode.BackupsBusy)
		}
		for _, call := range h.docker.calls()[mark:] {
			if slices.Contains(append(slices.Clone(dpMutations), "PullImage"), call) {
				t.Errorf("%s: the engine was asked for %s", what, call)
			}
		}
	}
	for _, volume := range []string{dataVolume, certVolume} {
		actions := map[string]func(t *testing.T) (*thHost, core.ErasedHandler){
			"remove": func(t *testing.T) (*thHost, core.ErasedHandler) {
				h, _ := rmDeployed(t)
				return h, busy(h.nm(), volume).instanceRemove().Handler
			},
			"upgrade": func(t *testing.T) (*thHost, core.ErasedHandler) {
				s := upNewSetup(t, upFromImage, true)
				return s.h, busy(s.h.nm(), volume).instanceUpgrade().Handler
			},
		}
		for name, setup := range actions {
			t.Run(name+" while "+volume+" is held", func(t *testing.T) {
				h, handler := setup(t)
				h.addChange("c2", "npm.instance."+name)
				mark := len(h.docker.calls())
				_, err := handler.Plan(ctx, h.env(""), json.RawMessage(`{}`))
				refused(t, h, mark, "plan", err)
				_, err = handler.Apply(ctx, h.env("c2"), json.RawMessage(`{}`))
				refused(t, h, mark, "apply", err)
				if !core.IsDefinite(err) {
					t.Errorf("apply's refusal is not definite: %v", err)
				}
			})
		}
		t.Run("the undo of a deploy while "+volume+" is held", func(t *testing.T) {
			h, n := dpDeployed(t)
			handler := busy(n, volume).instanceDeploy().Handler
			mark, effects := len(h.docker.calls()), h.journal.effects()
			refused(t, h, mark, "the check before the undo", handler.UndoCheck(ctx, h.env("c1"), effects))
			for _, e := range effects {
				if noun, _, _, _ := creationOf(e.Resource); noun != nounContainer && noun != nounVolume {
					continue
				}
				_, err := handler.Inverse(ctx, h.env("c1"), e)
				refused(t, h, mark, "undo of "+e.Resource, err)
				if !core.IsDefinite(err) {
					t.Errorf("the refusal to undo %s is not definite: %v", e.Resource, err)
				}
			}
		})
		t.Run("the undo of an upgrade while "+volume+" is held", func(t *testing.T) {
			f := urSetup(t)
			f.replace(urTo)
			f.record("done", "", f.archives())
			handler := busy(f.h.nm(), volume).instanceUpgrade().Handler
			mark, e := f.mark(), core.Effect{ChangeID: urChange, Resource: urResource, State: core.EffectMade}
			refused(t, f.h, mark, "the check before the undo", handler.UndoCheck(ctx, f.h.env(urChange), []core.Effect{e}))
			_, err := handler.Inverse(ctx, f.h.env(urChange), e)
			refused(t, f.h, mark, "the undo", err)
			if !core.IsDefinite(err) {
				t.Errorf("the undo's refusal is not definite: %v", err)
			}
		})
	}
}
