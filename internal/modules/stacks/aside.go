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
	// file beside it, the list of what is in it.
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

// inTheWay names what a checkout of commit would take from the checkout: the
// tracked files that were changed, and what git does not track where the
// commit has a file.
func (st stackCtx) inTheWay(ctx context.Context, commit string) ([]string, error) {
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
	// places are what stands where the commit has a file that git does not
	// track, and dropped the tracked files that it lacks.
	places, dropped := map[string]bool{}, map[string]bool{}
	entry := ""
	err := st.gitEach(ctx, func(field string) {
		if entry == "" {
			entry = field // :<mode in the commit> <tracked mode> <object> <object> <status>
			return
		}
		mode, status := strings.TrimPrefix(entry, ":"), entry[len(entry)-1]
		mode, _, _ = strings.Cut(mode, " ")
		entry = ""
		if status == 'A' {
			dropped[field] = true
		} else if o := at(field); o != "" && (mode != gitlink || o != field+"/") {
			places[o] = true
		}
	}, "diff-index", "--cached", "--no-renames", "--diff-filter=ADT", "-z", commit)
	unlisted := func(err error) error {
		return errcode.Wrap(errcode.Unavailable, err, fmt.Sprintf("what is in the checkout of stack %s could not be compared with commit %s: %s", st.name, short(commit), err))
	}
	if err != nil {
		return nil, unlisted(err)
	}
	lost := map[string]bool{}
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

// setAside moves what a checkout of commit would take from the checkout to the
// directory name of replacedDir. A failure has moved nothing.
func (st stackCtx) setAside(ctx context.Context, commit, name string) error {
	paths, err := st.inTheWay(ctx, commit)
	if err != nil {
		return core.Definite(err)
	}
	return st.moveAside(paths, name)
}

// moveAside moves paths from the checkout to the directory name of
// replacedDir, or to one with a number after it when that is taken: all of
// them, or none.
func (st stackCtx) moveAside(paths []string, name string) error {
	if len(paths) == 0 {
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
	var list strings.Builder
	for _, p := range paths {
		list.WriteString(strconv.Quote(p) + "\n")
	}
	err := st.tree.MkdirAll(st.inReplaced(dir), 0o700)
	if err == nil {
		err = st.tree.WriteFile(st.inReplaced(dir+listSuffix), []byte(list.String()), 0o600)
	}
	for i, p := range paths {
		if err == nil {
			err = st.move(st.inRepo(p), st.inReplaced(dir+"/"+p))
		}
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

// bringBack moves what the directory from of replacedDir holds to its places
// in the checkout, after the commit it was moved for is no longer checked out.
// What stands there and is not git's is moved to the directory name; broken
// says that all of it is git's.
func (st stackCtx) bringBack(ctx context.Context, from, name string, broken bool) error {
	list, err := st.tree.ReadFile(st.inReplaced(from + listSuffix))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stacks: read what was moved from the checkout of %s: %w", st.name, err)
	}
	var paths []string
	places, theirs := map[string]string{}, map[string]bool{}
	for line := range strings.Lines(string(list)) {
		p, err := strconv.Unquote(strings.TrimSuffix(line, "\n"))
		if err != nil {
			return fmt.Errorf("stacks: read what was moved from the checkout of %s: %w", st.name, err)
		}
		paths = append(paths, p)
		// One that an earlier try moved back is not there any more.
		if _, err := st.tree.Stat(strings.TrimSuffix(st.inReplaced(from+"/"+p), "/")); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if places[p], err = st.occupant(strings.TrimSuffix(p, "/")); err != nil {
			return fmt.Errorf("stacks: look for %s in the checkout of %s: %w", p, st.name, err)
		}
	}
	if !broken {
		if err := st.strays(ctx, func(p string, _ bool) {
			for _, o := range places {
				if o != "" && (covers(o, p) || covers(p, o)) {
					theirs[o] = true
				}
			}
		}); err != nil {
			return err
		}
	}
	if err := st.moveAside(outermost(theirs), name); err != nil {
		return err
	}
	for _, p := range slices.Sorted(maps.Keys(places)) {
		if o := places[p]; o != "" && !theirs[o] {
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
	st.tidy(from, paths)
	return nil
}

// goBack checks commit out again in the place of the one a deploy checked out,
// with what the checkout held of others by then: what the deploy moved to the
// directory back. What was written since goes to the directory name. broken says
// that the deploy's checkout failed half way, so that git is what wrote since.
func (st stackCtx) goBack(ctx context.Context, commit, back, name string, broken bool) error {
	out, err := gitRun(ctx, st, "-C", st.dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	// An earlier try may have checked the commit out, and its containers may
	// run and write since.
	away := strings.TrimSpace(string(out)) != commit
	if away && !broken {
		if err := st.setAside(ctx, commit, name); err != nil {
			return err
		}
	}
	if away || broken {
		if err := checkout(ctx, st, commit); err != nil {
			return err
		}
	}
	return st.bringBack(ctx, back, name, broken)
}

// replacedPath is the directory name of replacedDir as the host has it.
func (st stackCtx) replacedPath(name string) string {
	return path.Join(path.Dir(st.dir), replacedDir, name)
}

// replaced is the directory name of replacedDir, "" when nothing was moved
// there.
func (st stackCtx) replaced(name string) string {
	if _, err := st.tree.Stat(st.inReplaced(name + listSuffix)); err != nil {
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

// written says what is in the checkout that git has not and that would be lost
// with it, "" when there is nothing. When git cannot tell, it says that.
func (st stackCtx) written(ctx context.Context) string {
	if holds, err := st.holdsFiles(); err == nil && !holds {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	var names []string
	more := 0
	err := st.strays(ctx, func(p string, tracked bool) {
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
	})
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
