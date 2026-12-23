package modules_test

import (
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules"
)

// m12Row is one action of M12 spec section 0, or of the plan's Contracts
// (Repository actions beyond the spec table).
type m12Row struct {
	scope      core.Scope
	stepUp     bool
	undoStepUp bool
	internal   bool
	// adminRecord says that the action records where a destination or a
	// repository is, its key id, or a registry's user, which only admins see.
	adminRecord bool
	// anyHost says that the scope is needed on one host, not on every host: a
	// host admin who is a member may call the action.
	anyHost bool
	// stepOf names the composite whose plan carries this action as a step.
	stepOf string
}

// m12NewDocker are the docker actions M12 adds; the module's older actions
// are M7's and not swept here.
var m12NewDocker = map[string]bool{
	"docker.compose.update": true, "docker.images.check": true, "docker.images.updates": true, "docker.project.autoupdate": true,
	"docker.registry.login": true, "docker.registry.logout": true, "docker.registry.list": true,
}

// m12Table is spec section 0's scope and step-up table. The spec's
// databases.user.password.reset, stacks.stack.secrets.set and
// stacks.stack.key.rotate are registered as databases.user.reset-password,
// stacks.stack.set-secrets and stacks.stack.rotate-key (action names have
// three parts).
func m12Table() map[string]m12Row {
	read, operate, admin := core.ScopeRead, core.ScopeOperate, core.ScopeAdmin
	return map[string]m12Row{
		"backups.destination.create": {scope: admin, adminRecord: true},
		"backups.destination.update": {scope: admin, adminRecord: true},
		"backups.destination.delete": {scope: admin, adminRecord: true},
		"backups.destination.list":   {scope: admin},
		"backups.destination.names":  {scope: admin, anyHost: true},
		"backups.destination.test":   {scope: admin},
		"backups.destination.probe":  {scope: admin, internal: true, adminRecord: true},
		"backups.repo.init":          {scope: admin, adminRecord: true},
		"backups.repo.secret":        {scope: admin, internal: true, adminRecord: true, stepOf: "backups.repo.init"},
		"backups.repo.attach":        {scope: admin, adminRecord: true, stepOf: "backups.repo.init"},
		"backups.repo.store":         {scope: admin, adminRecord: true, stepOf: "backups.repo.init"},
		"backups.repo.adopt":         {scope: admin, adminRecord: true, stepUp: true},
		"backups.repo.check":         {scope: admin, internal: true, adminRecord: true},
		"backups.repo.forget":        {scope: admin, adminRecord: true},
		"backups.repo.credentials":   {scope: admin, adminRecord: true},
		"backups.repo.reveal":        {scope: admin, adminRecord: true, stepUp: true},
		"backups.repo.list":          {scope: read},
		"backups.plan.create":        {scope: admin},
		"backups.plan.update":        {scope: admin},
		"backups.plan.delete":        {scope: admin},
		"backups.plan.enable":        {scope: admin},
		"backups.plan.disable":       {scope: admin},
		"backups.plan.run":           {scope: operate},
		"backups.plan.list":          {scope: read},
		"backups.schedule.check":     {scope: admin},
		"backups.run.list":           {scope: read},
		"backups.snapshot.list":      {scope: read},
		"backups.snapshot.ls":        {scope: read},
		"backups.restore.copy":       {scope: admin},
		"backups.restore.inplace":    {scope: admin, stepUp: true},
		"backups.restore.delete":     {scope: admin},
		"backups.restore.list":       {scope: read},

		"databases.instance.create":     {scope: admin, undoStepUp: true},
		"databases.instance.start":      {scope: operate},
		"databases.instance.stop":       {scope: operate},
		"databases.instance.restart":    {scope: operate},
		"databases.instance.update":     {scope: operate},
		"databases.instance.autoupdate": {scope: admin},
		"databases.instance.remove":     {scope: admin},
		"databases.volume.delete":       {scope: admin},
		"databases.database.create":     {scope: admin},
		"databases.database.drop":       {scope: admin},
		"databases.user.create":         {scope: admin, stepUp: true},
		"databases.user.drop":           {scope: admin},
		"databases.user.reset-password": {scope: admin, stepUp: true},
		"databases.superuser.reveal":    {scope: admin, stepUp: true},
		"databases.instance.list":       {scope: read},
		"databases.instance.get":        {scope: read},

		"stacks.stack.create":      {scope: admin},
		"stacks.stack.edit":        {scope: admin},
		"stacks.stack.set-secrets": {scope: admin, stepUp: true},
		"stacks.stack.rotate-key":  {scope: admin, stepUp: true},
		"stacks.stack.trust":       {scope: admin, stepUp: true},
		"stacks.stack.untrust":     {scope: admin, undoStepUp: true},
		"stacks.stack.fetch":       {scope: operate},
		"stacks.stack.deploy":      {scope: operate},
		"stacks.stack.update":      {scope: operate},
		"stacks.stack.delete":      {scope: admin},
		"stacks.stack.list":        {scope: read},
		"stacks.stack.get":         {scope: read},

		"docker.compose.update":     {scope: operate},
		"docker.images.check":       {scope: operate},
		"docker.images.updates":     {scope: read},
		"docker.project.autoupdate": {scope: admin},
		"docker.registry.login":     {scope: admin, stepUp: true, adminRecord: true},
		"docker.registry.logout":    {scope: admin, adminRecord: true},
		"docker.registry.list":      {scope: admin},
	}
}

func m12Swept(module, name string) bool {
	switch module {
	case "backups", "databases", "stacks":
		return true
	case "docker":
		return m12NewDocker[name]
	}
	return false
}

func TestM12Scopes(t *testing.T) {
	table := m12Table()
	seen := map[string]bool{}
	for _, m := range modules.All() {
		for _, a := range m.Manifest().Actions {
			s := a.Spec
			if !m12Swept(m.Manifest().ID, s.Name) {
				continue
			}
			seen[s.Name] = true
			want, ok := table[s.Name]
			if !ok {
				t.Errorf("%s is registered but not in the spec section 0 table", s.Name)
				continue
			}
			if got := core.RequiredScope(s); got != want.scope {
				t.Errorf("%s needs %q; want %q", s.Name, got, want.scope)
			}
			if s.StepUp != want.stepUp {
				t.Errorf("%s StepUp = %v; want %v", s.Name, s.StepUp, want.stepUp)
			}
			if s.UndoStepUp != want.undoStepUp {
				t.Errorf("%s UndoStepUp = %v; want %v", s.Name, s.UndoStepUp, want.undoStepUp)
			}
			if s.AdminRecord != want.adminRecord {
				t.Errorf("%s AdminRecord = %v; want %v", s.Name, s.AdminRecord, want.adminRecord)
			}
			if s.AnyHostScope != want.anyHost {
				t.Errorf("%s AnyHostScope = %v; want %v", s.Name, s.AnyHostScope, want.anyHost)
			}
			if s.Internal != want.internal {
				t.Errorf("%s Internal = %v; want %v (an internal read has no API route)", s.Name, s.Internal, want.internal)
			}
			if s.Reveal && !s.StepUp {
				t.Errorf("%s reveals a secret without step-up", s.Name)
			}
			if want.stepOf != "" {
				parent := spec(t, want.stepOf)
				if parent.Class != core.ClassComposite {
					t.Errorf("%s is a %s, want the composite carrying %s", want.stepOf, parent.Class, s.Name)
				}
				if p := core.RequiredScope(parent); !p.Allows(core.RequiredScope(s)) {
					t.Errorf("%s needs %q, above its composite %s's %q", s.Name, core.RequiredScope(s), want.stepOf, p)
				}
			}
		}
	}
	for name := range table {
		if !seen[name] {
			t.Errorf("%s is in the spec section 0 table but not registered", name)
		}
	}
	// A viewer holds read, an operator operate.
	for name, row := range table {
		if row.scope != core.ScopeRead && core.ScopeRead.Allows(row.scope) {
			t.Errorf("%s (%s) is open to a viewer", name, row.scope)
		}
		if row.scope == core.ScopeAdmin && core.ScopeOperate.Allows(row.scope) {
			t.Errorf("%s (admin) is open to an operator", name)
		}
	}
}
