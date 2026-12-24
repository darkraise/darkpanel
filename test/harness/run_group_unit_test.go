//go:build harness

package harness

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

const (
	groupScript   = "run-group.sh"
	groupWorkflow = "../../.github/workflows/harness.yml" //nolint:gosec // G101: a path, not a credential
	// groupSkip ends the message with which a test that boots VMs skips itself; the flags it needs come before.
	groupSkip = " given: the VM tests run in .github/workflows/harness.yml"
	// groupXfs is the group with a job of its own, on one system.
	groupXfs = "xfs"

	// groupTestRest is what a -timeout leaves after a test's deadline for the cleanups that stop its VMs, and
	// groupCommandRest what it leaves after the deadlines of all tests of the command.
	groupTestRest    = 10 * time.Minute
	groupCommandRest = 2 * time.Minute
	// groupSetup is what a job's limit leaves beside its longer lane, and groupJobMax the longest GitHub runs a job.
	groupSetup  = 30 * time.Minute
	groupJobMax = 6 * time.Hour
)

var (
	groupSystems = []string{"ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04", "debian-12", "debian-13"}

	// groupByHand are the VM tests that no command runs.
	groupByHand = map[string]string{
		"TestM11F2BProbe": "it makes test data and holds nothing against it, so it runs when the data is made anew",
	}

	// groupValues are the values the flags have in every command that passes them.
	groupValues = map[string]string{
		"os":             "$OS",
		"bin":            "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64",
		"m2":             "$GITHUB_WORKSPACE/bin/harness",
		"commit":         "$GITHUB_SHA",
		"cache":          "$HOME/.cache/darkpanel-harness",
		"dockerapi-test": "$GITHUB_WORKSPACE/bin/harness/dockerapi.test",
		"databases-test": "$GITHUB_WORKSPACE/bin/harness/databases.test",
		"tslocal-test":   "$GITHUB_WORKSPACE/bin/harness/tslocal.test",
		"m12-record":     "$RUNNER_TEMP/m12-recordings",
		"m13-record":     "$RUNNER_TEMP/m13-recordings",
	}
	// groupCommon are the flags of every command, and groupRead those that a test has to be given when it reads them.
	groupCommon = []string{"os", "bin", "m2", "commit", "workdir", "cache"}
	groupRead   = []string{"derper", "databases-test", "tslocal-test", "dockerapi-test", "m12-record", "m13-record"}

	groupFlagRE = regexp.MustCompile(`-([a-z0-9-]+)`)
)

// groupCommand is a line of run-group.sh --list.
type groupCommand struct {
	group, lane, run string
	timeout          time.Duration
	flags            map[string]string
}

func (c groupCommand) String() string {
	return fmt.Sprintf("the command %s of group %s, lane %s", c.run, c.group, c.lane)
}

func groupCommands(list string) ([]groupCommand, error) {
	var out []groupCommand
	for line := range strings.Lines(list) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("the line %q has %d fields, want 5", line, len(f))
		}
		c := groupCommand{group: f[0], lane: f[1], run: f[2], flags: map[string]string{}}
		var err error
		if c.timeout, err = time.ParseDuration(f[3]); err != nil {
			return nil, fmt.Errorf("%s: %w", c, err)
		}
		name := ""
		for _, w := range strings.Fields(f[4]) {
			if flag, ok := strings.CutPrefix(w, "-"); ok {
				name = flag
				c.flags[name] = ""
			} else {
				c.flags[name] = w
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// groupTest is a test that boots VMs, as the sources of the package have it.
type groupTest struct {
	name     string
	asks     []string // the flags without which it skips itself
	reads    []string // the flags of groupRead that it or what it calls reads
	deadline string   // the text of its deadline, a constant
	limit    time.Duration
}

// groupSources are the parsed files of the package.
type groupSources struct {
	uses   map[*ast.Ident]types.Object
	funcs  map[types.Object]*ast.FuncDecl
	flags  map[string]string // the flag of a variable
	consts map[string]ast.Expr
}

// noImports has no package. The type checker goes on without them and still tells which function, method or variable
// of this package a name is.
type noImports struct{}

func (noImports) Import(path string) (*types.Package, error) { return nil, errors.New(path) }

func groupParse(texts map[string]string) (*groupSources, error) {
	s := &groupSources{uses: map[*ast.Ident]types.Object{}, funcs: map[types.Object]*ast.FuncDecl{}, flags: map[string]string{}, consts: map[string]ast.Expr{}}
	fset := token.NewFileSet()
	var files []*ast.File
	for name, text := range texts {
		f, err := parser.ParseFile(fset, name, text, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	defs := map[*ast.Ident]types.Object{}
	conf := types.Config{Importer: noImports{}, Error: func(error) {}}
	_, _ = conf.Check("harness", fset, files, &types.Info{Defs: defs, Uses: s.uses})
	for _, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				s.funcs[defs[d.Name]] = d
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if v, ok := spec.(*ast.ValueSpec); ok {
						s.values(d.Tok, v)
					}
				}
			}
		}
	}
	return s, nil
}

func (s *groupSources) values(tok token.Token, v *ast.ValueSpec) {
	for i, value := range v.Values {
		name := v.Names[i].Name
		if tok == token.CONST {
			s.consts[name] = value
			continue
		}
		if call, ok := value.(*ast.CallExpr); ok && groupIsCall(call, "flag") {
			if lit, ok := call.Args[0].(*ast.BasicLit); ok {
				s.flags[name], _ = strconv.Unquote(lit.Value)
			}
		}
	}
}

// groupIsCall reports whether call is of a function of the package pkg, one of names when there are any.
func groupIsCall(call *ast.CallExpr, pkg string, names ...string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg && len(call.Args) > 0 && (len(names) == 0 || slices.Contains(names, sel.Sel.Name))
}

// named returns the functions of the package that the body of fn names, and the flags it reads.
func (s *groupSources) named(fn *ast.FuncDecl) (funcs []*ast.FuncDecl, flags []string) {
	ast.Inspect(fn, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && s.uses[id] != nil {
			if f, ok := s.funcs[s.uses[id]]; ok {
				funcs = append(funcs, f)
			}
			if f, ok := s.flags[id.Name]; ok {
				flags = append(flags, f)
			}
		}
		return true
	})
	return funcs, flags
}

// groupTests returns the tests of the sources that boot VMs: those that skip themselves with groupSkip, or whose lab
// does.
func groupTests(texts map[string]string) ([]groupTest, error) {
	s, err := groupParse(texts)
	if err != nil {
		return nil, err
	}
	var out []groupTest
	for _, fn := range s.funcs {
		name := fn.Name.Name
		if !strings.HasPrefix(name, "Test") || fn.Recv != nil {
			continue
		}
		for _, f := range s.within(fn, 2) {
			asks, deadline := s.gate(f)
			if asks == nil {
				continue
			}
			t := groupTest{name: name, asks: asks, reads: s.reads(fn)}
			if deadline == nil {
				return nil, fmt.Errorf("%s has no context.WithTimeout(context.Background(), <its deadline>) behind its skip", name)
			}
			deadline = s.passed(fn, f, deadline)
			if t.limit, err = s.duration(deadline); err != nil {
				return nil, fmt.Errorf("the deadline of %s: %w", name, err)
			}
			if id, ok := deadline.(*ast.Ident); ok {
				t.deadline = id.Name
			}
			out = append(out, t)
			break
		}
	}
	slices.SortFunc(out, func(a, b groupTest) int { return strings.Compare(a.name, b.name) })
	return out, nil
}

// within returns fn and the functions it names, up to depth calls away.
func (s *groupSources) within(fn *ast.FuncDecl, depth int) []*ast.FuncDecl {
	out := []*ast.FuncDecl{fn}
	for level := out; depth > 0; depth-- {
		var next []*ast.FuncDecl
		for _, f := range level {
			direct, _ := s.named(f)
			for _, d := range direct {
				if !slices.Contains(out, d) {
					out, next = append(out, d), append(next, d)
				}
			}
		}
		level = next
	}
	return out
}

// passed follows a deadline that is a parameter of f up the calls from test.
func (s *groupSources) passed(test, f *ast.FuncDecl, deadline ast.Expr) ast.Expr {
	for range 4 {
		id, ok := deadline.(*ast.Ident)
		if !ok || s.consts[id.Name] != nil || f == test {
			return deadline
		}
		at, n := -1, 0
		for _, field := range f.Type.Params.List {
			for _, name := range field.Names {
				if name.Name == id.Name {
					at = n
				}
				n++
			}
		}
		if at < 0 {
			return deadline
		}
		found := false
		for _, caller := range s.within(test, 1) {
			ast.Inspect(caller, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && !found {
					if id, ok := call.Fun.(*ast.Ident); ok && s.funcs[s.uses[id]] == f && at < len(call.Args) {
						deadline, f, found = call.Args[at], caller, true
					}
				}
				return !found
			})
			if found {
				break
			}
		}
		if !found {
			return deadline
		}
	}
	return deadline
}

// gate returns the flags that fn asks for when it skips with groupSkip, and the deadline it sets after that.
func (s *groupSources) gate(fn *ast.FuncDecl) (asks []string, deadline ast.Expr) {
	ast.Inspect(fn, func(n ast.Node) bool {
		if branch, ok := n.(*ast.IfStmt); ok && asks == nil {
			flags := groupSkipFlags(branch.Body)
			if flags == nil {
				return true
			}
			ast.Inspect(branch.Cond, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && s.flags[id.Name] != "" {
					flags = append(flags, s.flags[id.Name])
				}
				return true
			})
			slices.Sort(flags)
			asks = slices.Compact(flags)
		}
		if call, ok := n.(*ast.CallExpr); ok && asks != nil && deadline == nil && groupIsCall(call, "context", "WithTimeout") {
			if parent, ok := call.Args[0].(*ast.CallExpr); ok {
				if sel, ok := parent.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Background" {
					deadline = call.Args[1]
				}
			}
		}
		return true
	})
	return asks, deadline
}

// groupSkipFlags returns the flags that the skip message of body names, or nil when body skips with no such message.
func groupSkipFlags(body *ast.BlockStmt) []string {
	for _, stmt := range body.List {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok || !groupIsCall(call, "t", "Skip") {
			continue
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok {
			continue
		}
		text, _ := strconv.Unquote(lit.Value)
		before, ok := strings.CutSuffix(text, groupSkip)
		if !ok {
			continue
		}
		var flags []string
		for _, m := range groupFlagRE.FindAllStringSubmatch(before, -1) {
			flags = append(flags, m[1])
		}
		return flags
	}
	return nil
}

// reads returns the flags of groupRead that fn or anything it names, however far down, reads.
func (s *groupSources) reads(fn *ast.FuncDecl) []string {
	found, seen := map[string]bool{}, map[*ast.FuncDecl]bool{fn: true}
	for queue := []*ast.FuncDecl{fn}; len(queue) > 0; queue = queue[1:] {
		funcs, flags := s.named(queue[0])
		for _, f := range flags {
			if slices.Contains(groupRead, f) {
				found[f] = true
			}
		}
		for _, f := range funcs {
			if !seen[f] {
				seen[f] = true
				queue = append(queue, f)
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// duration computes an expression of constants, such as 40 * time.Minute.
func (s *groupSources) duration(e ast.Expr) (time.Duration, error) {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return s.duration(e.X)
	case *ast.BasicLit:
		n, err := strconv.Atoi(e.Value)
		return time.Duration(n), err
	case *ast.Ident:
		if c, ok := s.consts[e.Name]; ok {
			return s.duration(c)
		}
	case *ast.SelectorExpr:
		if d, ok := map[string]time.Duration{"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour}[e.Sel.Name]; ok {
			return d, nil
		}
	case *ast.BinaryExpr:
		x, err := s.duration(e.X)
		if err != nil {
			return 0, err
		}
		y, err := s.duration(e.Y)
		if err != nil {
			return 0, err
		}
		switch e.Op {
		case token.MUL:
			return x * y, nil
		case token.ADD:
			return x + y, nil
		case token.SUB:
			return x - y, nil
		}
	}
	return 0, fmt.Errorf("%T is no constant this test can compute", e)
}

// groupStep and groupJob are what the checks read of the workflow.
type groupStep struct {
	Name string            `yaml:"name"`
	ID   string            `yaml:"id"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
}

func (s groupStep) text() string {
	parts := []string{"name: " + s.Name, "id: " + s.ID, "if: " + s.If, "uses: " + s.Uses, s.Run}
	for _, k := range slices.Sorted(maps.Keys(s.With)) {
		parts = append(parts, k+": "+s.With[k])
	}
	return strings.Join(parts, "\n") + "\n"
}

type groupJob struct {
	Needs    string `yaml:"needs"`
	RunsOn   string `yaml:"runs-on"`
	Limit    string `yaml:"timeout-minutes"`
	Strategy struct {
		FailFast string `yaml:"fail-fast"`
		Matrix   struct {
			Group   []string `yaml:"group"`
			OS      []string `yaml:"os"`
			Include []struct {
				Group string `yaml:"group"`
				Limit int    `yaml:"limit"`
			} `yaml:"include"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []groupStep `yaml:"steps"`
}

// index returns the place of the first step that ok accepts, or -1.
func (j groupJob) index(ok func(groupStep) bool) int { return slices.IndexFunc(j.Steps, ok) }

func groupJobs(yml string) (map[string]groupJob, error) {
	var wf struct {
		Jobs map[string]groupJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(yml), &wf); err != nil {
		return nil, err
	}
	return wf.Jobs, nil
}

// groupCheck returns everything that is wrong between the table of run-group.sh, the workflow and the tests: a test
// that boots VMs runs in exactly one command, with its flags and within its -timeout, and the workflow runs every
// group on the five systems, within its limit, with its setup and its uploads.
func groupCheck(list, yml string, tests []groupTest) error {
	commands, err := groupCommands(list)
	if err != nil {
		return err
	}
	jobs, err := groupJobs(yml)
	if err != nil {
		return err
	}
	return errors.Join(slices.Concat(groupCheckTests(commands, tests), groupCheckCommands(commands), groupCheckJobs(commands, jobs))...)
}

func groupCheckTests(commands []groupCommand, tests []groupTest) (errs []error) {
	runs := map[string]int{}
	for _, c := range commands {
		re, err := regexp.Compile(c.run)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c, err))
			continue
		}
		deadlines := map[string]time.Duration{}
		for _, t := range tests {
			lacks := slices.DeleteFunc(slices.Clone(t.asks), func(f string) bool { _, ok := c.flags[f]; return ok })
			if c.run == "-" && len(lacks) > 0 || c.run != "-" && !re.MatchString(t.name) {
				continue
			}
			runs[t.name]++
			deadlines[t.deadline] = t.limit
			for _, f := range slices.Concat(lacks, t.reads) {
				if _, ok := c.flags[f]; !ok {
					errs = append(errs, fmt.Errorf("%s lacks -%s, which %s needs", c, f, t.name))
				}
			}
			if t.limit+groupTestRest > c.timeout {
				errs = append(errs, fmt.Errorf("%s has -timeout %s, under the deadline %s of %s and %s for its cleanups", c, c.timeout, t.limit, t.name, groupTestRest))
			}
		}
		if len(deadlines) == 0 {
			errs = append(errs, fmt.Errorf("%s selects no test that boots VMs", c))
		}
		// The tests of a command that share a deadline count once: they are scenarios of one test.
		if sum := groupSum(maps.Values(deadlines)) + groupCommandRest; sum > c.timeout {
			errs = append(errs, fmt.Errorf("%s has -timeout %s, under the %s that its tests may take one after the other", c, c.timeout, sum))
		}
	}
	for _, t := range tests {
		switch n, hand := runs[t.name], groupByHand[t.name]; {
		case hand != "" && n > 0:
			errs = append(errs, fmt.Errorf("a command runs %s, which is one to run by hand: %s", t.name, hand))
		case hand == "" && n == 0:
			errs = append(errs, fmt.Errorf("no command of %s runs %s", groupScript, t.name))
		case n > 1:
			errs = append(errs, fmt.Errorf("%d commands run %s", n, t.name))
		}
	}
	return errs
}

func groupSum(ds func(func(time.Duration) bool)) (sum time.Duration) {
	for d := range ds {
		sum += d
	}
	return sum
}

func groupCheckCommands(commands []groupCommand) (errs []error) {
	workdirs := map[string]bool{}
	for _, c := range commands {
		for _, f := range groupCommon {
			if c.flags[f] == "" {
				errs = append(errs, fmt.Errorf("%s lacks -%s", c, f))
			}
		}
		for f, value := range c.flags {
			if want, ok := groupValues[f]; ok && value != want {
				errs = append(errs, fmt.Errorf("%s has -%s %s, want %s", c, f, value, want))
			}
		}
		if d, ok := c.flags["derper"]; ok && !regexp.MustCompile(`^\$GITHUB_WORKSPACE/bin/harness/derper-v[0-9.]+-linux-amd64$`).MatchString(d) {
			errs = append(errs, fmt.Errorf("%s has -derper %s, want the pinned derper of the build job", c, d))
		}
		dir := c.flags["workdir"]
		if !strings.HasPrefix(dir, "$RUNNER_TEMP/harness/") {
			errs = append(errs, fmt.Errorf("%s has -workdir %s, outside the directory whose logs the job uploads", c, dir))
		}
		if key := c.group + " " + dir; workdirs[key] {
			errs = append(errs, fmt.Errorf("two commands of group %s share the work directory %s", c.group, dir))
		} else {
			workdirs[key] = true
		}
		if c.lane != "a" && c.lane != "b" {
			errs = append(errs, fmt.Errorf("%s: a runner has the memory for the labs of two lanes, a and b", c))
		}
	}
	return errs
}

// groupLane returns the -timeouts of the longer lane of group.
func groupLane(commands []groupCommand, group string) time.Duration {
	lanes := map[string]time.Duration{}
	for _, c := range commands {
		if c.group == group {
			lanes[c.lane] += c.timeout
		}
	}
	return slices.Max(append(slices.Collect(maps.Values(lanes)), 0))
}

func groupCheckJobs(commands []groupCommand, jobs map[string]groupJob) (errs []error) {
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	limit := func(group string, minutes int) {
		if lane, have := groupLane(commands, group), time.Duration(minutes)*time.Minute; have < lane+groupSetup || have > groupJobMax {
			fail("the limit of group %s is %s, want at least its longer lane's %s and %s of setup, and at most %s", group, have, lane, groupSetup, groupJobMax)
		}
	}
	names := slices.Sorted(maps.Keys(jobs))
	if want := []string{"build", "vm", "vm-xfs"}; !slices.Equal(names, want) {
		fail("the workflow has the jobs %v, want %v", names, want)
		return errs
	}
	var groups []string
	for _, c := range commands {
		if c.group != groupXfs && !slices.Contains(groups, c.group) {
			groups = append(groups, c.group)
		}
	}

	vm, matrix := jobs["vm"], jobs["vm"].Strategy.Matrix
	for _, c := range []struct {
		what       string
		have, want []string
	}{{"groups", matrix.Group, groups}, {"systems", matrix.OS, groupSystems}} {
		have, want := slices.Sorted(slices.Values(c.have)), slices.Sorted(slices.Values(c.want))
		if !slices.Equal(have, want) {
			fail("the matrix has the %s %v, want %v", c.what, have, want)
		}
	}
	if vm.Strategy.FailFast != "false" {
		fail("the vm job lacks fail-fast: false, so one failure ends the other jobs")
	}
	if vm.Limit != "${{ matrix.limit }}" {
		fail("the vm job has timeout-minutes %s, want the limit of its group", vm.Limit)
	}
	limits := map[string]int{}
	for _, i := range matrix.Include {
		limits[i.Group] = i.Limit
	}
	for _, g := range groups {
		limit(g, limits[g])
	}
	xfs, _ := strconv.Atoi(jobs["vm-xfs"].Limit)
	limit(groupXfs, xfs)

	errs = append(errs, groupCheckJob("vm", vm, "${{ matrix.group }} ${{ matrix.os }}", "${{ matrix.os }}", "logs-${{ matrix.group }}-${{ matrix.os }}")...)
	if vet := vm.index(func(s groupStep) bool { return s.Run == "go vet -tags harness ./test/..." }); vet < 0 {
		fail("the vm job has no step before its group that compiles the tests once for both lanes: go vet")
	}
	errs = append(errs, groupCheckJob("vm-xfs", jobs["vm-xfs"], groupXfs+" ubuntu-24.04", "ubuntu-24.04-xfs", "logs-xfs")...)
	for _, c := range commands {
		for _, m := range []string{"m12", "m13"} {
			if _, ok := c.flags[m+"-record"]; !ok {
				continue
			}
			up := groupStep{If: "${{ always() && matrix.group == '" + c.group + "' }}", With: map[string]string{
				"name": m + "-recordings-${{ matrix.os }}", "path": "${{ runner.temp }}/" + m + "-recordings"}}
			if vm.index(up.uploads) < 0 {
				fail("the vm job does not upload the %s recordings of group %s, also after a failure", m, c.group)
			}
		}
	}
	return errs
}

// uploads reports whether have uploads the name and path of want under its condition.
func (s groupStep) uploads(have groupStep) bool {
	return strings.HasPrefix(have.Uses, "actions/upload-artifact@") && have.If == s.If &&
		have.With["name"] == s.With["name"] && have.With["path"] == s.With["path"]
}

// groupCheckJob checks the steps of a job that runs a group: the machine's setup, the builds and the images, then the
// script, then the logs of a failure.
func groupCheckJob(name string, job groupJob, args, cache, logs string) (errs []error) {
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf("the "+name+" job "+format, a...)) }
	if job.Needs != "build" || job.RunsOn != "ubuntu-24.04" {
		fail("needs %q and runs on %q, want build and ubuntu-24.04", job.Needs, job.RunsOn)
	}
	// exec, or a cancelled run would leave the script without its signal.
	want := "exec bash test/harness/" + groupScript + " " + args
	run := job.index(func(s groupStep) bool { return s.Run == want && s.If == "" })
	if run < 0 {
		fail("has no step that runs %q", want)
	}
	for i, s := range job.Steps {
		if strings.Contains(s.Run, "go test") || i != run && strings.Contains(s.Run, groupScript) {
			fail("runs tests beside its group: %s", s.Run)
		}
	}
	for _, setup := range [][]string{
		{"if [ ! -e /dev/kvm ]; then", "exit 1"},
		{"qemu-system-x86 qemu-utils cloud-image-utils"},
		{"actions/checkout@"},
		{"actions/setup-go@"},
		{"actions/download-artifact@", "name: darkpanel-linux-amd64\n", "path: bin\n"},
		{"actions/download-artifact@", "name: darkpanel-harness\n", "path: bin/harness\n"},
		{"actions/cache@", "path: ~/.cache/darkpanel-harness\n", "key: harness-images-" + cache + "-${{ hashFiles('test/harness/images.json') }}\n"},
	} {
		if at := job.index(func(s groupStep) bool { return s.holds(setup) == "" }); at < 0 || at > run {
			fail("has no step before its group with %q", setup)
		}
	}
	up := groupStep{If: "failure()", With: map[string]string{"name": logs, "path": "${{ runner.temp }}/harness/**/*.log"}}
	if job.index(up.uploads) < 0 {
		fail("does not upload the logs of a failure as %s", logs)
	}
	return errs
}

// holds returns the first of wants that the step lacks, or "".
func (s groupStep) holds(wants []string) string {
	text := s.text()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			return w
		}
	}
	return ""
}

// groupCommitted reads the committed table, workflow and sources.
func groupCommitted(t *testing.T) (list, yml string, files map[string]string) {
	t.Helper()
	table, err := exec.Command("bash", groupScript, "--list").Output()
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := os.ReadFile(groupWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	files = map[string]string{}
	for _, name := range names {
		b, err := os.ReadFile(name) //nolint:gosec // G304: a source file of this package
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(b)
	}
	return string(table), string(workflow), files
}

// TestRunGroupTable checks that the workflow, which is the only place the VM tests run, runs each of them once and as
// it asks to be run.
func TestRunGroupTable(t *testing.T) {
	list, yml, files := groupCommitted(t)
	tests, err := groupTests(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := groupCheck(list, yml, tests); err != nil {
		t.Error(err)
	}
}

func TestRunGroupTableRefuses(t *testing.T) {
	const (
		list = "the list"
		yml  = "the workflow"
	)
	texts := map[string]string{}
	var files map[string]string
	texts[list], texts[yml], files = groupCommitted(t)
	tests, err := groupTests(files)
	if err != nil {
		t.Fatal(err)
	}
	before := fmt.Sprint(groupCheck(texts[list], texts[yml], tests))
	for _, c := range []struct{ name, in, from, to, want string }{
		{"a test without a command", list, "^TestM10$", "^TestM5DERP$", "no command of run-group.sh runs TestM10"},
		{"a flag that lets another test run", list, "core\ta\t-\t100m\t-os $OS ", "core\ta\t-\t100m\t-os $OS -fp ", "2 commands run TestFootprint"},
		{"a test in two commands", list, "^TestM5Node$", "^TestM5(Node|Pin)$", "2 commands run TestM5Pin"},
		{"a new test", "m10_test.go", "func TestM10(", "func TestM10b(", "no command of run-group.sh runs TestM10b"},
		{"a new scenario of M9", "m9_system_test.go", "func TestM9SystemReboot(", "func TestM9SystemAgain(", "no command of run-group.sh runs TestM9SystemAgain"},
		{"a probe for the hand", list, "^TestM11CredsProbe$", "^TestM11(Creds|F2B)Probe$", "one to run by hand"},
		{"no test", list, "^TestM6Panel$", "^TestM6Other$", "^TestM6Other$ of group modules, lane b selects no test"},
		{"no test's flag", list, " -m14 -m14d", " -m14", "lacks -m14d, which TestM14DNS needs"},
		{"a message that names fewer flags than the condition", "m10_test.go", "no -os, -m2 or -m10 given", "no -os given", ""},
		{"a flag that a test starts to ask for", "m10_test.go", "no -os, -m2 or -m10 given", "no -os, -m2, -m10 or -m11 given", "lacks -m11, which TestM10 needs"},
		{"no -m2 for TestM2", list, " -m2 $GITHUB_WORKSPACE/bin/harness -commit $GITHUB_SHA -workdir $RUNNER_TEMP/harness/m1 ", " -commit $GITHUB_SHA -workdir $RUNNER_TEMP/harness/m1 ", "no command of run-group.sh runs TestM2"},
		{"no derper", list, " -m14h -derper ", " -m14h -unknown ", "lacks -derper, which TestM14Headscale needs"},
		{"no derper for the relay", list, " -m5d -derper ", " -m5d -unknown ", "lacks -derper, which TestM5DERP needs"},
		{"a derper that is not the pin", list, " -m5d -derper $GITHUB_WORKSPACE/bin/harness/derper-v", " -m5d -derper $GITHUB_WORKSPACE/bin/derper-v", "want the pinned derper"},
		{"no tslocal test", list, " -tslocal-test ", " -unknown ", "lacks -tslocal-test, which TestM5Pin needs"},
		{"no dockerapi test", list, " -m4 -dockerapi-test ", " -m4 -unknown ", "lacks -dockerapi-test, which TestM4 needs"},
		{"no dockerapi test for the probe", list, " -m12 -dockerapi-test ", " -m12 -unknown ", "lacks -dockerapi-test, which TestM12DigestProbe needs"},
		{"another databases test", list, "harness/databases.test", "harness/other.test", "want $GITHUB_WORKSPACE/bin/harness/databases.test"},
		{"no M12 recording", list, " -m12-record ", " -unknown ", "lacks -m12-record, which TestM12DigestProbe needs"},
		{"no M13 recording", list, " -m13-record ", " -unknown ", "lacks -m13-record, which TestM13BaselineProbe needs"},
		{"no build under test", list, "-m10 -bin $GITHUB_WORKSPACE/bin/darkpanel-linux-amd64", "-m10", "^TestM10$ of group modules, lane b lacks -bin"},
		{"no commit", list, "-commit $GITHUB_SHA -workdir $RUNNER_TEMP/harness/m1 ", "-workdir $RUNNER_TEMP/harness/m1 ", "lane a lacks -commit"},
		{"no image cache", list, "harness/m10 -cache $HOME/.cache/darkpanel-harness", "harness/m10", "lacks -cache"},
		{"a longer deadline", "m13_test.go", "m13Deadline = 60 * time.Minute", "m13Deadline = 66 * time.Minute", "under the deadline 1h6m0s of TestM13"},
		{"a shorter -timeout", list, "^TestM6Cloudflare$\t40m", "^TestM6Cloudflare$\t34m", "under the deadline 30m0s of TestM6Cloudflare"},
		{"a lab's longer deadline", "m9_system_helpers_test.go", "m9Deadline = 40 * time.Minute", "m9Deadline = 1 * time.Hour + 26 * time.Minute", "under the deadline 1h26m0s of TestM9SystemReboot"},
		{"no time for the second test", list, "^TestM14(WireGuard|DNS)$\t50m", "^TestM14(WireGuard|DNS)$\t48m", "under the 50m0s that its tests may take"},
		{"no deadline", "m10_test.go", "context.WithTimeout(context.Background(), m10Deadline)", "context.WithCancel(context.Background())", "TestM10 has no context.WithTimeout"},
		{"one work directory for two", list, "harness/m7r ", "harness/m6p ", "two commands of group modules share"},
		{"a work directory elsewhere", list, "$RUNNER_TEMP/harness/m7r ", "$RUNNER_TEMP/m7r ", "outside the directory whose logs"},
		{"a third lane", list, "modules\tb\t^TestM10$", "modules\tc\t^TestM10$", "the labs of two lanes"},
		{"a group that is not in the matrix", yml, "group: [monitors, ", "group: [", "the matrix has the groups"},
		{"a group too many", yml, "group: [monitors, ", "group: [monitors, xfs, ", "the matrix has the groups"},
		{"a system that is not in the matrix", yml, ", debian-13]", "]", "the matrix has the systems"},
		{"a limit under the lane", yml, "group: modules, limit: 320", "group: modules, limit: 280", "the limit of group modules is 4h40m0s"},
		{"a lane over the limit", list, "^TestM13$\t70m", "^TestM13$\t80m", "the limit of group monitors is 2h25m0s"},
		{"no limit", yml, "          - { group: core, limit: 200 }\n", "", "the limit of group core is 0s"},
		{"a limit past GitHub's", yml, "group: modules, limit: 320", "group: modules, limit: 400", "at most 6h0m0s"},
		{"one limit for all", yml, "timeout-minutes: ${{ matrix.limit }}", "timeout-minutes: 60", "want the limit of its group"},
		{"the limit of xfs", yml, "timeout-minutes: 70", "timeout-minutes: 45", "the limit of group xfs is 45m0s"},
		{"fail-fast", yml, "fail-fast: false", "fail-fast: true", "fail-fast: false"},
		{"a job of its own", yml, "\n  vm-xfs:\n", "\n  vm-m4:\n    runs-on: ubuntu-24.04\n  vm-xfs:\n", "the workflow has the jobs"},
		{"no script", yml, "run: exec bash test/harness/run-group.sh ${{", "run: bash test/harness/run-group.sh ${{", "the vm job has no step that runs"},
		{"no vet", yml, "      - run: go vet -tags harness ./test/...\n", "", "the vm job has no step before its group that compiles"},
		{"another system for xfs", yml, "run-group.sh xfs ubuntu-24.04", "run-group.sh xfs debian-13", "the vm-xfs job has no step that runs"},
		{"a test beside the group", yml, "      - if: ${{ always() && matrix.group == 'footprint' }}\n", "      - run: go test -tags harness -run '^TestM10$' ./test/harness/\n      - if: ${{ always() && matrix.group == 'footprint' }}\n", "runs tests beside its group"},
		{"recordings of another group", yml, "matrix.group == 'footprint'", "matrix.group == 'core'", "the m12 recordings of group footprint"},
		{"recordings of a pass alone", yml, "${{ always() && matrix.group == 'networks' }}", "${{ matrix.group == 'networks' }}", "the m13 recordings of group networks"},
		{"recordings from elsewhere", yml, "path: ${{ runner.temp }}/m13-recordings", "path: ${{ runner.temp }}/recordings", "the m13 recordings of group networks"},
		{"one name for the logs of all groups", yml, "name: logs-${{ matrix.group }}-${{ matrix.os }}", "name: logs-${{ matrix.os }}", "the vm job does not upload the logs"},
		{"no logs of xfs", yml, "name: logs-xfs", "name: logs", "the vm-xfs job does not upload the logs"},
	} {
		from := texts
		if _, ok := files[c.in]; ok {
			from = files
		}
		if n := strings.Count(from[c.in], c.from); n != 1 {
			t.Errorf("%s: %s holds %q %d times, want once", c.name, c.in, c.from, n)
			continue
		}
		bad, badTests := maps.Clone(from), tests
		bad[c.in] = strings.Replace(bad[c.in], c.from, c.to, 1)
		var err error
		if _, ok := files[c.in]; ok {
			badTests, err = groupTests(bad)
			bad = texts
		}
		after := fmt.Sprint(groupCheck(bad[list], bad[yml], badTests))
		if err != nil {
			after = err.Error()
		}
		if c.want == "" && after != before {
			t.Errorf("%s: %s, want it accepted", c.name, after)
		}
		if c.want != "" && (!strings.Contains(after, c.want) || strings.Contains(before, c.want)) {
			t.Errorf("%s: %s, want an error naming %q", c.name, after, c.want)
		}
	}

	// The setup is written twice, once for each job.
	for _, c := range []struct{ from, to string }{
		{"needs: build", "needs: other"},
		{"runs-on: ubuntu-24.04", "runs-on: ubuntu-latest"},
		{"[ ! -e /dev/kvm ]", "[ ! -e /dev/null ]"},
		{"qemu-system-x86", "qemu"},
		{"actions/checkout@", "actions/other@"},
		{"actions/setup-go@", "actions/setup-node@"},
		{"name: darkpanel-linux-amd64\n          path: bin\n", "name: darkpanel-linux-amd64\n          path: other\n"},
		{"name: darkpanel-harness\n          path: bin/harness\n", "name: other\n          path: bin/harness\n"},
		{"key: harness-images-", "key: images-"},
		{"if: failure()", "if: cancelled()"},
		{"/harness/**/*.log", "/other/**/*.log"},
	} {
		build, jobs, _ := strings.Cut(texts[yml], "\n  vm:\n")
		vm, xfs, _ := strings.Cut(jobs, "\n  vm-xfs:\n")
		for name, bad := range map[string]string{
			"vm":     build + "\n  vm:\n" + strings.Replace(vm, c.from, c.to, 1) + "\n  vm-xfs:\n" + xfs,
			"vm-xfs": build + "\n  vm:\n" + vm + "\n  vm-xfs:\n" + strings.Replace(xfs, c.from, c.to, 1),
		} {
			if err := groupCheck(texts[list], bad, tests); bad == texts[yml] || !strings.Contains(fmt.Sprint(err), "the "+name+" job ") {
				t.Errorf("a %s job with %q in place of %q passes: %v", name, c.to, c.from, err)
			}
		}
	}
}

// groupBuildSteps are the steps of the build job without which a VM test lacks a program, all before the upload.
var groupBuildSteps = []struct {
	name  string
	wants []string
}{
	{"Build the upgrade sources", []string{
		"test/harness/upgrade_sources.txt", "git worktree add --detach", `make -C "$worktree" harness-builds`,
		`HARNESS_BUILDS="$version:harnesskeys"`, "HARNESS_DIR=", `"bin/harness/darkpanel-$version"`, "git worktree remove",
	}},
	{"Build the upgrade targets", []string{
		fmt.Sprintf(`make harness-builds HARNESS_BUILDS="%s:harnesskeys %s:harnesskeys,harnessbroken"`, upgUnderTest, upgBroken),
	}},
	{"Build the dockerapi live test", []string{"CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o bin/harness/dockerapi.test ./internal/platform/dockerapi\n"}},
	{"Build the databases live test", []string{"CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o bin/harness/databases.test ./internal/modules/databases\n"}},
	{"Build the tslocal live test", []string{"CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o bin/harness/tslocal.test ./internal/platform/tslocal\n"}},
	{"Cache the derper build", []string{
		"id: derper-cache\n", "uses: actions/cache@", "path: bin/harness/derper-*\n",
		"key: harness-derper-${{ hashFiles('release/derper.version', 'release/releasetool/derper.go', 'go.mod') }}\n",
	}},
	{"Build derper", []string{"if: steps.derper-cache.outputs.cache-hit != 'true'\n", "go run ./release/releasetool derper 0.0.0 bin/harness -arch amd64\n"}},
	{"Build the footprint agent", []string{
		"CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build", "-tags harnesskeys,harness ",
		"-X github.com/darkraise/darkpanel/internal/buildinfo.Version=" + versionN + `"`, "-o bin/harness/" + fpBinaryName + " ./cmd/darkpanel\n",
	}},
	{"Harness unit tests", []string{"go test -tags harness ./test/harness/...\n", "go test -tags harness ./cmd/darkpanel/\n"}},
}

// groupCheckBuild checks the build job: it has the commits of the upgrade sources and runs groupBuildSteps before it
// uploads what the VM jobs download.
func groupCheckBuild(yml string) error {
	jobs, err := groupJobs(yml)
	if err != nil {
		return err
	}
	build, ok := jobs["build"]
	if !ok {
		return errors.New("the workflow has no build job")
	}
	if build.index(func(s groupStep) bool {
		return strings.HasPrefix(s.Uses, "actions/checkout@") && s.With["fetch-depth"] == "0"
	}) < 0 {
		return errors.New("the build job does not check out with fetch-depth: 0, so the source commits are missing")
	}
	upload := len(build.Steps)
	for name, path := range map[string]string{"darkpanel-harness": "bin/harness", "darkpanel-linux-amd64": "bin/darkpanel-linux-amd64"} {
		at := build.index(groupStep{With: map[string]string{"name": name, "path": path}}.uploads)
		if at < 0 {
			return fmt.Errorf("the build job does not upload %s as %s", path, name)
		}
		upload = min(upload, at)
	}
	for _, want := range groupBuildSteps {
		at := build.index(func(s groupStep) bool { return s.Name == want.name })
		if at < 0 {
			return fmt.Errorf("the build job has no step named %q", want.name)
		}
		if lacks := build.Steps[at].holds(want.wants); lacks != "" {
			return fmt.Errorf("the step %q lacks %s", want.name, lacks)
		}
		if at > upload {
			return fmt.Errorf("the build job runs the step %q after it uploads bin/harness", want.name)
		}
	}
	return nil
}

func TestRunGroupBuildJob(t *testing.T) {
	_, yml, _ := groupCommitted(t)
	if err := groupCheckBuild(yml); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ from, to, want string }{
		{"\n  build:\n", "\n  compile:\n", "no build job"},
		{"          fetch-depth: 0\n", "", "fetch-depth: 0"},
		{"done 3< test/harness/upgrade_sources.txt", "done 3< sources.txt", "test/harness/upgrade_sources.txt"},
		{"git worktree add --detach", "git checkout", "git worktree add --detach"},
		{`make -C "$worktree" harness-builds`, "make harness-builds", `make -C "$worktree" harness-builds`},
		{`HARNESS_BUILDS="$version:harnesskeys"`, `HARNESS_BUILDS="$version:"`, `HARNESS_BUILDS="$version:harnesskeys"`},
		{`HARNESS_DIR="$scratch/out-$version"`, "", "HARNESS_DIR="},
		{`"bin/harness/darkpanel-$version"`, `"bin/other"`, `"bin/harness/darkpanel-$version"`},
		{"git worktree remove --force", "true", "git worktree remove"},
		{`"1.1.0:harnesskeys 1.1.1`, `"1.2.0:harnesskeys 1.1.1`, `HARNESS_BUILDS="1.1.0:harnesskeys`},
		{"1.1.1:harnesskeys,harnessbroken", "1.1.1:harnesskeys", "harnessbroken"},
		{"go test -c -o bin/harness/dockerapi.test", "go test -c -o bin/dockerapi.test", "bin/harness/dockerapi.test"},
		{"CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o bin/harness/databases.test", "go test -c -o bin/harness/databases.test", "bin/harness/databases.test"},
		{"GOARCH=amd64 go test -c -o bin/harness/tslocal.test", "GOARCH=arm64 go test -c -o bin/harness/tslocal.test", "bin/harness/tslocal.test"},
		{"        id: derper-cache\n", "", "id: derper-cache"},
		{"path: bin/harness/derper-*", "path: bin/harness/*", "path: bin/harness/derper-*"},
		{"hashFiles('release/derper.version',", "hashFiles('go.sum',", "release/derper.version"},
		{"        if: steps.derper-cache.outputs.cache-hit != 'true'\n", "", "cache-hit"},
		{"bin/harness -arch amd64", "bin/harness", "-arch amd64"},
		{"-tags harnesskeys,harness\n", "-tags harnesskeys\n", "-tags harnesskeys,harness"},
		{"buildinfo.Version=0.2.0", "buildinfo.Version=0.3.0", "buildinfo.Version=0.2.0"},
		{"-o bin/harness/darkpanel-0.2.0-state", "-o bin/darkpanel-0.2.0-state", "bin/harness/darkpanel-0.2.0-state"},
		{"go test -tags harness ./test/harness/...", "go test ./test/harness/...", "./test/harness/..."},
		{"          go test -tags harness ./cmd/darkpanel/\n", "", "./cmd/darkpanel/"},
		{"          path: bin/harness\n          retention-days: 3\n", "          path: bin/other\n          retention-days: 3\n", "does not upload bin/harness"},
		{"          path: bin/darkpanel-linux-amd64\n", "          path: bin/other\n", "does not upload bin/darkpanel-linux-amd64"},
	} {
		if n := strings.Count(yml, c.from); n != 1 {
			t.Errorf("the workflow holds %q %d times, want once", c.from, n)
			continue
		}
		if err := groupCheckBuild(strings.Replace(yml, c.from, c.to, 1)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q in place of %q: %v, want an error naming %q", c.to, c.from, err, c.want)
		}
	}
	for _, s := range groupBuildSteps {
		line := "      - name: " + s.name + "\n"
		if err := groupCheckBuild(strings.Replace(yml, line, "      - name: Other\n", 1)); err == nil || !strings.Contains(err.Error(), "no step named "+strconv.Quote(s.name)) {
			t.Errorf("no step %q: %v", s.name, err)
		}
		build, rest, _ := strings.Cut(yml, "\n  vm:\n")
		before, step, _ := strings.Cut(build, line)
		end := regexp.MustCompile(`(?m)^      (- |# )`).FindStringIndex(step)
		moved := before + step[end[0]:] + line + strings.TrimRight(step[:end[0]], "\n") + "\n\n  vm:\n" + rest
		if err := groupCheckBuild(moved); err == nil || !strings.Contains(err.Error(), "after it uploads") {
			t.Errorf("the step %q after the upload: %v", s.name, err)
		}
	}
}

// groupFakeGo stands for go: it notes its call, leaves a disk and a child behind, as a test that hit its -timeout
// does, and fails for the test of FAIL.
const groupFakeGo = `#!/usr/bin/env bash
call=$*
echo "$call" >>"$FAKE/calls"
while [ "$1" != -workdir ]; do shift; done
mkdir -p "$2" && touch "$2/vm.qcow2" "$2/vm.log"
sleep 300 &
echo $! >>"$FAKE/children"
echo "ran $call"
case "$call" in *"$FAIL"*) exit 3 ;; esac
if [ -n "${HANG:-}" ]; then wait; fi
`

func groupFake(t *testing.T, env ...string) (*exec.Cmd, *bytes.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(groupFakeGo), 0o755); err != nil { //nolint:gosec // G306: a script the test runs
		t.Fatal(err)
	}
	cmd := exec.Command("bash", groupScript, "networks", "debian-12")
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + dir + ":" + os.Getenv("PATH"), "FAKE=" + dir, "RUNNER_TEMP=" + dir,
		"GITHUB_WORKSPACE=/work", "GITHUB_SHA=abc"}, env...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	return cmd, &out, dir
}

func groupLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: a file in the test's own directory
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// groupGone fails the test when a process that the fake go left behind still runs.
func groupGone(t *testing.T, dir string, want int) {
	t.Helper()
	pids := groupLines(t, filepath.Join(dir, "children"))
	if len(pids) != want {
		t.Errorf("%d commands ran, want %d", len(pids), want)
	}
	for _, p := range pids {
		if stat, err := os.ReadFile("/proc/" + p + "/stat"); err == nil && !strings.Contains(string(stat), ") Z ") { //nolint:gosec // G304: a process of the fake go
			t.Errorf("the process %s of a command outlives it", p)
		}
	}
}

// TestRunGroupScript: a lane goes on after a command that failed, the group fails, and nothing of a command stays but
// its logs.
func TestRunGroupScript(t *testing.T) {
	for _, c := range []struct {
		fail string
		code int
	}{{"^TestM14Headscale$", 1}, {"^TestM4$", 1}, {"none", 0}} {
		cmd, out, dir := groupFake(t, "FAIL="+c.fail)
		_ = cmd.Run()
		if code := cmd.ProcessState.ExitCode(); code != c.code {
			t.Errorf("a failure of %s: exit code %d, want %d:\n%s", c.fail, code, c.code, out)
		}
		groupGone(t, dir, 5)
		calls := strings.Join(groupLines(t, filepath.Join(dir, "calls")), "\n")
		for _, order := range [][]string{{"TestM14(WireGuard|DNS)", "TestM4$"}, {"TestM14Headscale", "TestM13BaselineProbe", "TestM11CredsProbe"}} {
			at := -1
			for _, test := range order {
				next := strings.Index(calls, test)
				if next <= at {
					t.Errorf("the lane %v ran in another order:\n%s", order, calls)
				}
				at = next
			}
		}
		if want := "test -tags harness -timeout 70m -v -run ^TestM4$ ./test/harness/ -args -os debian-12 -m4 -dockerapi-test /work/bin/harness/dockerapi.test -bin /work/bin/darkpanel-linux-amd64 -m2 /work/bin/harness -commit abc -workdir " +
			dir + "/harness/m4 -cache " + os.Getenv("HOME") + "/.cache/darkpanel-harness"; !strings.Contains(calls, want) {
			t.Errorf("no call is\n%s\nin\n%s", want, calls)
		}
		for _, call := range strings.Split(calls, "\n") {
			if n := strings.Count(out.String(), "] ran "+call+"\n"); n != 1 {
				t.Errorf("the output of %s is printed %d times, want once:\n%s", call, n, out)
			}
		}
		if disks, _ := filepath.Glob(filepath.Join(dir, "harness", "*", "*.qcow2")); len(disks) > 0 {
			t.Errorf("the disks %v stay", disks)
		}
		if logs, _ := filepath.Glob(filepath.Join(dir, "harness", "*", "*.log")); len(logs) != 5 {
			t.Errorf("the logs %v stay, want 5", logs)
		}
		if failed := strings.Count(out.String(), "::error::"); failed != c.code {
			t.Errorf("a failure of %s: %d errors, want %d:\n%s", c.fail, failed, c.code, out)
		}
	}
}

// TestRunGroupScriptStops: both lanes run at the same time, and a signal ends them with everything they started.
func TestRunGroupScriptStops(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		cmd, out, dir := groupFake(t, "FAIL=none", "HANG=1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		for len(groupLines(t, filepath.Join(dir, "children"))) < 2 && time.Since(started) < 20*time.Second {
			time.Sleep(20 * time.Millisecond)
		}
		if err := cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 143 || !strings.Contains(out.String(), "[b] ran ") {
			t.Errorf("%s: exit code %d, want 143 and the output of both lanes:\n%s", sig, code, out)
		}
		groupGone(t, dir, 2)
	}
}
