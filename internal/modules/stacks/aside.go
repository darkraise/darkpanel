package stacks

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // G505: the hash git names an object by
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

// The containers of a trusted stack can write in its checkout, through a bind
// of ./data or of a file of the repository, and so can somebody on the host.
// git checkout --force puts the commit's files in the place of theirs without
// a word. So what is in the way of a commit is moved beside the checkout
// first, and moved back when the commit before is checked out again.

const (
	// replacedDir holds what was moved: a directory for each change and, in a
	// file beside it, the list of what is in it. A deploy writes its list, headed
	// by the commit it checks out, before it touches the checkout. At its end the
	// head goes, and the list too when nothing was moved: one that was cut off
	// leaves both.
	replacedDir = "replaced"
	listSuffix  = ".list"
	// undoneSuffix ends the name for what was moved when the change went back.
	undoneSuffix = "-undone"
	// gitlink is the mode of a submodule in a commit.
	gitlink = "160000"
	// lookTimeout is how long a delete waits for git to tell what it has.
	lookTimeout = 20 * time.Second
)

func (st stackCtx) inRepo(p string) string { return st.name + "/" + repoDir + "/" + p }

func (st stackCtx) inReplaced(p string) string { return st.name + "/" + replacedDir + "/" + p }

// gitEach calls f for each field that git prints with args, which have to hold
// -z: it ends each with a NUL byte.
func (st stackCtx) gitEach(ctx context.Context, f func(string), args ...string) error {
	args = append([]string{"-C", st.dir}, args...)
	err := st.exec.Pipe(ctx, core.Cmd{Path: platform.GitPath, Args: args, Env: gitEnv(stackCtx{}), MaxMemory: gitMemory(args)}, nil, &nulFields{f: f})
	var x *platform.StreamExit
	switch {
	case errors.As(err, &x):
		return &gitError{verb: gitVerb(args), stderr: x.Stderr}
	case err != nil:
		return fmt.Errorf("stacks: git %s: %w", gitVerb(args), err)
	}
	return nil
}

// nulFields calls f for each field of what is written to it that a NUL byte
// ends.
type nulFields struct {
	f    func(string)
	rest []byte
}

func (w *nulFields) Write(b []byte) (int, error) {
	w.rest = append(w.rest, b...)
	for {
		field, rest, ok := bytes.Cut(w.rest, []byte{0})
		if !ok {
			return len(b), nil
		}
		w.f(string(field))
		w.rest = rest
	}
}

// strays calls f for each path of the checkout that is not as git or Darkpanel
// wrote it: a tracked file that was changed or is gone, and what git does not
// track, where a directory without a tracked file is one path. The directory
// of a submodule that holds anything counts as not tracked. A directory's path
// ends in a slash.
func (st stackCtx) strays(ctx context.Context, f func(p string, tracked bool)) error {
	return st.gitEach(ctx, func(field string) {
		tag, rest, _ := strings.Cut(field, " ")
		if tag == "?" {
			f(rest, false)
			return
		}
		entry, p, _ := strings.Cut(rest, "\t") // <mode> <object> <stage>
		mode, object, _ := strings.Cut(entry, " ")
		object, _, _ = strings.Cut(object, " ")
		switch {
		case mode == gitlink:
			if held, err := st.tree.ReadDir(st.inRepo(p)); tag == "H" && err == nil && len(held) > 0 {
				f(p+"/", false)
			}
		case tag == "C" && !st.asWritten(p, object):
			f(p, true)
		}
	}, "ls-files", "-z", "-t", "-s", "--modified", "--others", "--directory", "--no-empty-directory")
}

// asWritten reports whether the tracked file p, which git calls changed, has
// the content of object all the same, so that only its mode was changed, or is
// a Compose file that Darkpanel wrote back.
func (st stackCtx) asWritten(p, object string) bool {
	info, err := st.tree.Stat(st.inRepo(p))
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2*maxChecked {
		return false
	}
	text, err := st.tree.ReadFile(st.inRepo(p))
	if err != nil {
		return false
	}
	sum := sha1.New() //nolint:gosec // G401: the hash git names an object by
	if len(object) == hex.EncodedLen(sha256.Size) {
		sum = sha256.New()
	}
	_, _ = fmt.Fprintf(sum, "blob %d\x00%s", len(text), text)
	return hex.EncodeToString(sum.Sum(nil)) == object || bytes.HasPrefix(text, []byte(checkedHeader))
}

// indexEntry is a file of git's index that a commit has otherwise, or lacks (A),
// or a file of the commit that the index lacks (D).
type indexEntry struct {
	// The mode and the object that the commit has, and those of the index.
	oldMode, newMode, old, new string
	status                     string
}

// indexAgainst calls f for each file that git's index has otherwise than commit.
func (st stackCtx) indexAgainst(ctx context.Context, commit string, f func(e indexEntry, p string)) error {
	var entry []string
	return st.gitEach(ctx, func(field string) {
		if entry == nil {
			entry = strings.Fields(strings.TrimPrefix(field, ":"))
			return
		}
		if len(entry) == 5 {
			f(indexEntry{oldMode: entry[0], newMode: entry[1], old: entry[2], new: entry[3], status: entry[4]}, field)
		}
		entry = nil
	}, "diff-index", "--cached", "--no-renames", "--diff-filter=ADMT", "-z", commit)
}

// staged are the files that somebody put into git's index, or committed, since
// Darkpanel checked commit out: git takes them for its own, and nothing else has
// them. A submodule is not among them, since a checkout leaves its directory.
// Without a commit, Darkpanel has put nothing into the index, and what is there
// is held against the branch as the last fetch found it.
func (st stackCtx) staged(ctx context.Context, commit string) (map[string]bool, error) {
	out, ofBranch := map[string]bool{}, commit == ""
	if ofBranch {
		if _, err := st.tree.Stat(st.inRepo(".git/index")); errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		head, err := gitRun(ctx, st, "-C", st.dir, "rev-parse", "refs/remotes/origin/"+st.branch)
		if err != nil {
			return nil, err
		}
		commit = strings.TrimSpace(string(head))
	}
	err := st.indexAgainst(ctx, commit, func(e indexEntry, p string) {
		if e.status != "D" && e.old != e.new && e.newMode != gitlink && !st.asWritten(p, e.old) {
			out[p] = true
		}
	})
	if err != nil && !ofBranch && strings.Contains(err.Error(), "bad object "+commit) {
		// Somebody removed the checkout, and a fetch cloned it anew.
		return st.staged(ctx, "")
	}
	return out, err
}

// ours is the commit that Darkpanel checked out last: the one that is checked out
// when it is among commits, those it may have been, and else the first of them,
// on which somebody has committed.
func (st stackCtx) ours(ctx context.Context, commits ...string) (string, error) {
	out, err := gitRun(ctx, st, "-C", st.dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if head := strings.TrimSpace(string(out)); slices.Contains(commits, head) {
		return head, nil
	}
	return cmp.Or(commits...), nil
}

// leftover is a deploy that did not get to its end, with the commit it checked
// out and what it moved and did not bring back.
type leftover struct {
	id, commit string
	paths      []string
}

// lastCheckout is ours of the commits that the deploys of st checked out or went
// back to, "" when there was none, with the deploys since the last one that
// succeeded that did not bring back what they had moved.
func (st stackCtx) lastCheckout(ctx context.Context, q querier) (commit string, left []leftover, err error) {
	if holds, err := st.holdsFiles(); err != nil || !holds {
		return "", nil, err
	}
	commits := make([]string, 2, 4)
	if commits[0], err = deployedCommit(ctx, q, st.name); err != nil {
		return "", nil, err
	}
	var last string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT to_commit FROM stacks_deploys WHERE stack = ?1 ORDER BY id DESC LIMIT 1), ''),
		COALESCE((SELECT change_id FROM stacks_deploys WHERE stack = ?1 AND result = ?2 ORDER BY id DESC LIMIT 1), '')`,
		st.name, deploySucceeded).Scan(&commits[1], &last); err != nil {
		return "", nil, fmt.Errorf("stacks: read the last deploy of %s: %w", st.name, err)
	}
	lists, err := st.tree.ReadDir(st.name + "/" + replacedDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("stacks: read what deploys of %s moved: %w", st.name, err)
	}
	for _, e := range lists {
		id, ok := strings.CutSuffix(e.Name(), listSuffix)
		if !ok || strings.Contains(id, undoneSuffix) || id <= last || last != "" && strings.HasPrefix(id, last) {
			continue
		}
		l := leftover{id: id}
		if l.commit, l.paths, _, err = st.readList(id); err != nil {
			return "", nil, err
		}
		l.paths = st.inDir(id, l.paths)
		commits, left = append(commits, l.commit), append(left, l)
	}
	commit, err = st.ours(ctx, commits...)
	return commit, left, err
}

// readList reads the list of the directory name of replacedDir: the commit of a
// deploy that has not ended, else "", and the paths. ok is false when there is
// none.
func (st stackCtx) readList(name string) (commit string, paths []string, ok bool, err error) {
	list, err := st.tree.ReadFile(st.inReplaced(name + listSuffix))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, false, nil
	}
	for line := range strings.Lines(string(list)) {
		if err != nil {
			break
		}
		if line = strings.TrimSuffix(line, "\n"); commitPattern.MatchString(line) {
			commit = line
			continue
		}
		var p string
		p, err = strconv.Unquote(line)
		paths = append(paths, p)
	}
	if err != nil {
		return "", nil, false, fmt.Errorf("stacks: read what was moved from the checkout of %s: %w", st.name, err)
	}
	return commit, paths, true, nil
}

// gitFree refuses a deploy while git's index is locked: nothing could be checked
// out then, and not the commit before either. A git that runs holds the lock for
// a moment, and one that was killed for good.
func (st stackCtx) gitFree() error {
	const lock = ".git/index.lock"
	switch _, err := st.tree.Stat(st.inRepo(lock)); {
	case err == nil:
		return cutShort(errcode.ChangeBusy, "%s/%s is there: another git runs in the checkout of stack %s, or was killed there, as by a power cut; "+
			"remove the file when none runs", st.dir, lock, st.name)
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return nil
	default:
		return core.Definite(fmt.Errorf("stacks: look for %s of %s: %w", lock, st.name, err))
	}
}

// occupant is what stands in the checkout where a commit has the file p: p
// itself, with a slash when it is a directory, or the file or link that is in
// the way to it. It is "" when there is nothing.
func (st stackCtx) occupant(p string) (string, error) {
	link := ""
	for at := p; at != "."; at = path.Dir(at) {
		switch info, err := st.tree.Stat(st.inRepo(at)); {
		case errors.Is(err, fs.ErrNotExist):
			return "", nil
		case errors.Is(err, syscall.ELOOP):
			link = at
		case errors.Is(err, syscall.ENOTDIR):
		case err != nil:
			return "", err
		case !info.IsDir():
			return at, nil
		case at == p:
			return p + "/", nil
		default:
			return link, nil
		}
	}
	return link, nil
}

// covers reports whether p is o, or lies in it when o is a directory.
func covers(o, p string) bool { return p == o || strings.HasSuffix(o, "/") && strings.HasPrefix(p, o) }

// inTheWay names what a checkout of commit would take from the checkout, in which
// Darkpanel checked out last: the tracked files that were changed, those that
// somebody staged or committed, and what git does not track where the commit has
// a file, or where one of back is to go afterwards.
func (st stackCtx) inTheWay(ctx context.Context, commit, last string, back ...string) ([]string, error) {
	if holds, err := st.holdsFiles(); err != nil || !holds {
		return nil, err
	}
	var failed error
	at := func(p string) string {
		o, err := st.occupant(p)
		if failed == nil {
			failed = err
		}
		return o
	}
	unlisted := func(err error) error {
		return errcode.Wrap(errcode.Unavailable, err, fmt.Sprintf("what is in the checkout of stack %s could not be compared with commit %s: %s", st.name, short(commit), err))
	}
	staged, err := st.staged(ctx, last)
	if err != nil {
		return nil, unlisted(err)
	}
	// places are what stands where the commit has a file that git does not
	// track, or where something goes back, and dropped the tracked files that the
	// commit lacks.
	places, dropped, lost := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range back {
		if o := at(strings.TrimSuffix(p, "/")); o != "" {
			places[o] = true
		}
	}
	err = st.indexAgainst(ctx, commit, func(e indexEntry, p string) {
		if e.status == "A" {
			dropped[p] = true
		}
		if staged[p] && e.old != e.new {
			if o := at(p); o == p || o != "" && !dropped[p] {
				lost[o] = true
			}
		}
		if e.status == "D" || e.status == "T" {
			if o := at(p); o != "" && (e.oldMode != gitlink || o != p+"/") {
				places[o] = true
			}
		}
	})
	if err != nil {
		return nil, unlisted(err)
	}
	err = st.strays(ctx, func(p string, tracked bool) {
		if tracked {
			// Where the commit has nothing, git deletes the file, and leaves
			// alone what took its place.
			if o := at(p); o == p || o != "" && !dropped[p] {
				lost[o] = true
			}
			return
		}
		for o := range places {
			if covers(o, p) || covers(p, o) {
				lost[o] = true
			}
		}
	})
	if err = cmp.Or(err, failed); err != nil {
		return nil, unlisted(err)
	}
	return outermost(lost), nil
}

// outermost is paths in order, without those that lie in another one.
func outermost(paths map[string]bool) []string {
	var out []string
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if len(out) == 0 || !covers(out[len(out)-1], p) {
			out = append(out, p)
		}
	}
	return out
}

// setAside moves what a checkout of commit would take from the checkout, in which
// Darkpanel checked out last, to the directory name of replacedDir. A failure has
// moved nothing. The list is there also when nothing was in the way.
func (st stackCtx) setAside(ctx context.Context, commit, last, name string) error {
	paths, err := st.inTheWay(ctx, commit, last)
	if err != nil {
		return core.Definite(err)
	}
	return st.moveAside(paths, name, commit)
}

// moveAside moves paths from the checkout to the directory name of
// replacedDir, or to one with a number after it when that is taken: all of
// them, or none. The list names commit, for which they make way.
func (st stackCtx) moveAside(paths []string, name, commit string) error {
	if len(paths) == 0 && commit == "" {
		return nil
	}
	dir := name
	for n := 2; ; n++ {
		_, err := st.tree.Stat(st.inReplaced(dir + listSuffix))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return core.Definite(fmt.Errorf("stacks: look for %s: %w", st.inReplaced(dir), err))
		}
		dir = name + "-" + strconv.Itoa(n)
	}
	err := st.tree.MkdirAll(st.inReplaced(dir), 0o700)
	if err == nil {
		err = st.tree.WriteFile(st.inReplaced(dir+listSuffix), listText(commit, paths), 0o600)
	}
	if err != nil {
		st.tidy(dir, nil)
		return core.Definite(errcode.New(errcode.Unavailable, fmt.Sprintf("the checkout of stack %s was left as it is, since %s cannot be written: %s",
			st.name, st.replacedPath(""), plainError(err))))
	}
	for i, p := range paths {
		err := st.move(st.inRepo(p), st.inReplaced(dir+"/"+p))
		if err == nil {
			continue
		}
		why := fmt.Sprintf("%s in the checkout of stack %s could not be moved to %s: %s", plainName(p), st.name, st.replacedPath(""), plainError(err))
		for _, q := range slices.Backward(paths[:i]) {
			if err := st.move(st.inReplaced(dir+"/"+q), st.inRepo(q)); err != nil {
				return errcode.New(errcode.Unavailable, fmt.Sprintf("%s; %s was moved there and could not be moved back: %s", why, plainName(q), plainError(err)))
			}
		}
		st.tidy(dir, paths)
		return core.Definite(errcode.New(errcode.Unavailable, why))
	}
	return nil
}

// listText is a list as readList reads it.
func listText(commit string, paths []string) []byte {
	var list strings.Builder
	if commit != "" {
		list.WriteString(commit + "\n")
	}
	for _, p := range paths {
		list.WriteString(strconv.Quote(p) + "\n")
	}
	return []byte(list.String())
}

// ended marks the list name of a deploy as that of one that has got to its end.
func (st stackCtx) ended(name string) error {
	st.tidy(name, nil)
	commit, paths, _, err := st.readList(name)
	if err != nil || commit == "" {
		return err
	}
	if err := st.tree.WriteFile(st.inReplaced(name+listSuffix), listText("", paths), 0o600); err != nil {
		return fmt.Errorf("stacks: write what was moved from the checkout of %s: %w", st.name, err)
	}
	return nil
}

// move moves a path of the stack's tree. The directories above to are made as
// git makes them.
func (st stackCtx) move(from, to string) error {
	from, to = strings.TrimSuffix(from, "/"), strings.TrimSuffix(to, "/")
	if err := st.tree.MkdirAll(path.Dir(to), 0o755); err != nil {
		return err
	}
	return st.tree.Rename(from, to)
}

// tidy removes the directory dir of replacedDir, which paths have left, with
// its list. Only what is empty goes, and nothing of what was moved is looked
// into: a database can need its empty directories.
func (st stackCtx) tidy(dir string, paths []string) {
	for _, p := range paths {
		for up := path.Dir(strings.TrimSuffix(p, "/")); up != "."; up = path.Dir(up) {
			_ = st.tree.Remove(st.inReplaced(dir + "/" + up))
		}
	}
	if st.tree.Remove(st.inReplaced(dir)) == nil {
		_ = st.tree.Remove(st.inReplaced(dir + listSuffix))
		_ = st.tree.Remove(st.name + "/" + replacedDir)
	}
}

// bringBack moves those of paths that the directory from of replacedDir holds to
// their places in the checkout, once the commit they were moved for is no longer
// checked out. What stands there is git's.
func (st stackCtx) bringBack(paths []string, from string) error {
	for _, p := range st.inDir(from, paths) {
		o, err := st.occupant(strings.TrimSuffix(p, "/"))
		if err == nil && o != "" {
			err = st.tree.RemoveAll(strings.TrimSuffix(st.inRepo(o), "/"))
		}
		if err == nil {
			err = st.move(st.inReplaced(from+"/"+p), st.inRepo(p))
		}
		if err != nil {
			return errcode.New(errcode.Unavailable, fmt.Sprintf("%s was not moved back to the checkout of stack %s and is still in %s: %s",
				plainName(p), st.name, st.replacedPath(from), plainError(err)))
		}
	}
	return nil
}

// goBack checks commit out again in the place of to, which a deploy checked out,
// with what the checkout held of others by then: what the deploy moved to the
// directory back. What was written since goes to the directory name. broken says
// that the deploy's checkout failed half way, so that git is what wrote since. When
// the checkout fails, what the deploy moved goes back all the same, since that
// takes neither git nor room, and the list stays for another try.
func (st stackCtx) goBack(ctx context.Context, commit, to, back, name string, broken bool) error {
	began, paths, begun, err := st.readList(back)
	if err != nil {
		return err
	}
	to = cmp.Or(began, to)
	// What is on the list of a deploy that has not ended, and is not there, stands
	// in the checkout as it was: the deploy did not come to move it, or an earlier
	// try has moved it back.
	for _, p := range paths {
		if began == "" || len(st.inDir(back, []string{p})) > 0 {
			continue
		}
		if o, err := st.occupant(strings.TrimSuffix(p, "/")); err != nil || o != p {
			continue
		}
		if err := st.move(st.inRepo(p), st.inReplaced(back+"/"+p)); err != nil {
			return errcode.New(errcode.Unavailable, fmt.Sprintf("%s in the checkout of stack %s could not be moved to %s: %s",
				plainName(p), st.name, st.replacedPath(back), plainError(err)))
		}
	}
	head, err := st.ours(ctx, to, commit)
	if err != nil {
		return err
	}
	// An earlier try may have checked the commit out, and its containers may
	// run and write since. With the list there, a checkout may have been cut off.
	away := head != commit || begun
	if away && !broken {
		lost, err := st.inTheWay(ctx, commit, head, paths...)
		if err != nil {
			return core.Definite(err)
		}
		if err := st.moveAside(lost, name, ""); err != nil {
			return err
		}
	}
	var failed error
	if away || broken {
		failed = checkout(ctx, st, commit)
	}
	if err := cmp.Or(failed, st.bringBack(paths, back)); err != nil {
		return err
	}
	st.tidy(back, paths)
	return nil
}

// replacedPath is the directory name of replacedDir as the host has it.
func (st stackCtx) replacedPath(name string) string {
	return path.Join(path.Dir(st.dir), replacedDir, name)
}

// inDir are those of paths that the directory name of replacedDir holds.
func (st stackCtx) inDir(name string, paths []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		_, err := st.tree.Stat(strings.TrimSuffix(st.inReplaced(name+"/"+p), "/"))
		return errors.Is(err, fs.ErrNotExist)
	})
}

// replaced is the directory name of replacedDir, "" when it holds nothing that
// was moved.
func (st stackCtx) replaced(name string) string {
	if _, paths, _, err := st.readList(name); err != nil || len(st.inDir(name, paths)) == 0 {
		return ""
	}
	return st.replacedPath(name)
}

// replacedNote is what an error adds when something was moved to the directory
// name of replacedDir.
func (st stackCtx) replacedNote(name string) string {
	if dir := st.replaced(name); dir != "" {
		return "; what made way in the checkout is in " + dir
	}
	return ""
}

func plainError(err error) string { return strings.TrimPrefix(err.Error(), "platform: ") }

// plainName is path p as a plan or an error shows it: a container names its
// files as it likes.
func plainName(p string) string {
	if !utf8.ValidString(p) || strings.ContainsFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) {
		p = strconv.Quote(p)
	}
	return cut(p)
}

func plainNames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = plainName(p)
	}
	return out
}

// written says what is in the checkout that the repository has not and that would
// be lost with it, "" when there is nothing. When git cannot tell, it says that.
func (st stackCtx) written(ctx context.Context, q querier) string {
	if holds, err := st.holdsFiles(); err == nil && !holds {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	var names []string
	more := 0
	name := func(p string, tracked bool) {
		if tracked {
			o, err := st.occupant(p)
			if err == nil && o == "" {
				return // A tracked file that is gone holds nothing.
			}
			p = cmp.Or(o, p)
		}
		switch name := plainName(p); {
		case slices.Contains(names, name):
		case len(names) < maxNamed:
			names = append(names, name)
		default:
			more++
		}
	}
	last, _, err := st.lastCheckout(ctx, q)
	var staged map[string]bool
	if err == nil {
		staged, err = st.staged(ctx, last)
	}
	for _, p := range slices.Sorted(maps.Keys(staged)) {
		name(p, true)
	}
	if err == nil {
		err = st.strays(ctx, name)
	}
	switch {
	case ctx.Err() != nil:
		return "git did not tell within " + lookTimeout.String() + " whether it has all of it"
	case err != nil:
		return "git cannot tell whether it has all of it (" + err.Error() + ")"
	case len(names) == 0:
		return ""
	case more > 0:
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	return "a container or somebody on the host wrote in it: " + strings.Join(names, ", ")
}

// holdsFiles reports whether the checkout holds anything beside git's own
// directory.
func (st stackCtx) holdsFiles() (bool, error) {
	entries, err := st.tree.ReadDir(st.name + "/" + repoDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("stacks: read the checkout of %s: %w", st.name, err)
	}
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() != ".git" }), nil
}
