package docker

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// A container that a backup run or a restore keeps stopped, one of the volume
// it works on, and that volume are left alone by every action on them and by
// the undos, with the words that name the run.
func TestHeldByABackup(t *testing.T) {
	ctx := context.Background()
	const says = "the run of backup plan nightly keeps the containers of volume data stopped until it ends"
	onVolume := func(c *dockerapi.ContainerJSON) {
		c.Mounts = []dockerapi.MountPoint{{Type: "bind", Source: "/srv"}, {Type: "volume", Name: "logs"}, {Type: "volume", Name: "data"}}
	}
	web, data := core.Effect{Resource: containerResource(dkID("web")), State: core.EffectMade}, core.Effect{Resource: volumeResource("data"), State: core.EffectMade}
	web.Before.State = json.RawMessage(`{"running":true}`)
	for name, tt := range map[string]struct {
		def    func(dk) core.ActionDef
		in     string
		effect core.Effect // of the change to undo; none when it cannot be undone
	}{
		"container.start":   {dk.containerStart, `{"container":"web"}`, web},
		"container.stop":    {dk.containerStop, `{"container":"web"}`, web},
		"container.restart": {dk.containerRestart, `{"container":"web"}`, web},
		"container.remove":  {dk.containerRemove, `{"container":"web"}`, core.Effect{}},
		"volume.create":     {dk.volumeCreate, "", data},
		"volume.remove":     {dk.volumeRemove, `{"volume":"data"}`, core.Effect{}},
	} {
		for by, held := range map[string]func(container string, volumes []string) bool{
			"itself":        func(container string, _ []string) bool { return container == dkID("web") || container == "" },
			"by its volume": func(_ string, volumes []string) bool { return slices.Contains(volumes, "data") },
			"not at all":    func(string, []string) bool { return false },
		} {
			t.Run(name+", held "+by, func(t *testing.T) {
				h := newDKHost(t)
				h.docker.volumes["data"] = dkVolume("data", nil)
				if tt.effect.Resource != data.Resource && name != "volume.remove" {
					h.docker.put(dkContainer("web", onVolume))
				}
				k := h.dk()
				k.d.held = func(_ context.Context, container string, volumes ...string) error {
					if held(container, volumes) {
						return errcode.New(errcode.BackupsBusy, says)
					}
					return nil
				}
				handler := tt.def(k).Handler
				check := func(what string, err error) {
					t.Helper()
					if by == "not at all" {
						if err != nil {
							t.Errorf("%s: %v", what, err)
						}
						return
					}
					if e := errcode.From(err); e.Code != errcode.BackupsBusy || e.Detail != says {
						t.Errorf("%s: %v, want %s and %q", what, err, errcode.BackupsBusy, says)
					}
					if calls := h.docker.calls(); slices.ContainsFunc(calls, func(c string) bool {
						return slices.Contains([]string{"StartContainer", "StopContainer", "RestartContainer", "RemoveContainer", "RemoveVolume"}, c)
					}) || len(h.journal.effects()) != 0 {
						t.Errorf("%s: engine calls %v and effects %v, want nothing changed", what, calls, h.journal.effects())
					}
				}
				if tt.in != "" {
					_, err := handler.Plan(ctx, h.env(""), json.RawMessage(tt.in))
					check("plan", err)
				}
				if tt.effect.Resource != "" {
					check("the check before an undo", handler.UndoCheck(ctx, h.env("c1"), []core.Effect{tt.effect}))
					_, err := handler.Inverse(ctx, h.env("c1"), tt.effect)
					check("undo", err)
					if err != nil && !core.IsDefinite(err) {
						t.Errorf("the undo's refusal is not definite: %v", err)
					}
				}
				if tt.in != "" {
					_, err := handler.Apply(ctx, h.env("c1"), json.RawMessage(tt.in))
					check("apply", err)
					if err != nil && !core.IsDefinite(err) {
						t.Errorf("apply's refusal is not definite: %v", err)
					}
				}
			})
		}
	}
}

// The undo of a Compose restart does not start a container that a backup keeps
// stopped.
func TestUndoOfAComposeRestartLeavesWhatABackupHolds(t *testing.T) {
	ctx := context.Background()
	h := newDKHost(t)
	h.docker.put(dkContainer("web"))
	k := h.dk()
	k.d.held = func(context.Context, string, ...string) error { return errcode.New(errcode.BackupsBusy, "held") }
	e := core.Effect{Resource: containerResource(dkID("web")), State: core.EffectMade}
	handler := k.composeRestart().Handler
	_, err := handler.Inverse(ctx, h.env("c1"), e)
	for what, err := range map[string]error{"check": handler.UndoCheck(ctx, h.env("c1"), []core.Effect{e}), "undo": err} {
		if errcode.From(err).Code != errcode.BackupsBusy || !core.IsDefinite(err) {
			t.Errorf("%s: %v, want a definite %s", what, err, errcode.BackupsBusy)
		}
	}
	if slices.Contains(h.docker.calls(), "StartContainer") {
		t.Error("the undo started the container that a backup holds")
	}
}

// The check before an undo leaves what it cannot tell to the undo.
func TestHeldCheckOfAnUndoThatCannotTell(t *testing.T) {
	h := newDKHost(t)
	k := h.dk()
	k.d.held = func(context.Context, string, ...string) error { return errcode.New(errcode.BackupsBusy, "held") }
	for _, e := range []core.Effect{
		{Resource: containerResource(dkID("gone")), State: core.EffectMade},
		{Resource: containerResource(dkID("gone")), State: core.EffectUndone},
	} {
		if err := k.containerStart().Handler.UndoCheck(context.Background(), h.env("c1"), []core.Effect{e}); err != nil {
			t.Errorf("effect %+v: %v", e, err)
		}
	}
}
