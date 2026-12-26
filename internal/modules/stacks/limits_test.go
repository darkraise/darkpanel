package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform"
)

// Whatever reads a repository's content gets a memory limit: git unpacks what
// the server sends and the tree of a commit, Compose the files in it.
func TestRunsOnARepositoryHaveAMemoryLimit(t *testing.T) {
	r, _ := deployed(t)
	for range 2 { // The first clones, the second fetches.
		if _, err := r.planDeploy("shop", c1); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]core.Memory{"clone": maxFetchMemory, "fetch": maxFetchMemory, "archive": maxRunMemory, "checkout": maxRunMemory, "config": maxRunMemory}
	seen := map[string]bool{}
	for _, c := range r.run.calls {
		for verb, limit := range want {
			if slices.Contains(c.Args, verb) {
				seen[verb] = true
				if c.MaxMemory != limit {
					t.Errorf("%s ran with a limit of %s, want %s", verb, c.MaxMemory, limit)
				}
			}
		}
	}
	if len(seen) != len(want) {
		t.Errorf("only %v ran, want each of %v", seen, want)
	}
}

// ends answers as the runner does when the caller's time is up.
func ends(ctx context.Context) error {
	<-ctx.Done()
	return fmt.Errorf("platform: a program: %w", context.Cause(ctx))
}

// A repository that asks for too much time or memory is refused, which frees
// the stack's mutex. The refusal is an answer: an automatic deploy that had
// none would be tried again at every tick. A busy host cuts a plan short as
// well, so that is an answer only when the plan after the next fetch ends so
// too.
func TestPlansEndOnGreedyRepositories(t *testing.T) {
	for name, c := range map[string]struct {
		greedy   func(r *deployRig)
		code     errcode.Code
		says     string
		cutShort bool
	}{
		"a config without end": {func(r *deployRig) {
			r.m.d.config = 50 * time.Millisecond
			r.w.onConfig = func(ctx context.Context) (core.CmdResult, error) { return core.CmdResult{}, ends(ctx) }
		}, errcode.DockerComposeUnavailable, "was stopped after 50ms", true},
		"a config that takes all memory": {func(r *deployRig) {
			r.w.onConfig = func(context.Context) (core.CmdResult, error) {
				return core.CmdResult{ExitCode: 2, Stderr: []byte("TOKEN=hunter2\nSIGSEGV: segmentation violation\n\ngoroutine 0 gp=0x1:\n")}, nil
			}
		}, errcode.DockerComposeUnavailable, "crashed, as it does at its limit of 512 MiB of memory", false},
		"a config whose Compose is killed": {func(r *deployRig) {
			r.w.onConfig = func(context.Context) (core.CmdResult, error) { return core.CmdResult{ExitCode: 255}, nil }
		}, errcode.DockerComposeUnavailable, "was killed", true},
		"a config whose docker is killed": {func(r *deployRig) {
			r.w.onConfig = func(context.Context) (core.CmdResult, error) { return core.CmdResult{ExitCode: -1}, nil }
		}, errcode.DockerComposeUnavailable, "was killed", true},
		"a config that prints too much": {func(r *deployRig) {
			r.w.onConfig = func(context.Context) (core.CmdResult, error) {
				return core.CmdResult{}, errcode.New(errcode.ExecOutputTooLarge, "/usr/bin/docker wrote more than 4 MiB")
			}
		}, errcode.DockerComposeUnavailable, "resolves to more than 4 MiB", false},
		"an archive without end": {func(r *deployRig) {
			r.m.d.plan = 300 * time.Millisecond
			r.w.onArchive = ends
		}, errcode.Unavailable, "did not end within 300ms", true},
		"a tree that takes all memory": {func(r *deployRig) {
			r.w.onArchive = func(context.Context) error {
				return &platform.StreamExit{Path: platform.GitPath, Code: 128, Stderr: "fatal: Out of memory, malloc failed (tried to allocate 1048576 bytes)\n"}
			}
		}, errcode.InvalidInput, "holds too many files", false},
		"an archive git is killed over": {func(r *deployRig) {
			r.w.onArchive = func(context.Context) error { return &platform.StreamExit{Path: platform.GitPath, Code: -1} }
		}, errcode.Unavailable, "git archive of commit c2c2c2c", true},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := deployed(t)
			r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
			r.exec("UPDATE stacks_stacks SET auto_deploy = 1")
			c.greedy(r)
			env := r.planEnv()
			env.Principal = autoDeployer
			plan := func() {
				t.Helper()
				_, err := r.handler().Plan(context.Background(), env, DeployInput{Name: "shop", Commit: c2})
				wantCode(t, err, c.code)
				if !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "hunter2") {
					t.Errorf("error %q, want it to say %q and nothing Compose printed", err, c.says)
				}
			}
			plan()
			if c.cutShort {
				if s := r.list()[0]; s.Head != c2 || s.Auto != nil || s.AutoDue {
					t.Errorf("one plan that was cut short left auto %+v and c2 due: %t; want neither", s.Auto, s.AutoDue)
				}
				clock := r.env.Clock.(*coretest.FakeClock)
				clock.Advance(2 * time.Second)
				// The controller read the list before the plan ended. The fetch of
				// this plan is its own, and not the next one.
				if _, err := r.handler().Plan(context.Background(), env, DeployInput{Name: "shop", Commit: c2}); errcode.From(err).Code != errcode.ChangeBusy {
					t.Errorf("a plan right after one that was cut short: %v, want it refused as busy", err)
				}
				clock.Advance(5 * time.Minute)
				if _, err := (fetch{m: r.m}).Read(context.Background(), env, FetchInput{Name: "shop"}); err != nil {
					t.Fatal(err)
				}
				if s := r.list()[0]; s.Auto != nil || !s.AutoDue {
					t.Errorf("after the next fetch auto is %+v and c2 due: %t; want it due once more", s.Auto, s.AutoDue)
				}
				plan()
			}
			if s := r.list()[0]; s.AutoDue || s.Auto == nil || s.Auto.Commit != c2 || s.Auto.Result != autoRefused || s.Auto.Code != string(c.code) {
				t.Errorf("the plan left auto %+v and c2 due: %t; want c2 refused with %s", s.Auto, s.AutoDue, c.code)
			}
			dir := filepath.Join(r.treeDir, "shop")
			if unlock, ok, err := tryLockStack(dir); err != nil || !ok {
				t.Errorf("the stack is still held (%v)", err)
			} else {
				unlock()
			}
			if left, _ := filepath.Glob(filepath.Join(dir, planDirPrefix+"*")); len(left) > 0 {
				t.Errorf("the plan left %v", left)
			}
		})
	}
}

// On a busy disk a sync of each file made the plan of a repository of 4800
// files take 160 seconds.
func TestAPlanSyncsNothingItRemoves(t *testing.T) {
	r, _ := deployed(t)
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose, "conf/a": "a", "conf/b/c": "c"})
	var kept []string
	env := r.planEnv()
	env.Files = countedFiles{FileWriter: env.Files, written: &kept}
	if _, err := r.handler().Plan(context.Background(), env, DeployInput{Name: "shop", Commit: c2}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(kept, "shop/repo/compose.yaml") {
		t.Fatalf("the plan wrote %q; want the checkout's Compose file among them, or this test shows nothing", kept)
	}
	if i := slices.IndexFunc(kept, func(p string) bool { return strings.HasPrefix(p, "shop/"+planDirPrefix) }); i >= 0 {
		t.Errorf("the plan synced %q, which it removes", kept[i:])
	}
}

// A deploy checks out what its plan may not have seen, so its own config has
// the limit too, and the previous commit comes back.
func TestDeployEndsAGreedyConfig(t *testing.T) {
	r, first := deployed(t)
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
	r.m.d.config = 50 * time.Millisecond
	r.w.onConfig = func(ctx context.Context) (core.CmdResult, error) { return core.CmdResult{}, ends(ctx) }
	at := r.w.mark()
	_, _, err := r.deploy("shop", c2)
	wantCode(t, err, errcode.DockerComposeUnavailable)
	if got := r.w.since(at); !slices.Equal(got, []string{"checkout c2", "checkout c1"}) || r.w.running("shop")["web"] != first {
		t.Errorf("events = %q, web runs %s; want c1 checked out again and nothing started", got, r.w.running("shop")["web"])
	}
}

// checkTree is CheckRaw on a checkout of files, with compose.yaml as its one
// Compose file unless others are named.
func checkTree(t *testing.T, files map[string]string, composeFiles ...string) []Violation {
	t.Helper()
	repo, data := policyRepo(t, "accept")
	for rel, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, rel)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, rel), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if len(composeFiles) == 0 {
		composeFiles = []string{"compose.yaml"}
	}
	_, vs := checkRaw(t, repo, repo, composeFiles, data)
	return vs
}

// Compose 5.1.4 looks for a cycle in the first file of an include entry alone,
// and follows any other for ever.
func TestPolicyRefusesIncludeCycles(t *testing.T) {
	const web, other = "services:\n  web:\n    image: nginx:1\n", "services:\n  other:\n    image: nginx:1\n"
	back := func(file, at string) []Violation {
		return []Violation{{File: file, Key: at + " leads back to this file"}}
	}
	for name, c := range map[string]struct {
		files map[string]string
		first []string
		want  []Violation
	}{
		"a file that includes itself": {map[string]string{"compose.yaml": "include: [compose.yaml]\n" + web}, nil, back("compose.yaml", "include[0].path")},
		"as the second path of an entry": {map[string]string{"compose.yaml": "include:\n  - other.yaml\n  - path: [b.yaml, compose.yaml]\n" + web, "b.yaml": "services: {}\n", "other.yaml": other},
			nil, back("compose.yaml", "include[1].path")},
		"through another file": {map[string]string{"compose.yaml": "include:\n  - path: [b.yaml, s/c.yaml]\n" + web, "b.yaml": "services: {}\n", "s/c.yaml": "include:\n  - path: [b.yaml, compose.yaml]\n" + other},
			nil, back("s/c.yaml", "include[0].path")},
		"below the first file": {map[string]string{"compose.yaml": "include: [b.yaml]\n" + web, "b.yaml": "include:\n  - path: [c.yaml, b.yaml]\n" + other, "c.yaml": "services: {}\n"},
			nil, back("b.yaml", "include[0].path")},

		// Compose gets done with these.
		"a file that two others include":                {map[string]string{"compose.yaml": "include: [b.yaml, c.yaml]\n" + web, "b.yaml": "include: [d.yaml]\nservices: {}\n", "c.yaml": "include: [d.yaml]\nservices: {}\n", "d.yaml": other}, nil, nil},
		"a file named twice":                            {map[string]string{"compose.yaml": "include:\n  - path: [b.yaml, b.yaml]\n  - b.yaml\n" + web, "b.yaml": other}, nil, nil},
		"an included file that extends the first":       {map[string]string{"compose.yaml": "include: [apps/b.yaml]\n" + web, "apps/b.yaml": "services:\n  b:\n    extends: {file: ../compose.yaml, service: web}\n"}, nil, nil},
		"an extended file that includes the first":      {map[string]string{"compose.yaml": "services:\n  web:\n    extends: {file: b.yaml, service: other}\n", "b.yaml": "include: [compose.yaml]\n" + other}, nil, nil},
		"a second Compose file that includes the first": {map[string]string{"compose.yaml": web, "b.yaml": "include: [compose.yaml]\n" + other}, []string{"compose.yaml", "b.yaml"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := checkTree(t, c.files, c.first...); !slices.Equal(got, c.want) {
				t.Errorf("violations %v, want %v", got, c.want)
			}
		})
	}
}

// Compose reads a file again each time one includes it, and takes some 10 ms
// for each.
func TestPolicyBoundsTheFilesToRead(t *testing.T) {
	service := func(i int) string { return fmt.Sprintf("services:\n  s%d:\n    image: nginx:1\n", i) }
	// flat includes n files, chain has n files that each include the next, and
	// doubling has levels of two files that each include both of the next.
	flat := func(n int) map[string]string {
		files := map[string]string{"compose.yaml": service(0)}
		for i := 1; i <= n; i++ {
			files[fmt.Sprintf("f%d.yaml", i)] = service(i)
			files["compose.yaml"] += map[bool]string{true: "include:\n"}[i == 1] + fmt.Sprintf("  - f%d.yaml\n", i)
		}
		return files
	}
	chain := func(n int) map[string]string {
		files := map[string]string{"compose.yaml": service(0) + "include: [f1.yaml]\n"}
		for i := 1; i <= n; i++ {
			files[fmt.Sprintf("f%d.yaml", i)] = service(i) + map[bool]string{true: fmt.Sprintf("include: [f%d.yaml]\n", i+1)}[i < n]
		}
		return files
	}
	doubling := func(n int) map[string]string {
		files := map[string]string{"compose.yaml": service(0) + "include: [a1.yaml, b1.yaml]\n"}
		for i := 1; i <= n; i++ {
			for j, side := range []string{"a", "b"} {
				files[fmt.Sprintf("%s%d.yaml", side, i)] = service(2*i+j) + map[bool]string{true: fmt.Sprintf("include: [a%d.yaml, b%d.yaml]\n", i+1, i+1)}[i < n]
			}
		}
		return files
	}
	extended := map[string]string{"compose.yaml": "services:\n"}
	for i := range maxFiles {
		extended["compose.yaml"] += fmt.Sprintf("  s%d:\n    extends: {file: f%d.yaml, service: s%d}\n", i, i, i)
		extended[fmt.Sprintf("f%d.yaml", i)] = service(i)
	}
	tooMany := []Violation{{File: "compose.yaml", Key: errTooManyFiles.Error()}}
	for name, c := range map[string]struct {
		files map[string]string
		want  []Violation
	}{
		"as many as allowed":                {flat(maxFiles - 1), nil},
		"one more":                          {flat(maxFiles), tooMany},
		"few files, read 511 times":         {doubling(8), tooMany},
		"few files, read 2 to the 61 times": {doubling(60), tooMany},
		"few files, read 255 times":         {doubling(7), nil},
		"nested as deep as allowed":         {chain(maxNested), nil},
		"nested deeper":                     {chain(maxNested + 1), []Violation{{File: "compose.yaml", Key: errTooNested.Error()}}},
		"many documents":                    {map[string]string{"compose.yaml": strings.Repeat("---\nservices: {}\n", maxFiles+1)}, tooMany},
		"many extended files":               {extended, tooMany},
	} {
		t.Run(name, func(t *testing.T) {
			if got := checkTree(t, c.files); !slices.Equal(got, c.want) {
				t.Errorf("violations %v, want %v", got, c.want)
			}
		})
	}
}

// What the check itself reads is bounded: the agent holds it in memory.
func TestPolicyBoundsAFile(t *testing.T) {
	web := "services:\n  web:\n    image: nginx:1\n"
	refused := func(file string, err error) []Violation { return []Violation{{File: file, Key: err.Error()}} }
	aliases := func(kind string, levels int) string {
		text := web + "x-a0: &a0 " + map[string]string{"list": "[a]", "merge": "{a: 1}"}[kind] + "\n"
		for i := 1; i <= levels; i++ {
			uses := strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 9), ", ")
			text += fmt.Sprintf("x-a%d: &a%d "+map[string]string{"list": "[%s]", "merge": "{<<: [%s]}"}[kind]+"\n", i, i, uses)
		}
		return text
	}
	nested := web + "x-a0: &a0 [a]\n"
	for i := 1; i <= maxLevels; i++ {
		nested += fmt.Sprintf("x-a%d: &a%d [*a%d]\n", i, i, i-1)
	}
	keys := strings.Builder{}
	for i := range maxValues {
		fmt.Fprintf(&keys, "k%d: ,", i)
	}
	many := web + "x-a: [" + strings.Repeat("a,", maxValues/4-100) + "]\n"
	const six = "include: [b.yaml, c.yaml, d.yaml, e.yaml, f.yaml]\n"
	notes := web + strings.Repeat("# a comment\n", maxFileSize*3/4/12)
	chain := map[string]string{"compose.yaml": "include: [c1.yaml]\n" + notes}
	for i := 1; i < 10; i++ {
		chain[fmt.Sprintf("c%d.yaml", i)] = map[bool]string{true: fmt.Sprintf("include: [c%d.yaml]\n", i+1)}[i < 9] + notes
	}
	grown := web + "x-a: &a " + strings.Repeat("a", maxFileSize/64) + "\nx-b: [" + strings.TrimSuffix(strings.Repeat("*a, ", 47), ", ") + "]\n"
	big := web + "x-a: " + strings.Repeat("a", maxFileSize*3/4) + "\n"
	for name, c := range map[string]struct {
		files map[string]string
		want  []Violation
	}{
		"a file of many megabytes":           {map[string]string{"compose.yaml": web + strings.Repeat("# a comment\n", 1<<20)}, refused("compose.yaml", errFileSize)},
		"a large file":                       {map[string]string{"compose.yaml": big}, nil},
		"large files together":               {map[string]string{"compose.yaml": six + big, "b.yaml": big, "c.yaml": big, "d.yaml": big, "e.yaml": big, "f.yaml": big}, refused("f.yaml", errTogether)},
		"comments, each file below the last": {chain, refused("c5.yaml", errTogether)},
		"small files that grow together":     {map[string]string{"compose.yaml": six + grown, "b.yaml": grown, "c.yaml": grown, "d.yaml": grown, "e.yaml": grown, "f.yaml": grown}, refused("compose.yaml", errTogether)},
		"a deep nesting":                     {map[string]string{"compose.yaml": web + "x-a: " + strings.Repeat("[", 9000) + strings.Repeat("]", 9000) + "\n"}, refused("compose.yaml", errTooDeep)},
		"a nesting no honest file has":       {map[string]string{"compose.yaml": web + "x-a: " + strings.Repeat("[", maxLevels) + strings.Repeat("]", maxLevels) + "\n"}, refused("compose.yaml", errTooDeep)},
		"a nesting of 50 levels":             {map[string]string{"compose.yaml": web + "x-a: " + strings.Repeat("[", 50) + strings.Repeat("]", 50) + "\n"}, nil},
		"a deep nesting made of aliases":     {map[string]string{"compose.yaml": nested}, refused("compose.yaml", errTooDeep)},
		"many values":                        {map[string]string{"compose.yaml": web + "x-a: [" + strings.Repeat("a,", maxValues) + "]\n"}, refused("compose.yaml", errTooManyValues)},
		"many keys":                          {map[string]string{"compose.yaml": web + "x-a: {" + keys.String() + "}\n"}, refused("compose.yaml", errTooManyValues)},
		"aliases that grow ninefold a line":  {map[string]string{"compose.yaml": aliases("list", 60)}, refused("compose.yaml", errTooManyValues)},
		"merges that grow and leave no key":  {map[string]string{"compose.yaml": aliases("merge", 60)}, refused("compose.yaml", errTooManyValues)},
		"an anchor inside itself":            {map[string]string{"compose.yaml": web + "x-a: &a [*a]\n"}, refused("compose.yaml", errNotYAML)},
		"values of four files":               {map[string]string{"compose.yaml": "include: [b.yaml, c.yaml, d.yaml]\n" + many, "b.yaml": many, "c.yaml": many, "d.yaml": many}, nil},
		"values of one file more":            {map[string]string{"compose.yaml": "include: [b.yaml, c.yaml, d.yaml, e.yaml]\n" + many, "b.yaml": many, "c.yaml": many, "d.yaml": many, "e.yaml": many}, refused("e.yaml", errTooManyValues)},
	} {
		t.Run(name, func(t *testing.T) {
			at := time.Now()
			if got := checkTree(t, c.files); !slices.Equal(got, c.want) {
				t.Errorf("violations %v, want %v", got, c.want)
			}
			if d := time.Since(at); d > 5*time.Second {
				t.Errorf("the check took %s", d)
			}
		})
	}
}

// Each directory of a path is looked up by itself, which takes 50 ms for a path
// through 900 of them, and a file can name thousands of paths.
func TestPolicyBoundsAPath(t *testing.T) {
	for levels, want := range map[int][]Violation{maxLevels: nil, maxLevels + 1: {{File: "compose.yaml", Service: "web", Key: "env_file"}}} {
		name := strings.Repeat("a/", levels-1) + "x.env"
		if got := checkTree(t, map[string]string{name: "A=1\n", "compose.yaml": "services:\n  web:\n    image: nginx:1\n    env_file: ./" + name + "\n"}); !slices.Equal(got, want) {
			t.Errorf("a path of %d levels: violations %v, want %v", levels, got, want)
		}
	}
}

// The agent's answer has a limit of 4 MiB, above which the operator reads of a
// too large answer and not of the refusal.
func TestARefusalStaysShort(t *testing.T) {
	long := strings.Repeat("a", 100000)
	text := "services:\n  web:\n    image: nginx:1\n    ? " + long + "\n    : 1\n"
	for i := range 5000 {
		text += fmt.Sprintf("    key%05d: 1\n", i)
	}
	vs := checkTree(t, map[string]string{"compose.yaml": text})
	if len(vs) != 5001 {
		t.Fatalf("%d violations, want 5001", len(vs))
	}
	err := errcode.From(restricted(vs))
	if want := fmt.Sprintf("; and %d more; an admin can", 5001-maxNamed); !strings.Contains(err.Detail, want) || len(err.Detail) > 10000 {
		t.Errorf("the refusal has %d bytes: %.300s …; want at most 10000 with %q", len(err.Detail), err.Detail, want)
	}
	if last := (errcode.FieldError{Path: fmt.Sprintf("/and %d more", 5001-maxNamed), Message: "all files"}); len(err.Fields) != maxNamed+1 || err.Fields[maxNamed] != last {
		t.Errorf("%d fields, the last %+v; want %d and %+v", len(err.Fields), err.Fields[len(err.Fields)-1], maxNamed+1, last)
	}
}

// Commits, services, their keys and data directories have names of the
// repository's making, and stand in answers that have a limit of 4 MiB. One above
// it is no answer: the stack's page cannot be read, and an automatic deploy is
// asked for again at every tick.
func TestAnswersStayShort(t *testing.T) {
	size := func(v any) int {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return len(b)
	}
	log := parseLog([]byte(c1 + "\x1f" + strings.Repeat("ü", 1<<19) + "\x1f2026-12-01T10:00:00Z\x1f" + strings.Repeat("é", 1<<19) + "\n"))
	if len(log) != 1 || size(log) > 1000 || !strings.HasSuffix(log[0].Subject, "éé…") || !strings.HasSuffix(log[0].Author, "üü…") {
		t.Errorf("a commit with a subject and an author of 1 MiB takes %d bytes, want at most 1000 and both cut", size(log))
	}

	r, _ := deployed(t)
	const services, dirs, keys = 1200, 900, 5000
	var file strings.Builder
	file.WriteString(webCompose)
	for i := range dirs {
		fmt.Fprintf(&file, "      - ${DARKPANEL_STACK_DATA}/d%d:/d%d\n", i, i)
	}
	for i := range keys {
		fmt.Fprintf(&file, "    x-%d: 1\n", i)
	}
	for i := range services {
		fmt.Fprintf(&file, "  s%d%s:\n    image: nginx:1\n", i, strings.Repeat("s", 500))
	}
	r.w.commit(c2, map[string]string{"compose.yaml": file.String()})
	pv, err := r.planDeploy("shop", c2)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("and %d more data directories", dirs+1-maxLines), fmt.Sprintf("and %d more lines about services", services+1-maxLines),
		"service s0sss", "s… is added", "are put back",
	} {
		if !says(pv.Diff, want) {
			t.Errorf("the plan of a deploy says no %q", want)
		}
	}
	if n := size(pv.Diff); n > 512<<10 {
		t.Errorf("the plan of a deploy takes %d bytes, want at most 512 KiB", n)
	}
	r.mustDeploy("shop", c2)
	if pv, err = r.planUpdate("shop"); err != nil {
		t.Fatal(err)
	}
	if n := size(pv.Diff); n > 512<<10 || !says(pv.Diff, fmt.Sprintf("and %d more lines about services", services+1-maxLines)) {
		t.Errorf("the plan of an update takes %d bytes, want at most 512 KiB and the rest of the services counted", n)
	}

	changed := map[string]json.RawMessage{}
	for i := range keys {
		changed[fmt.Sprintf("x-%d%s", i, strings.Repeat("x", 500))] = json.RawMessage("1")
	}
	diff := serviceDiff(map[string]map[string]json.RawMessage{"web": {}}, map[string]map[string]json.RawMessage{"web": changed}, nil)
	if n := size(diff); n > 32<<10 || !says(diff, fmt.Sprintf("and %d more)", keys-maxNamed)) {
		t.Errorf("a service with %d new keys takes %d bytes, want at most 32 KiB and the rest counted: %.300v", keys, n, diff)
	}
}

// endsAfter is a context whose time is up once it was looked at left times.
type endsAfter struct {
	context.Context
	left int
}

func (c *endsAfter) Err() error {
	if c.left--; c.left < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// The check can be busy for seconds with each file, and the disk with each that
// is written back. When its time is up it ends with the file at hand, and what it
// passed until then counts for nothing.
func TestCheckEndsWithItsContext(t *testing.T) {
	const files = 10
	r, _ := deployed(t)
	tree := map[string]string{"compose.yaml": webCompose + "include:\n"}
	for i := range files - 1 {
		tree[fmt.Sprintf("f%d.yaml", i)] = "services: {}\n"
		tree["compose.yaml"] += fmt.Sprintf("  - f%d.yaml\n", i)
	}
	for name, text := range tree {
		if err := os.WriteFile(filepath.Join(r.repo("shop"), name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st, err := r.m.checkoutCtx(r.env, *r.row("shop"))
	if err != nil {
		t.Fatal(err)
	}
	for _, looks := range []int{0, files - 1} {
		checked, vs, err := CheckRaw(&endsAfter{context.Background(), looks}, st.dir, st.project.Dir, st.files, st.dataDir)
		if !errors.Is(err, context.DeadlineExceeded) || checked != nil || vs != nil {
			t.Errorf("a check of %d files whose time was up after %d passed %d, with violations %v and error %v; want the end of its time alone",
				files, looks, len(checked), vs, err)
		}
	}
	err = writeChecked(&endsAfter{context.Background(), files + 3}, st)
	written := 0
	for name := range tree {
		if strings.HasPrefix(r.repoFile("shop", name), checkedHeader) {
			written++
		}
	}
	if !errors.Is(err, context.DeadlineExceeded) || written > 3 {
		t.Errorf("a check whose time was up after 3 writes wrote %d files back and ended with %v", written, err)
	}
}

// The check of the files is part of what a config may take, and Compose gets the
// time it leaves.
func TestConfigLimitCoversTheCheck(t *testing.T) {
	r, first := deployed(t)
	r.w.commit(c2, map[string]string{"compose.yaml": webCompose + "    restart: always\n"})
	r.m.d.config = time.Nanosecond
	for name, run := range map[string]func() error{
		"the plan of a deploy":  func() error { _, err := r.planDeploy("shop", c2); return err },
		"a deploy":              func() error { _, _, err := r.deploy("shop", c2); return err },
		"the plan of an update": func() error { _, err := r.planUpdate("shop"); return err },
		"an update":             func() error { _, _, err := r.update("shop"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			var written []string
			files := r.env.Files
			defer func() { r.env.Files = files }()
			r.env.Files = countedFiles{FileWriter: files, written: &written}
			at := r.w.mark()
			err := run()
			wantCode(t, err, errcode.DockerComposeUnavailable)
			if !strings.Contains(err.Error(), "the check of the Compose files of stack shop did not end within 1ns") {
				t.Errorf("error %q does not say that the check ran out of time", err)
			}
			if got := r.w.since(at); hasEvent(got, "config ") || hasEvent(got, "pull") || hasEvent(got, "up ") || r.w.running("shop")["web"] != first {
				t.Errorf("events = %q, want Compose not to run", got)
			}
			if i := slices.IndexFunc(written, func(p string) bool { return strings.HasSuffix(p, ".yaml") }); i >= 0 {
				t.Errorf("%s was written back", written[i])
			}
		})
	}
}

// machineCompose runs the machine's Compose as the agent does, without a
// daemon and with a configuration of its own.
func machineCompose(t *testing.T) core.Runner {
	t.Helper()
	if err := exec.Command(update.DockerPath, "compose", "version").Run(); err != nil { //nolint:gosec // G204: a constant path
		t.Skip("this machine has no Docker Compose")
	}
	config := t.TempDir()
	return platform.NewRunner([]platform.ExecRule{{Path: update.DockerPath, Match: func([]string) error { return nil },
		FixedEnv: []string{"DOCKER_CONFIG=" + config, "DOCKER_HOST=unix://" + config + "/none.sock"}}})
}

// killCompose kills the Compose that works in dir, as the kernel does on a host
// without memory, once there is one.
func killCompose(ctx context.Context, dir string) error {
	for ; ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
		procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		for _, p := range procs {
			line, _ := os.ReadFile(p) //nolint:gosec // G304: a process of this machine
			if program, args, _ := strings.Cut(string(line), "\x00"); filepath.Base(program) != "docker-compose" || !strings.Contains(args, dir) {
				continue
			}
			pid, err := strconv.Atoi(filepath.Base(filepath.Dir(p)))
			if err != nil {
				return err
			}
			return syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	return ctx.Err()
}

// The limits, tried with the machine's Compose on files that Compose 5.1.4
// does not get done with.
func TestLimitsEndComposeItself(t *testing.T) {
	run := machineCompose(t)
	var graph, env strings.Builder
	graph.WriteString("services:\n")
	for i := range 60 {
		fmt.Fprintf(&graph, "  s%d:\n    image: nginx:1\n    depends_on: [", i)
		for j := range i {
			fmt.Fprintf(&graph, "s%d, ", j)
		}
		graph.WriteString("]\n")
	}
	env.WriteString("A0=aaaaaaaaaa\n")
	for i := range 12 {
		fmt.Fprintf(&env, "A%d=%s\n", i+1, strings.Repeat(fmt.Sprintf("${A%d}", i), 10))
	}
	for name, c := range map[string]struct {
		files  map[string]string
		limit  time.Duration
		killed bool
		says   string
	}{
		"services that depend on all before": {map[string]string{"compose.yaml": graph.String()}, 2 * time.Second, false, "was stopped after 2s"},
		"the same, killed by the system":     {map[string]string{"compose.yaml": graph.String()}, 30 * time.Second, true, "was killed"},
		"env values that grow tenfold a line": {map[string]string{"compose.yaml": "services:\n  web:\n    image: nginx:1\n    env_file: app.env\n", "app.env": env.String()},
			30 * time.Second, false, "crashed, as it does at its limit of 512 MiB of memory"},
	} {
		t.Run(name, func(t *testing.T) {
			repo, data := policyRepo(t, "accept")
			for rel, text := range c.files {
				if err := os.WriteFile(filepath.Join(repo, rel), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, vs := checkRaw(t, repo, repo, []string{"compose.yaml"}, data); len(vs) > 0 {
				t.Fatalf("violations %v; want none, or this test shows nothing", vs)
			}
			st := stackCtx{exec: run, name: "shop", dir: repo, trusted: true, configTimeout: c.limit, lstat: enginetest.Lstat, readFile: enginetest.ReadFile,
				project: update.Project{Name: "shop", Dir: repo, Files: []string{filepath.Join(repo, "compose.yaml")}}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.killed {
				go func() { _ = killCompose(ctx, repo) }()
			}
			at := time.Now()
			_, err := composeConfig(ctx, st)
			if err == nil || strings.Contains(err.Error(), "failed with exit status 1;") {
				t.Skipf("this machine's Compose gets done with the file in %s: %v", time.Since(at), err)
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("config ended with %v after %s, want it to say %q", err, time.Since(at), c.says)
			}
			var coded *errcode.Error
			if !errors.As(err, &coded) || coded.Code != errcode.DockerComposeUnavailable {
				t.Errorf("error %v, want %s", err, errcode.DockerComposeUnavailable)
			}
		})
	}
}
