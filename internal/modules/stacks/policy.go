package stacks

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// Violation is one key the untrusted stack policy refuses (spec 4): the
// Compose file it is in (empty for the resolved configuration), the service
// when it is a service's, and the key's path. It never holds a value.
type Violation struct {
	File    string `json:"file,omitempty"`
	Service string `json:"service,omitempty"`
	Key     string `json:"key"`
}

func (v Violation) String() string {
	var b strings.Builder
	if v.File != "" {
		b.WriteString(v.File + ": ")
	}
	if v.Service != "" {
		b.WriteString("service " + v.Service + ": ")
	}
	b.WriteString(v.Key)
	return b.String()
}

// field is v as a field error: its JSON pointer is /services/<service>/<key>,
// or /<section>/<key> for a key of no service, where the key is one segment
// as String writes it; its message is the file.
func (v Violation) field() errcode.FieldError {
	segments := []string{"services", v.Service, v.Key}
	if v.Service == "" {
		segments = []string{v.Key}
		if i := strings.IndexAny(v.Key, ".["); i > 0 {
			segments = []string{v.Key[:i], strings.TrimPrefix(v.Key[i:], ".")}
		}
	}
	var path strings.Builder
	for _, s := range segments {
		path.WriteString("/" + pointerEscape.Replace(s))
	}
	return errcode.FieldError{Path: path.String(), Message: cmp.Or(v.File, "the resolved configuration")}
}

var pointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

// restricted is the refusal of an untrusted stack whose Compose files the
// policy refuses: it names each file or service and key, never a value, in
// its sentence and as one field error each. A file that is no YAML is named
// alone, since trust does not mend it; neither does it mend a build section.
func restricted(vs []Violation) error {
	for _, v := range vs {
		if strings.HasPrefix(v.Key, errNotYAML.Error()) {
			return refuse(errcode.DockerComposeUnavailable, "%s is %s; correct it in the repository", v.File, v.Key)
		}
	}
	builds := 0
	for _, v := range vs {
		if v.Service != "" && v.Key == "build" {
			builds++
		}
	}
	advice, lifted := "", "it"
	if builds > 0 {
		advice, lifted = "; "+noBuilds+", not for a trusted stack either: publish the image to a registry and name it with image: in place of build:", "the rest"
	}
	if builds < len(vs) {
		advice += "; an admin can trust the stack to lift " + lifted
	}
	more := len(vs) - maxNamed
	vs = vs[:min(len(vs), maxNamed)]
	names, fields := make([]string, len(vs)), make([]errcode.FieldError, len(vs))
	for i, v := range vs {
		names[i], fields[i] = v.String(), v.field()
	}
	if more > 0 {
		rest := "and " + strconv.Itoa(more) + " more"
		names, fields = append(names, rest), append(fields, errcode.FieldError{Path: "/" + rest, Message: "all files"})
	}
	return core.Definite(&errcode.Error{Code: errcode.StacksRestricted, Fields: fields,
		Detail: "the untrusted stack policy refuses " + strings.Join(names, "; ") + advice})
}

var dataSubPattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func keySet(keys ...string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// The allowlists of spec 4; a key that is in none of them is refused.
var (
	plainServiceKeys = keySet("image", "command", "entrypoint", "environment", "expose", "tmpfs", "restart", "labels",
		"user", "working_dir", "domainname", "extra_hosts", "dns", "dns_search", "dns_opt", "stop_signal", "stop_grace_period",
		"init", "read_only", "cap_drop", "mem_limit", "mem_reservation", "memswap_limit", "cpus", "cpu_shares", "pids_limit",
		"shm_size", "stdin_open", "tty", "profiles", "pull_policy", "scale")
	portKeys        = keySet("target", "published", "host_ip", "protocol", "mode", "name", "app_protocol")
	healthcheckKeys = keySet("test", "interval", "timeout", "retries", "start_period", "start_interval", "disable")
	loggingKeys     = keySet("driver", "options")
	dependsKeys     = keySet("condition", "restart", "required")
	ulimitKeys      = keySet("soft", "hard")
	referenceKeys   = keySet("source", "target", "uid", "gid", "mode")
	restartKeys     = keySet("condition", "delay", "max_attempts", "window")
	limitKeys       = keySet("cpus", "memory", "pids")
	reservationKeys = keySet("cpus", "memory")
	envFileKeys     = keySet("path", "required", "format")
	mountKeys       = keySet("type", "source", "target", "read_only", "bind", "volume", "tmpfs")
	mountSubKeys    = map[string]map[string]bool{"bind": keySet("create_host_path"), "volume": keySet("nocopy"), "tmpfs": keySet("size", "mode")}
	networkKeys     = keySet("driver", "internal", "enable_ipv4", "enable_ipv6")
)

// sharedNetwork is the one external network a stack may join.
const sharedNetwork = "darkpanel-data"

// policy checks one Compose document against the untrusted stack policy.
type policy struct {
	repoDir, dataDir string
	// file is the document's path relative to repoDir; empty for the
	// resolved configuration.
	file string
	// dir is the directory the document's relative paths start from.
	dir string
	// resolved is true for config --format json output, whose paths are
	// absolute and whose objects carry the names Compose gives them.
	resolved bool
	project  string
	out      *[]Violation
	// load checks a Compose file that a raw document names; nil when
	// resolved.
	load func(visit)
	// includes are the files a raw document includes.
	includes []inclusion
}

func (p *policy) refuse(service, key string) {
	*p.out = append(*p.out, Violation{File: p.file, Service: cut(service), Key: cut(key)})
}

// reader reads the Compose files of one stack for CheckRaw.
type reader struct {
	repoDir, dataDir string
	checked          map[string][]byte
	out              []Violation
	read             map[visit]*source
	// first is the Compose file whose includes are read. size and values are
	// what the files so far take of maxChecked and maxValues, and full says
	// that a limit is met.
	first        string
	size, values int
	full         bool
	// timeUp is the Err of the call's context, and err what it said.
	timeUp func() error
	err    error
}

// refuse refuses file as a whole. Of the limits only the first met is named.
func (r *reader) refuse(file string, why error) {
	var limit limitError
	if errors.As(why, &limit) {
		if r.full {
			return
		}
		r.full = true
	}
	r.out = append(r.out, Violation{File: file, Key: why.Error()})
}

// load checks the file of v and every file it names, while there is time.
func (r *reader) load(v visit) {
	if r.full || r.err != nil || r.read[v] != nil {
		return
	}
	if r.err = r.timeUp(); r.err != nil {
		return
	}
	if len(r.read) == maxFiles {
		r.refuse(r.first, errTooManyFiles)
		return
	}
	s := &source{}
	r.read[v] = s
	text, err := r.check(v, s)
	if err != nil {
		r.refuse(v.file, err)
		return
	}
	if other, ok := r.checked[v.file]; ok && !bytes.Equal(other, text) {
		r.refuse(v.file, errors.New("relative paths that start from two directories"))
	}
	r.checked[v.file] = text
}

// check reads the file of v into s, checks it, and answers what to give Compose
// in its place. An error is why the file is refused as a whole.
func (r *reader) check(v visit, s *source) ([]byte, error) {
	data, err := readSource(filepath.Join(r.repoDir, v.file))
	if err != nil {
		return nil, err
	}
	if r.size += len(data); r.size > maxChecked {
		return nil, errTogether
	}
	docs, values, err := readYAML(data, maxValues-r.values)
	r.values += values
	if err != nil {
		return nil, err
	}
	p := &policy{repoDir: r.repoDir, dataDir: r.dataDir, file: v.file, dir: v.dir, out: &r.out, load: r.load}
	for _, doc := range docs {
		p.document(doc)
	}
	s.documents, s.includes = len(docs), p.includes
	text, err := encodeYAML(docs)
	if r.size += max(len(text)-len(data), 0); err == nil && r.size > maxChecked {
		err = errTogether
	}
	return text, err
}

// readSource reads a Compose file of maxFileSize at most.
func readSource(name string) ([]byte, error) {
	f, err := os.Open(name) //nolint:gosec // G304: a file inside the checkout, symlinks resolved first
	if err != nil {
		return nil, errUnreadable
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	switch {
	case err != nil:
		return nil, errUnreadable
	case len(data) > maxFileSize:
		return nil, errFileSize
	}
	return data, nil
}

// CheckRaw checks the Compose files of a stack's checkout, given relative to
// repoDir, and every file they name, before Compose reads them. projectDir is
// the project directory Compose is given, dataDir the stack's data directory.
//
// checked is what each of these files, by its path relative to repoDir, has to
// hold when Compose reads it. Compose has a YAML reader of its own, and two
// readers can take one text for two things: where the name of an anchor ends,
// which key is a merge. checked leaves nothing to take otherwise, and names
// every file by the absolute path that was checked.
//
// A file has limits, and so have all of them together, but a file can still
// take seconds. So ctx is looked at before each: an error is its end, and
// nothing counts as checked then.
func CheckRaw(ctx context.Context, repoDir, projectDir string, files []string, dataDir string) (checked map[string][]byte, vs []Violation, err error) {
	r := &reader{repoDir: repoDir, dataDir: dataDir, checked: map[string][]byte{}, read: map[visit]*source{}, timeUp: ctx.Err}
	count := 0
	for _, f := range files {
		target, ok := insideRepo(repoDir, repoDir, f)
		if !ok {
			r.refuse(f, errors.New("path"))
			continue
		}
		r.first = target
		// Compose reads the paths of every -f file from the project
		// directory, wherever the file is.
		v := visit{target, projectDir}
		r.load(v)
		if r.read[v] == nil {
			continue
		}
		n, nested := r.follow(v)
		if count += n; count > maxFiles {
			r.refuse(target, errTooManyFiles)
		}
		if nested > maxNested {
			r.refuse(target, errTooNested)
		}
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	return r.checked, sorted(r.out), nil
}

// CheckResolved checks the output of config --format json, its paths
// rebased onto repoDir by the caller.
func CheckResolved(cfg []byte, repoDir, dataDir string) []Violation {
	var out []Violation
	var doc any
	dec := json.NewDecoder(bytes.NewReader(cfg))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return []Violation{{Key: "configuration is not valid JSON"}}
	}
	p := &policy{repoDir: repoDir, dataDir: dataDir, dir: repoDir, resolved: true, out: &out}
	if m, ok := doc.(map[string]any); ok {
		p.project, _ = m["name"].(string)
	}
	p.document(doc)
	return sorted(out)
}

func sorted(v []Violation) []Violation {
	slices.SortFunc(v, func(a, b Violation) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(v)
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func empty(v any) bool {
	if v == nil {
		return true
	}
	m, ok := asMap(v)
	return ok && len(m) == 0
}

// insideRepo resolves ref, relative to dir, with symlinks resolved, and
// answers its path relative to repoDir when it stays inside it. A ref
// holding $ is refused: no interpolated path escapes this check. So is one
// that a link outside the repository leads into it: a container can write
// below the data directory, and change such a link once it is checked. So is
// one of more than maxLevels: each is looked up by itself.
func insideRepo(repoDir, dir, ref string) (string, bool) {
	if ref == "" || strings.Contains(ref, "$") {
		return "", false
	}
	if !filepath.IsAbs(ref) {
		ref = filepath.Join(dir, ref)
	}
	if !within(repoDir, ref) || strings.Count(ref[len(repoDir):], "/") > maxLevels {
		return "", false
	}
	root, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		return "", false
	}
	resolved, err := evalExisting(filepath.Clean(ref), 0)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

// evalExisting resolves the symlinks of p's longest existing ancestor: a
// file an optional env_file names may be missing. A symlink whose target is
// missing is followed to where that target would be, which may be outside.
func evalExisting(p string, depth int) (string, error) {
	if depth > 40 {
		return "", errors.New("too many levels of symbolic links")
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return resolved, err
	}
	if info, lerr := os.Lstat(p); lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(p), target)
		}
		return evalExisting(filepath.Clean(target), depth+1)
	}
	parent := filepath.Dir(p)
	if parent == p {
		return "", err
	}
	base, err := evalExisting(parent, depth+1)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.Base(p)), nil
}

func (p *policy) document(doc any) {
	m, ok := asMap(doc)
	if !ok {
		p.refuse("", "document")
		return
	}
	for k, v := range m {
		switch {
		case k == "name" || strings.HasPrefix(k, "x-"):
		case k == "version" && plainValue(v):
			// Compose ignores it, and many files still carry it.
		case k == "services":
			p.each(v, k, p.service)
		case k == "volumes":
			p.each(v, k, p.volume)
		case k == "networks":
			p.each(v, k, p.network)
		case k == "secrets":
			p.each(v, k, func(name string, val any) { p.object(k, name, val, keySet("file", "environment")) })
		case k == "configs":
			p.each(v, k, func(name string, val any) { p.object(k, name, val, keySet("file", "environment", "content")) })
		case k == "include":
			p.include(v)
		default:
			p.refuse("", k)
		}
	}
}

// plainValue reports whether v is a string or a number.
func plainValue(v any) bool {
	switch v.(type) {
	case string, json.Number, int, int64, uint64, float64:
		return true
	}
	return false
}

func (p *policy) each(v any, key string, fn func(name string, val any)) {
	if v == nil {
		return
	}
	m, ok := asMap(v)
	if !ok {
		p.refuse("", key)
		return
	}
	for name, val := range m {
		fn(name, val)
	}
}

// keys refuses every key of v outside allowed, under prefix.
func (p *policy) keys(service, prefix string, v any, allowed map[string]bool) map[string]any {
	if v == nil {
		return nil
	}
	m, ok := asMap(v)
	if !ok {
		p.refuse(service, prefix)
		return nil
	}
	for k := range m {
		if !allowed[k] {
			p.refuse(service, prefix+"."+k)
		}
	}
	return m
}

func (p *policy) include(v any) {
	list, ok := v.([]any)
	if !ok {
		p.refuse("", "include")
		return
	}
	for i, e := range list {
		at := "include[" + strconv.Itoa(i) + "]"
		path := e
		if _, ok := e.(string); !ok {
			path = p.keys("", at, e, keySet("path"))["path"]
		}
		paths, ok := path.([]any)
		if !ok {
			paths = []any{path}
		}
		// Compose reads the paths of all the files of an entry from the
		// directory of its first.
		dir := ""
		for j := range paths {
			var target string
			if target, paths[j] = p.ref("", at+".path", paths[j]); target != "" {
				dir = cmp.Or(dir, p.dirOf(target))
				v := visit{target, dir}
				p.load(v)
				p.includes = append(p.includes, inclusion{at + ".path", v})
			}
		}
		list[i] = map[string]any{"path": paths}
	}
}

// ref checks a path a document names: inside the repository, without $ and
// without a leading ~, which Compose replaces by the home directory of the
// user it runs as. It answers the file's path in the repository, "" for one it
// refuses and in the resolved configuration, and what to put in v's place.
func (p *policy) ref(service, key string, v any) (target string, checked any) {
	s, ok := v.(string)
	switch {
	case !ok:
	case p.resolved:
		if !strings.Contains(s, "$") && within(p.repoDir, s) {
			return "", v
		}
	case !strings.HasPrefix(s, "~"):
		if target, ok := insideRepo(p.repoDir, p.dir, s); ok {
			return target, filepath.Join(p.repoDir, target)
		}
	}
	p.refuse(service, key)
	return "", v
}

func (p *policy) dirOf(target string) string {
	return filepath.Join(p.repoDir, filepath.Dir(target))
}

// within reports whether the absolute path s is dir or below it. One that holds
// a ".." is not: Compose and Docker may open it as it is written, and a link on
// the way, such as one that a container made in the data directory, then leads
// it elsewhere than it reads.
func within(dir, s string) bool {
	if slices.Contains(strings.Split(s, "/"), "..") {
		return false
	}
	s = filepath.Clean(s)
	return filepath.IsAbs(s) && (s == dir || strings.HasPrefix(s, dir+"/"))
}

func managedName(s string) bool { return strings.HasPrefix(s, reservedPrefix) }

func (p *policy) service(name string, v any) {
	if managedName(name) {
		p.refuse(name, "name")
	}
	m, ok := asMap(v)
	if !ok {
		if v != nil {
			p.refuse(name, "service")
		}
		return
	}
	m["labels"] = p.labels(name, "labels", m["labels"])
	for k, val := range m {
		switch k {
		case "container_name", "hostname":
			if s, _ := val.(string); managedName(s) {
				p.refuse(name, k)
			}
		case "security_opt":
			list, ok := val.([]any)
			for _, o := range list {
				ok = ok && o == "no-new-privileges:true"
			}
			if !ok {
				p.refuse(name, k)
			}
		case "deploy":
			p.deploy(name, val)
		case "env_file":
			m[k] = p.envFile(name, val)
		case "volumes":
			p.mounts(name, val)
		case "networks":
			p.serviceNetworks(name, val)
		case "extends":
			if _, ok := val.(string); ok {
				break
			}
			if e := p.keys(name, k, val, keySet("service", "file")); e != nil && e["file"] != nil {
				var target string
				if target, e["file"] = p.ref(name, "extends.file", e["file"]); target != "" {
					p.load(visit{target, p.dirOf(target)})
				}
			}
		case "ports":
			p.list(name, k, val, func(at string, e any) {
				if _, number := e.(int); !number {
					p.keys(name, at, e, portKeys)
				}
			})
		case "healthcheck":
			p.keys(name, k, val, healthcheckKeys)
		case "logging":
			// Another driver has the daemon connect where the stack says, or
			// use the daemon's own cloud credentials.
			if l := p.keys(name, k, val, loggingKeys); l != nil {
				if d, ok := l["driver"]; ok && d != "json-file" && d != "local" && d != "none" {
					p.refuse(name, "logging.driver")
				}
			}
		case "depends_on":
			if _, ok := val.([]any); !ok {
				p.each(val, k, func(dep string, e any) { p.keys(name, k+"."+dep, e, dependsKeys) })
			}
		case "ulimits":
			p.each(val, k, func(u string, e any) {
				if _, ok := asMap(e); ok {
					p.keys(name, k+"."+u, e, ulimitKeys)
				}
			})
		case "secrets", "configs":
			p.list(name, k, val, func(at string, e any) { p.keys(name, at, e, referenceKeys) })
		default:
			if !plainServiceKeys[k] && !strings.HasPrefix(k, "x-") {
				p.refuse(name, k)
			}
		}
	}
}

// labels answers what to put in place of an object's labels: the same with
// core.LabelModule empty, by which Darkpanel knows the objects of its modules
// and lets nobody else change them. A service gets one in any case, because
// Docker gives a container each label of its image that it lacks.
func (p *policy) labels(service, key string, v any) any {
	if p.resolved {
		m, _ := asMap(v)
		if owner := m[core.LabelModule]; owner != nil && owner != "" {
			p.refuse(service, key+"."+core.LabelModule)
		}
		return v
	}
	switch l := v.(type) {
	case nil:
		return map[string]any{core.LabelModule: ""}
	case map[string]any:
		l[core.LabelModule] = ""
	case []any:
		// An entry may hold a variable in its name, and Compose takes the last
		// of two with one name.
		return append(slices.DeleteFunc(l, func(e any) bool {
			s, _ := e.(string)
			name, _, _ := strings.Cut(s, "=")
			return name == core.LabelModule
		}), core.LabelModule+"=")
	}
	return v
}

// list calls fn for each entry of v that is a mapping; a string entry is
// the short syntax.
func (p *policy) list(service, key string, v any, fn func(at string, e any)) {
	l, ok := v.([]any)
	if !ok {
		if v != nil {
			p.refuse(service, key)
		}
		return
	}
	for i, e := range l {
		if _, short := e.(string); !short {
			fn(key+"["+strconv.Itoa(i)+"]", e)
		}
	}
}

func (p *policy) deploy(service string, v any) {
	d := p.keys(service, "deploy", v, keySet("replicas", "restart_policy", "resources", "placement"))
	if d == nil {
		return
	}
	if pl, ok := d["placement"]; ok && (!p.resolved || !empty(pl)) {
		p.refuse(service, "deploy.placement")
	}
	p.keys(service, "deploy.restart_policy", d["restart_policy"], restartKeys)
	r := p.keys(service, "deploy.resources", d["resources"], keySet("limits", "reservations"))
	if r != nil {
		p.keys(service, "deploy.resources.limits", r["limits"], limitKeys)
		p.keys(service, "deploy.resources.reservations", r["reservations"], reservationKeys)
	}
}

// envFile checks an env_file and answers what to put in its place.
func (p *policy) envFile(service string, v any) []any {
	entries, ok := v.([]any)
	if !ok {
		entries = []any{v}
	}
	for i, e := range entries {
		if m, ok := asMap(e); ok {
			p.keys(service, "env_file", m, envFileKeys)
			_, m["path"] = p.ref(service, "env_file", m["path"])
		} else {
			_, entries[i] = p.ref(service, "env_file", e)
		}
	}
	return entries
}

func (p *policy) serviceNetworks(service string, v any) {
	if _, ok := v.([]any); ok {
		return
	}
	p.each(v, "networks", func(n string, e any) {
		if !empty(e) {
			p.keys(service, "networks."+n, e, map[string]bool{})
		}
	})
}

// mounts checks a service's volumes: named volumes, tmpfs, a read-write
// bind of exactly one directory below the data directory, and a read-only
// bind inside the repository.
func (p *policy) mounts(service string, v any) {
	list, ok := v.([]any)
	if !ok {
		p.refuse(service, "volumes")
		return
	}
	for i, e := range list {
		at := "volumes[" + strconv.Itoa(i) + "]"
		var kind, source string
		readOnly := false
		if s, ok := e.(string); ok {
			kind, source, readOnly = shortMount(s)
		} else {
			m := p.keys(service, at, e, mountKeys)
			if m == nil {
				continue
			}
			kind, _ = m["type"].(string)
			source, _ = m["source"].(string)
			readOnly, _ = m["read_only"].(bool)
			for sub, allowed := range mountSubKeys {
				p.keys(service, at+"."+sub, m[sub], allowed)
			}
		}
		switch kind {
		case "volume", "tmpfs":
		case "bind":
			p.bind(service, at, source, readOnly)
		default:
			p.refuse(service, at+".type")
		}
	}
}

// shortMount reads SOURCE:TARGET[:MODE]; a source that is no path names a
// volume.
func shortMount(s string) (kind, source string, readOnly bool) {
	parts := strings.Split(s, ":")
	if len(parts) == 1 {
		return "volume", "", false
	}
	source = parts[0]
	if len(parts) > 2 {
		readOnly = slices.Contains(strings.Split(parts[2], ","), "ro")
	}
	if strings.HasPrefix(source, "/") || strings.HasPrefix(source, ".") || strings.HasPrefix(source, "~") || strings.Contains(source, "$") {
		return "bind", source, readOnly
	}
	return "volume", source, false
}

func (p *policy) bind(service, at, source string, readOnly bool) {
	if strings.Contains(source, "$") {
		if !p.resolved {
			return // the resolved configuration checks it
		}
		p.refuse(service, at)
		return
	}
	if strings.HasPrefix(source, "~") {
		p.refuse(service, at)
		return
	}
	if !filepath.IsAbs(source) {
		source = filepath.Join(p.dir, source)
	}
	if readOnly {
		// Docker follows a symlink in the source when it mounts it.
		if _, ok := insideRepo(p.repoDir, p.dir, source); !ok {
			p.refuse(service, at)
		}
		return
	}
	rel, err := filepath.Rel(p.dataDir, source)
	if err != nil || !within(p.dataDir, source) || strings.Contains(rel, "/") || !dataSubPattern.MatchString(rel) {
		p.refuse(service, at)
	}
}

// generated reports whether name is the name Compose gives the object key
// of the project in the resolved configuration.
func (p *policy) generated(key string, name any) bool {
	return p.resolved && p.project != "" && name == p.project+"_"+key
}

func (p *policy) volume(key string, v any) {
	m := p.keys("", "volumes."+key, v, keySet("labels", "driver", "name"))
	if m == nil {
		return
	}
	if d, ok := m["driver"]; ok && d != "local" {
		p.refuse("", "volumes."+key+".driver")
	}
	if n, ok := m["name"]; ok && !p.generated(key, n) {
		p.refuse("", "volumes."+key+".name")
	}
	if l, ok := m["labels"]; ok {
		m["labels"] = p.labels("", "volumes."+key+".labels", l)
	}
}

func (p *policy) network(key string, v any) {
	prefix := "networks." + key
	m, ok := asMap(v)
	if !ok {
		if v != nil {
			p.refuse("", prefix)
		}
		return
	}
	if key == sharedNetwork && m["external"] == true {
		for k, val := range m {
			allowed := k == "external" || k == "name" && val == sharedNetwork || k == "ipam" && empty(val)
			if !allowed {
				p.refuse("", prefix+"."+k)
			}
		}
		return
	}
	for k, val := range m {
		switch {
		case k == "driver" && val != "bridge":
			p.refuse("", prefix+".driver")
		case k == "labels":
			m[k] = p.labels("", prefix+".labels", val)
		case networkKeys[k]:
		case k == "ipam" && empty(val):
		case k == "name" && p.generated(key, val):
		default:
			p.refuse("", prefix+"."+k)
		}
	}
}

// object checks a top-level secret or config.
func (p *policy) object(kind, key string, v any, allowed map[string]bool) {
	prefix := kind + "." + key
	m, ok := asMap(v)
	if !ok {
		p.refuse("", prefix)
		return
	}
	for k, val := range m {
		switch {
		case k == "file" && allowed[k]:
			_, m[k] = p.ref("", prefix+".file", val)
		case allowed[k]:
		case k == "name" && p.generated(key, val):
		default:
			p.refuse("", prefix+"."+k)
		}
	}
}
