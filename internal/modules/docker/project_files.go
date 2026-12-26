package docker

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// imageLabel is where Compose writes the ID of the image that it made a container
// from. No image can hold its own ID.
const imageLabel = "com.docker.compose.image"

// replaceLabel is what Compose writes on a container that it made in the place of
// another one of the service.
const replaceLabel = "com.docker.compose.replace"

// projectPaths are the directory and files that a project was started with.
type projectPaths struct {
	Directory string   `json:"directory"`
	Files     []string `json:"files"`
	EnvFiles  []string `json:"envFiles"`
}

func (p projectRow) paths() projectPaths { return projectPaths{p.Directory, p.Files, p.EnvFiles} }

func (p projectPaths) equal(o projectPaths) bool {
	return p.sameFiles(o) && slices.Equal(p.EnvFiles, o.EnvFiles)
}

func (p projectPaths) sameFiles(o projectPaths) bool {
	return p.Directory == o.Directory && slices.Equal(p.Files, o.Files)
}

// named reports whether the labels that p was read from name a directory and files.
// Of a file that Compose read from its stdin they have "-".
func (p projectPaths) named() bool {
	return filepath.IsAbs(p.Directory) && len(p.Files) > 0 && !slices.ContainsFunc(p.Files, func(f string) bool { return !filepath.IsAbs(f) })
}

// has reports whether p has every file of o.
func (p projectPaths) has(o projectPaths) bool {
	return !slices.ContainsFunc(o.Files, func(f string) bool { return !slices.Contains(p.Files, f) })
}

// beside reports whether p are other files in the directory of o: each has one that
// the other lacks. An override that came or went alone is none.
func (p projectPaths) beside(o projectPaths) bool {
	return p.named() && p.Directory == o.Directory && !p.has(o) && !o.has(p)
}

// byDefault is 2 when p has nothing but what docker compose reads when it is given no
// file, 1 when it has one of those first, and 0 for any other.
func (p projectPaths) byDefault() int {
	among := func(i int, names []string) bool {
		return i < len(p.Files) && filepath.Dir(p.Files[i]) == p.Directory && slices.Contains(names, filepath.Base(p.Files[i]))
	}
	switch {
	case !among(0, defaults):
		return 0
	case len(p.Files) == 1 || len(p.Files) == 2 && among(1, overrides):
		return 2
	}
	return 1
}

func (p projectPaths) String() string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, "directory "+p.Directory+", "+strings.Join(slices.Concat(p.Files, p.EnvFiles), ", "))
}

// in is p with dir for its directory.
func (p projectPaths) in(dir string) projectPaths {
	from := func(paths []string) []string {
		out := slices.Clone(paths)
		for i := range out {
			if rest, ok := strings.CutPrefix(out[i], p.Directory+"/"); ok {
				out[i] = filepath.Join(dir, rest)
			}
		}
		return out
	}
	return projectPaths{dir, from(p.Files), from(p.EnvFiles)}
}

func labelPaths(labels map[string]string) projectPaths {
	return projectPaths{labels[projectLabelDir], projectSplit(labels[projectLabelFiles]), projectSplit(labels[projectLabelEnvFiles])}
}

// recordProjects records the project of each of the containers cs, with the
// directory and files that it was started with last. It never deletes a row, and a
// project without a container keeps what it had.
func (k dk) recordProjects(ctx context.Context, db *store.DB, now time.Time, cs []dockerapi.ContainerSummary) error {
	rows, err := listProjects(ctx, db)
	if err != nil {
		return err
	}
	known := map[string]projectRow{}
	for _, row := range rows {
		known[row.Name] = row
	}
	of := map[string][]dockerapi.ContainerSummary{}
	for _, c := range cs {
		if name := c.Labels[projectLabelName]; name != "" {
			of[name] = append(of[name], c)
		}
	}
	type change struct {
		row, was projectRow
		found    bool
	}
	var changes []change
	for _, name := range slices.Sorted(maps.Keys(of)) {
		was, found := known[name]
		row, err := k.startedWith(ctx, was, found, of[name])
		if err != nil {
			return err
		}
		if row.Name = name; !found || row.Made != was.Made || !row.paths().equal(was.paths()) {
			changes = append(changes, change{row, was, found})
		}
	}
	if len(changes) == 0 {
		return nil
	}
	err = db.Write(ctx, func(tx *sql.Tx) error {
		for _, c := range changes {
			files, err := projectJSON(c.row.Files)
			if err != nil {
				return err
			}
			envFiles, err := projectJSON(c.row.EnvFiles)
			if err != nil {
				return err
			}
			run, err := c.row.run()
			if err != nil {
				return err
			}
			if !c.found {
				if _, err := tx.ExecContext(ctx,
					"INSERT OR IGNORE INTO docker_projects (name, directory, files_json, env_files_json, profiles_json, run_hash, first_seen) VALUES (?, ?, ?, ?, '[]', ?, ?)",
					c.row.Name, c.row.Directory, files, envFiles, run, now.UTC().Format(projectTimeFormat)); err != nil {
					return err
				}
				continue
			}
			ran, err := c.was.run()
			if err != nil {
				return err
			}
			// A run that was recorded meanwhile stands: the next look finds the same.
			if _, err := tx.ExecContext(ctx,
				"UPDATE docker_projects SET directory = ?, files_json = ?, env_files_json = ?, run_hash = ? WHERE name = ? AND run_hash = ?",
				c.row.Directory, files, envFiles, run, c.row.Name, ran); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("docker: record projects: %w", err)
	}
	return nil
}

// startedWith is the row was of a project, which is found or new, with the
// directory and files of the container of cs that Compose made last. One that was
// made before the container that the row was read from tells nothing: with an
// override that changes one service, the others keep the labels they had.
func (k dk) startedWith(ctx context.Context, was projectRow, found bool, cs []dockerapi.ContainerSummary) (projectRow, error) {
	row := was
	if found {
		// The modules that own these write their files.
		if strings.HasPrefix(cs[0].Labels[projectLabelName], "darkpanel") ||
			projectOwner(was.Directory) != "" && (!filesGone(k.d.lstat, was) || slices.ContainsFunc(cs, inStacks)) {
			return row, nil
		}
		cs = slices.DeleteFunc(slices.Clone(cs), inStacks)
	}
	// Docker lists the last one first, also of those made in one second.
	cs = slices.SortedStableFunc(slices.Values(cs), func(a, b dockerapi.ContainerSummary) int {
		return cmp.Or(cmp.Compare(oneOff(a), oneOff(b)), cmp.Compare(b.Created, a.Created))
	})
	var named []projectPaths
	if found {
		named = append(named, was.paths())
	}
	for _, c := range cs {
		if p := labelPaths(c.Labels); p.named() && (!found || oneOff(c) == 0) {
			named = append(named, p)
		}
	}
	differ := slices.ContainsFunc(named, func(p projectPaths) bool { return !p.equal(named[0]) })
	if found && !differ {
		return row, nil
	}
	for _, c := range cs {
		if replacement(c, cs) || found && !k.leads(c, was, cs) || !found && job(c, cs) {
			continue
		}
		p, ok, err := k.pathsByCompose(ctx, c)
		if err != nil {
			return row, err
		}
		if !ok {
			continue
		}
		if differ {
			row.Made = c.Created
		}
		if found && k.real(p).equal(was.paths()) {
			return row, nil
		}
		// No action runs a path with a symlink, and the recorded one is as good.
		if found && k.real(p).Directory == was.Directory {
			p = p.in(was.Directory)
		}
		row.Directory, row.Files, row.EnvFiles = p.Directory, p.Files, p.EnvFiles
		switch {
		case was.RunHash == "":
		case was.Ran == nil:
			ran := was.paths()
			row.Ran = &ran
		case was.Ran.equal(p):
			row.Ran = nil
		}
		return row, nil
	}
	if !found {
		row.Files, row.EnvFiles = []string{}, []string{}
	}
	return row, nil
}

func inStacks(c dockerapi.ContainerSummary) bool {
	return projectOwner(c.Labels[projectLabelDir]) == ownerStacks
}

// oneOff is 1 for a container of docker compose run and 0 for any other.
func oneOff(c dockerapi.ContainerSummary) int {
	if isOneOff(c.Labels) {
		return 1
	}
	return 0
}

// replacement reports whether an up that was cut off had only made c, to replace
// one of cs that runs: both have one number.
func replacement(c dockerapi.ContainerSummary, cs []dockerapi.ContainerSummary) bool {
	return c.State == "created" && slices.ContainsFunc(cs, func(o dockerapi.ContainerSummary) bool {
		return o.State == "running" && o.Labels[serviceLabel] == c.Labels[serviceLabel] && o.Labels[update.NumberLabel] == c.Labels[update.NumberLabel]
	})
}

// leads reports whether the directory and files of c, one of the containers cs, may
// take the place of those of was. A job with a file of its own has the project's name
// too, also when that is given after the project's files, and an up of these would run
// the job again and leave the project, or make it anew without its override. So other
// files in the same directory have to be those that Compose reads by itself, or of a
// container of a recorded service: one that took the place of another, one made with
// more files than the recorded, or one beside which every recorded service that these
// files have too has a container of theirs.
func (k dk) leads(c dockerapi.ContainerSummary, was projectRow, cs []dockerapi.ContainerSummary) bool {
	its, had := k.real(labelPaths(c.Labels)), k.real(was.paths())
	switch {
	case oneOff(c) == 1 || c.Created < was.Made:
		return false
	case its.in(had.Directory).sameFiles(had):
		return true
	}
	// No up can read those that are gone.
	had.Files = slices.DeleteFunc(had.Files, func(path string) bool {
		_, err := k.d.lstat(path)
		return errors.Is(err, fs.ErrNotExist)
	})
	if its.Directory != had.Directory || len(had.Files) == 0 {
		return !job(c, cs)
	}
	services, told := k.declared(had)
	switch more := !its.beside(had); {
	case had.has(its), more && its.byDefault() == 2:
		return true
	case more:
		return !told || services[c.Labels[serviceLabel]]
	case ended(c):
		return false
	case its.byDefault() > had.byDefault():
		return true
	case c.Labels[replaceLabel] != "" && (!told || services[c.Labels[serviceLabel]]):
		return true
	case !told:
		return false
	}
	theirs, told := k.declared(its)
	maps.DeleteFunc(services, func(name string, _ bool) bool { return !theirs[name] })
	if !told || len(services) == 0 {
		return false
	}
	for _, o := range cs {
		if oneOff(o) == 0 && k.real(labelPaths(o.Labels)).sameFiles(its) {
			delete(services, o.Labels[serviceLabel])
		}
	}
	return len(services) == 0
}

// declared are the services of the files of p, not ok when these do not tell.
func (k dk) declared(p projectPaths) (map[string]bool, bool) {
	files, all := k.composeFiles(strings.Join(p.Files, ","))
	services, ok := compose.Declared(files...)
	return services, ok && all
}

// job is leads for a project that is not recorded, or whose recorded files are gone or
// in another directory: whether c is more likely such a job than one of cs with other
// files in its directory. It never holds for each of two.
func job(c dockerapi.ContainerSummary, cs []dockerapi.ContainerSummary) bool {
	its := labelPaths(c.Labels)
	return c.Labels[replaceLabel] == "" && slices.ContainsFunc(cs, func(o dockerapi.ContainerSummary) bool {
		p := labelPaths(o.Labels)
		if oneOff(o) == 1 || !p.beside(its) {
			return false
		}
		if p.byDefault() != its.byDefault() {
			return p.byDefault() > its.byDefault()
		}
		return ended(c) && !ended(o)
	})
}

func ended(c dockerapi.ContainerSummary) bool { return c.State == "exited" || c.State == "dead" }

// pathsByCompose are the directory and files that Compose wrote on c. An image can
// carry these labels too, and Docker gives them to a container that somebody runs
// from it: ok is false then, or whoever made the image would choose what an admin's
// next up runs as root. When Docker no longer has the image, only its ID beside them
// tells that they are Compose's.
func (k dk) pathsByCompose(ctx context.Context, c dockerapi.ContainerSummary) (p projectPaths, ok bool, err error) {
	if p = labelPaths(c.Labels); !p.named() {
		return p, false, nil
	}
	itsID := c.Labels[imageLabel] != "" && c.Labels[imageLabel] == c.ImageID
	img, err := k.d.docker.InspectImage(ctx, c.ImageID)
	switch {
	case dockerapi.IsNotFound(err):
		return p, itsID, nil
	case unreadable(err):
		return p, false, nil
	case err != nil:
		return p, false, engineError("image", c.ImageID, err)
	case img.Config == nil:
		return p, true, nil
	}
	its := img.Config.Labels
	// Compose writes this one only for a project that was started with --env-file.
	if c.Labels[projectLabelEnvFiles] == its[projectLabelEnvFiles] {
		p.EnvFiles = []string{}
	}
	theImages := c.Labels[projectLabelDir] == its[projectLabelDir] && c.Labels[projectLabelFiles] == its[projectLabelFiles]
	return p, !theImages || itsID, nil
}

// real is p with the paths that its symlinks lead to: Compose names the directory as
// the shell has it, and Darkpanel runs no path with one.
func (k dk) real(p projectPaths) projectPaths {
	at := func(path string) string {
		if to, err := k.d.resolve(path); err == nil {
			return to
		}
		return path
	}
	all := func(paths []string) []string {
		out := slices.Clone(paths)
		for i := range out {
			out[i] = at(out[i])
		}
		return out
	}
	return projectPaths{at(p.Directory), all(p.Files), all(p.EnvFiles)}
}

// findProject is loadProject for an action on project name, as its containers have
// it now.
func (k dk) findProject(ctx context.Context, env core.Env, name string) (projectRow, bool, error) {
	containers, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return projectRow{}, false, engineError("containers", "", err)
	}
	if err := k.recordProjects(ctx, env.DB, env.Clock.Now(), containers); err != nil {
		return projectRow{}, false, err
	}
	return loadProject(ctx, env.DB, name)
}

// docker compose that is given no file reads one of defaults in its directory, and
// beside it the first of overrides that is there.
var (
	defaults  = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"}
	overrides = []string{"compose.override.yml", "compose.override.yaml", "docker-compose.override.yml", "docker-compose.override.yaml"}
)

// pathNotes say where the directory and files of p are not all there is to it: the
// last up by Darkpanel had others, a container of the project in cs was made with
// others, or there is an override file that p does not have.
func (k dk) pathNotes(ctx context.Context, p projectRow, cs []dockerapi.ContainerSummary) ([]core.DiffLine, error) {
	var lines []core.DiffLine
	if p.Ran != nil {
		lines = append(lines, core.DiffLine{Op: "-", Text: "the last up by Darkpanel used others: " + p.Ran.String() +
			"; the project was started with the directory and files above since"})
	}
	others, more := map[string][]string{}, map[string]bool{}
	for _, c := range cs {
		o := labelPaths(c.Labels)
		if c.Labels[projectLabelName] != p.Name || o.sameFiles(p.paths()) {
			continue
		}
		if o.Directory != "" && len(o.Files) > 0 && !o.named() {
			lines = append(lines, core.DiffLine{Op: " ", Text: "container " + projectContainerName(c.Names) +
				" was made from a file that Darkpanel cannot read again, such as the standard input of docker compose -f -"})
			continue
		}
		if o, ok, err := k.pathsByCompose(ctx, c); err != nil {
			return nil, err
		} else if at := k.real(o); ok && !at.sameFiles(p.paths()) {
			o.EnvFiles = nil
			others[o.String()] = append(others[o.String()], projectContainerName(c.Names))
			more[o.String()] = len(at.Files) > len(p.Files) && !slices.ContainsFunc(p.Files, func(f string) bool { return !slices.Contains(at.Files, f) })
		}
	}
	for _, o := range slices.Sorted(maps.Keys(others)) {
		slices.Sort(others[o])
		line := core.DiffLine{Op: " ", Text: "made with other files than these: container " + strings.Join(others[o], ", ") + " (" + o + ")"}
		if more[o] {
			line.Op, line.Text = "-", line.Text+"; to keep what the additional ones give, run docker compose up -d --force-recreate with all of them on the host first"
		}
		lines = append(lines, line)
	}
	if len(p.Files) == 1 && p.paths().byDefault() > 0 {
		for _, name := range overrides {
			path := filepath.Join(p.Directory, name)
			if _, err := k.d.lstat(path); err == nil {
				lines = append(lines, core.DiffLine{Op: "-", Text: path + " is not used here; docker compose up -d in that directory reads it, " +
					"and Darkpanel does too once a container was made with it"})
				break
			}
		}
	}
	return lines, nil
}
