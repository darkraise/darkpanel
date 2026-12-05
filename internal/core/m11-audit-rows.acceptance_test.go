package core

import (
	"strings"
	"testing"
)

func arForward() ActionDef {
	return DefineMutating[echoIn, echoOut](ActionSpec{Name: "demo.user.create", Version: 1, Class: ClassCompensable, Side: SideController,
		ForwardOnly: true, Converges: true}, echo{})
}

func TestA14_TheRegistryRefusesUndoStepUpWithBreakGlass(t *testing.T) {
	def := arForward()
	def.Spec.BreakGlass = true
	def.Spec.UndoStepUp = true
	_, err := NewRegistry(testModule{ID: "demo", Version: 1, Actions: []ActionDef{def}})
	if err == nil {
		t.Fatal("NewRegistry accepted an action with both BreakGlass and UndoStepUp")
	}
	for _, want := range []string{"demo.user.create", "UndoStepUp"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	for name, edit := range map[string]func(*ActionSpec){
		"BreakGlass alone": func(s *ActionSpec) { s.BreakGlass = true },
		"UndoStepUp alone": func(s *ActionSpec) { s.UndoStepUp = true },
	} {
		d := arForward()
		edit(&d.Spec)
		if _, err := NewRegistry(testModule{ID: "demo", Version: 1, Actions: []ActionDef{d}}); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func TestA14_TheRegistryRefusesAnOwnExternalUnitInsideTheModulesOwnUnitSet(t *testing.T) {
	set := OwnedPath{Path: "/etc/systemd/system", Kind: OwnedUnitSet, Pattern: `^darkpanel-job-[a-z0-9][a-z0-9-]{0,39}\.(service|timer)$`}
	mod := func(unit string) Module {
		return testModule{ID: "jobs", Version: 1, OwnedPaths: []OwnedPath{set},
			ExternalUnits: []ExternalUnit{{Name: unit, Ops: []string{UnitOpState}}}}
	}
	_, err := NewRegistry(mod("darkpanel-job-x.service"))
	if err == nil {
		t.Fatal("NewRegistry accepted a module's external unit inside its own unit set")
	}
	for _, want := range []string{"darkpanel-job-x.service", "jobs"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if _, err := NewRegistry(mod("tailscaled.service")); err != nil {
		t.Errorf("an external unit outside the set was refused: %v", err)
	}
}
