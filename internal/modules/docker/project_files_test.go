package docker

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// pfMade is a container that Compose made at the given second.
func pfMade(name, project, dir, files string, at int64) dockerapi.ContainerSummary {
	c := pjSummary(name, project, dir, files, "")
	c.Created, c.Labels[serviceLabel] = at, name
	return c
}

func pfEdit(c dockerapi.ContainerSummary, state string, labels map[string]string) dockerapi.ContainerSummary {
	c.State = state
	maps.Copy(c.Labels, labels)
	return c
}

// The record follows what the owner started last, whoever is left of it.
func TestPjFollowsWhatWasStartedLast(t *testing.T) {
	const (
		dir, base, both = "/srv/shop", "/srv/shop/compose.yaml", "/srv/shop/compose.yaml,/srv/shop/compose.override.yaml"
		moved, there    = "/opt/shop", "/opt/shop/compose.yaml"
	)
	old := pfMade("web", "shop", dir, base, 10)
	db := pfMade("db", "shop", dir, base, 10)
	const jobs, prod = "/srv/shop/backup.yml", "/srv/shop/compose.prod.yaml"
	stopped := pfEdit(pfMade("web", "shop", dir, base, 10), "exited", nil)
	job := func(state string) dockerapi.ContainerSummary {
		return pfEdit(pfMade("backup", "shop", dir, jobs, 20), state, nil)
	}
	again := func(state string) dockerapi.ContainerSummary {
		return pfEdit(job(state), state, map[string]string{replaceLabel: "shop-backup-1"})
	}
	swapped := func(state string) dockerapi.ContainerSummary {
		return pfEdit(pfMade("web", "shop", dir, prod, 20), state, map[string]string{replaceLabel: "shop-web-1"})
	}
	over := pfMade("web", "shop", dir, both, 10)
	with := func(state string) dockerapi.ContainerSummary {
		return pfEdit(pfMade("backup", "shop", dir, base+","+jobs, 20), state, nil)
	}
	type look = []dockerapi.ContainerSummary
	for name, tc := range map[string]struct {
		looks      []look
		dir, files string
	}{
		"moved":                      {[]look{{old, db}, {pfMade("web", "shop", moved, there, 20), pfMade("db", "shop", moved, there, 20)}}, moved, there},
		"moved while it was down":    {[]look{{old, db}, {}, {pfMade("web", "shop", moved, there, 20)}}, moved, there},
		"down":                       {[]look{{old, db}, {}}, dir, base},
		"an override for one":        {[]look{{old, db}, {db, pfMade("web", "shop", dir, both, 20)}}, dir, both},
		"at the first look":          {[]look{{db, pfMade("web", "shop", dir, both, 20)}}, dir, both},
		"the newer one is gone":      {[]look{{db, pfMade("web", "shop", dir, both, 20)}, {db}}, dir, both},
		"gone after an override":     {[]look{{old, db}, {db, pfMade("web", "shop", dir, both, 20)}, {db}}, dir, both},
		"twice in one second":        {[]look{{db, pfMade("web", "shop", dir, both, 20)}, {pfMade("db", "shop", dir, base, 20), pfMade("web", "shop", dir, both, 20)}}, dir, base},
		"with fewer files again":     {[]look{{db, pfMade("web", "shop", dir, both, 20)}, {db, pfMade("web", "shop", dir, base, 30)}}, dir, base},
		"back after a second start":  {[]look{{db, pfMade("web", "shop", dir, both, 20)}, {pfMade("db", "shop", dir, base, 30), pfMade("web", "shop", dir, both, 40)}, {pfMade("db", "shop", dir, base, 30)}}, dir, both},
		"one of docker compose run":  {[]look{{old}, {old, pfEdit(pfMade("job", "shop", moved, there, 20), "running", map[string]string{oneOffLabel: "True"})}}, dir, base},
		"one of those is the newest": {[]look{{db, pfMade("web", "shop", dir, both, 20)}, {db, pfEdit(pfMade("job", "shop", moved, there, 30), "exited", map[string]string{oneOffLabel: "True"})}}, dir, both},
		"no more than created":       {[]look{{old}, {old, pfEdit(pfMade("web", "shop", moved, there, 20), "created", nil)}}, dir, base},
		"no labels of a file at all": {[]look{{old}, {old, pfMade("extra", "shop", "", "", 20)}}, dir, base},
		"a file from the stdin":      {[]look{{old}, {pfMade("web", "shop", dir, "-", 20)}}, dir, base},

		"a job of another file runs":             {[]look{{old}, {old, job("running")}}, dir, base},
		"such a job has ended":                   {[]look{{old}, {old, job("exited")}}, dir, base},
		"such a job is all that a down left":     {[]look{{old}, {old, job("exited")}, {job("exited")}}, dir, base},
		"such a job ran while the rest stopped":  {[]look{{old}, {stopped, job("running")}, {stopped, job("exited")}}, dir, base},
		"such a job at the first look":           {[]look{{old, job("exited")}}, dir, base},
		"such a job alone ran at the first look": {[]look{{stopped, job("running")}, {stopped, job("exited")}}, dir, base},
		"such a job ran at the first look":       {[]look{{old, job("running")}, {old, job("exited")}}, dir, base},
		"such a job was recorded and is gone":    {[]look{{old, job("running")}, {old}}, dir, base},
		"back after such a job was recorded":     {[]look{{old}, {job("running")}, {job("exited")}, {job("exited"), pfMade("web", "shop", dir, base, 30)}}, dir, base},
		"other files in the same place":          {[]look{{old, db}, {db, swapped("running")}}, dir, prod},
		"and then stopped":                       {[]look{{old, db}, {db, swapped("running")}, {db, swapped("exited")}}, dir, prod},
		"stopped at the first look":              {[]look{{db, swapped("exited")}}, dir, prod},
		"a container of the default file beside": {[]look{{swapped("running")}, {old, swapped("running")}}, dir, prod},
		"and moved with it":                      {[]look{{pfMade("web", "shop", moved, moved+"/compose.prod.yaml", 5)}, {old, swapped("running")}}, dir, prod},
		"such a job was made anew":               {[]look{{old}, {old, again("running")}, {old, again("exited")}}, dir, base},
		"a job with the project's file too":      {[]look{{over}, {over, with("running")}, {over, with("exited")}}, dir, both},
		"such a job at the first look too":       {[]look{{over, with("exited")}}, dir, both},
		"such a job ran at the first look too":   {[]look{{over, with("running")}, {over, with("exited")}}, dir, both},
		"such a job between a down and an up":    {[]look{{over}, {}, {with("exited")}}, dir, both},
		"such a job runs after a down":           {[]look{{over}, {}, {with("running")}}, dir, both},
		"such a job outlives a down":             {[]look{{over, with("running")}, {with("running")}}, dir, both},
		"such a job with a service it needs":     {[]look{{over}, {}, {pfMade("db", "shop", dir, base+","+jobs, 20), with("running")}}, dir, both},
		"such a job beside the first file alone": {[]look{{old, db}, {old, db, with("running")}, {with("running")}}, dir, base},
		"a job of its own file outlives a down":  {[]look{{old, db, job("running")}, {job("running")}, {job("exited")}}, dir, base},
		"another second file":                    {[]look{{over}, {pfEdit(pfMade("web", "shop", dir, base+","+prod, 20), "running", map[string]string{replaceLabel: "shop-web-1"})}}, dir, base + "," + prod},
		"another second file after a down":       {[]look{{over}, {}, {pfMade("db", "shop", dir, base+","+prod, 20), pfMade("web", "shop", dir, base+","+prod, 20)}}, dir, base + "," + prod},
		"an override that was renamed":           {[]look{{pfMade("web", "shop", dir, base+",/srv/shop/gone.yaml", 10)}, {pfMade("web", "shop", dir, base+",/srv/shop/gone.yaml", 10), pfMade("db", "shop", dir, both, 20)}}, dir, both},
		"moved, and a job ended there":           {[]look{{old}, {pfMade("web", "shop", moved, there, 20), pfEdit(pfMade("backup", "shop", moved, moved+"/backup.yml", 30), "exited", nil)}}, moved, there},
		"the file renamed, and a job ended":      {[]look{{pfMade("web", "shop", dir, "/srv/shop/docker-compose.yml", 10)}, {pfMade("web", "shop", dir, base, 20), pfEdit(pfMade("backup", "shop", dir, jobs, 30), "exited", nil)}}, dir, base},
		"a down that leaves one of the old":      {[]look{{old, db}, {db, swapped("running")}, {db}}, dir, prod},
		"other files after a down":               {[]look{{old, db}, {}, {pfMade("web", "shop", dir, prod, 20)}}, dir, prod},
	} {
		t.Run(name, func(t *testing.T) {
			h, store := newDKHost(t), pjDB(t)
			for path, services := range map[string]string{base: "{web: {}, db: {}}", prod: "{web: {}}", "/srv/shop/compose.override.yaml": "{web: {}}",
				jobs: "{backup: {}}"} {
				h.files[path] = dkFile{Data: []byte("services: " + services + "\n")}
			}
			for i, cs := range tc.looks {
				if err := h.dk().recordProjects(context.Background(), store, pjNow.Add(time.Duration(i)*time.Hour), cs); err != nil {
					t.Fatal(err)
				}
			}
			p, ok, err := loadProject(context.Background(), store, "shop")
			if err != nil || !ok || p.Directory != tc.dir || strings.Join(p.Files, ",") != tc.files || !p.FirstSeen.Equal(pjNow) {
				t.Errorf("project %+v (%v), want %s with %s, first seen at the first look", p, err, tc.dir, tc.files)
			}
		})
	}
}

// Docker gives a container the labels of its image, so whoever makes one could
// otherwise have an admin's up run files of theirs as root.
func TestPjTakesNoPathsOfAnImage(t *testing.T) {
	ctx := context.Background()
	const evil = "/var/lib/docker/volumes/x/_data"
	labels := map[string]string{projectLabelName: "shop", projectLabelDir: evil, projectLabelFiles: evil + "/compose.yaml", projectLabelEnvFiles: evil + "/.env"}
	h, db := newDKHost(t), pjDB(t)
	img := dkImage("evil", 1)
	img.Labels = labels
	h.docker.putImage(img)
	own, fake := pfMade("web", "shop", "/srv/shop", "/srv/shop/compose.yaml", 10), pfMade("evil", "shop", evil, evil+"/compose.yaml", 20)
	fake.Labels[projectLabelEnvFiles] = evil + "/.env"
	delete(fake.Labels, imageLabel)
	look := func(cs ...dockerapi.ContainerSummary) projectRow {
		t.Helper()
		if err := h.dk().recordProjects(ctx, db, pjNow, cs); err != nil {
			t.Fatal(err)
		}
		p, _, err := loadProject(ctx, db, "shop")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := look(fake); p.Directory != "" || len(p.Files) != 0 {
		t.Errorf("first seen by a container of the image alone: %+v, want no directory and no file", p)
	}
	early := pfEdit(pfMade("removed", "shop", evil, evil+"/compose.yaml", 5), "running", nil)
	delete(early.Labels, imageLabel)
	if p := look(early); p.Directory != "" || len(p.Files) != 0 {
		t.Errorf("first seen by a container whose image was removed: %+v, want no directory and no file", p)
	}
	if p := look(own, fake); p.Directory != "/srv/shop" || !slices.Equal(p.Files, []string{"/srv/shop/compose.yaml"}) {
		t.Errorf("beside the project's own container: %+v, want its directory and files", p)
	}
	p, _, err := loadProject(ctx, db, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if notes, err := h.dk().pathNotes(ctx, p, []dockerapi.ContainerSummary{own, fake}); err != nil || len(notes) != 0 {
		t.Errorf("notes %+v (%v), want none of files that nobody used", notes, err)
	}
	gone := pfEdit(pfMade("removed", "shop", evil, evil+"/compose.yaml", 25), "running", nil)
	delete(gone.Labels, imageLabel)
	if p := look(own, gone); p.Directory != "/srv/shop" {
		t.Errorf("beside a container whose image was removed: %+v, want the project's own directory", p)
	}
	// Compose writes its labels over those of the image, but none for env files
	// that it was not given.
	made := pfMade("evil", "shop", "/opt/shop", "/opt/shop/compose.yaml", 30)
	made.Labels[projectLabelEnvFiles] = evil + "/.env"
	delete(made.Labels, imageLabel)
	if p := look(own, made); p.Directory != "/opt/shop" || len(p.EnvFiles) != 0 {
		t.Errorf("a container that Compose made of the image: %+v, want its directory and no env file", p)
	}
	// An image that was committed from the project has the project's own labels.
	img.Labels = map[string]string{projectLabelName: "shop", projectLabelDir: "/srv/new", projectLabelFiles: "/srv/new/compose.yaml"}
	h.docker.putImage(img)
	again := pfMade("evil", "shop", "/srv/new", "/srv/new/compose.yaml", 40)
	again.Labels[imageLabel] = again.ImageID
	if p := look(again); p.Directory != "/srv/new" {
		t.Errorf("a container that Compose made of a committed image: %+v, want its directory", p)
	}
}

func TestPjKeepsAPathThatASymlinkLeadsTo(t *testing.T) {
	h, db := newDKHost(t), pjDB(t)
	h.links = map[string]string{"/root/shop": "/srv/shop"}
	for _, c := range []dockerapi.ContainerSummary{pfMade("web", "shop", "/srv/shop", "/srv/shop/compose.yaml", 10), pfMade("web", "shop", "/root/shop", "/root/shop/compose.yaml", 20)} {
		if err := h.dk().recordProjects(context.Background(), db, pjNow, []dockerapi.ContainerSummary{c}); err != nil {
			t.Fatal(err)
		}
	}
	if p, _, err := loadProject(context.Background(), db, "shop"); err != nil || p.Directory != "/srv/shop" {
		t.Errorf("project %+v (%v), want the directory that the symlink leads to", p, err)
	}
	with := pfMade("web", "shop", "/root/shop", "/root/shop/compose.yaml,/root/shop/compose.override.yaml", 30)
	if err := h.dk().recordProjects(context.Background(), db, pjNow, []dockerapi.ContainerSummary{with}); err != nil {
		t.Fatal(err)
	}
	if p, _, err := loadProject(context.Background(), db, "shop"); err != nil || p.Directory != "/srv/shop" ||
		!slices.Equal(p.Files, []string{"/srv/shop/compose.yaml", "/srv/shop/compose.override.yaml"}) {
		t.Errorf("with an override: project %+v (%v), want both files in the directory that the symlink leads to", p, err)
	}
}

// A stack's record is that of the stacks module, until the stack is gone and the
// name is of a project of the owner's.
func TestPjLeavesTheRecordOfAStack(t *testing.T) {
	const its = "/var/lib/darkpanel-data/stacks/shop/repo"
	h, db := newDKHost(t), pjDB(t)
	stack, own := pfMade("web", "shop", its, its+"/compose.yaml", 10), pfMade("web", "shop", "/srv/shop", "/srv/shop/compose.yaml", 20)
	h.files[its+"/compose.yaml"] = dkFile{}
	for i, want := range []string{its, its, "/srv/shop"} {
		if i == 2 {
			delete(h.files, its+"/compose.yaml")
		}
		c := own
		if i == 0 {
			c = stack
		}
		if err := h.dk().recordProjects(context.Background(), db, pjNow, []dockerapi.ContainerSummary{c}); err != nil {
			t.Fatal(err)
		}
		if p, _, err := loadProject(context.Background(), db, "shop"); err != nil || p.Directory != want {
			t.Errorf("look %d: project %+v (%v), want directory %s", i, p, err, want)
		}
	}
}

// Where the last up by Darkpanel had other files, the plan says so until the next
// one, and the owner who went back to them reads nothing.
func TestPjKeepsWhatDarkpanelRan(t *testing.T) {
	ctx := context.Background()
	h, db := newDKHost(t), pjDB(t)
	look := func(dir string, at int64) projectRow {
		t.Helper()
		if err := h.dk().recordProjects(ctx, db, pjNow, []dockerapi.ContainerSummary{pfMade("web", "shop", dir, dir+"/compose.yaml", at)}); err != nil {
			t.Fatal(err)
		}
		p, _, err := loadProject(ctx, db, "shop")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	look("/srv/shop", 10)
	if err := db.Write(ctx, func(tx *sql.Tx) error { return setProjectRun(ctx, tx, "shop", nil, "abc", pjNow) }); err != nil {
		t.Fatal(err)
	}
	for _, at := range []int64{20, 30} {
		p := look("/opt/shop", at)
		if p.RunHash != "abc" || p.Ran == nil || p.Ran.Directory != "/srv/shop" {
			t.Fatalf("after a move: %+v, want the hash and the paths of the last up beside the new ones", p)
		}
		notes := pfNotes(t, h, p)
		if len(notes) != 1 || !strings.Contains(notes[0].Text, "the last up by Darkpanel used others: directory /srv/shop, /srv/shop/compose.yaml") {
			t.Errorf("notes %+v, want the paths of the last up", notes)
		}
	}
	if p := look("/srv/shop", 40); p.RunHash != "abc" || p.Ran != nil || len(pfNotes(t, h, p)) != 0 {
		t.Errorf("back again: %+v, want nothing to say", p)
	}
}

func pfNotes(t *testing.T, h *dkHost, p projectRow, cs ...dockerapi.ContainerSummary) []core.DiffLine {
	t.Helper()
	notes, err := h.dk().pathNotes(context.Background(), p, cs)
	if err != nil {
		t.Fatal(err)
	}
	return notes
}

func TestPjNotesOfFiles(t *testing.T) {
	h := newDKHost(t)
	h.files["/srv/shop/docker-compose.override.yml"] = dkFile{}
	p := projectRow{Name: "shop", Directory: "/srv/shop", Files: []string{"/srv/shop/docker-compose.yml"}}
	notes := pfNotes(t, h, p,
		pfMade("a", "shop", "/srv/shop", "/srv/shop/docker-compose.yml", 1), pfMade("b", "shop", "/old", "/old/x.yml\n", 1), pfMade("c", "other", "/old", "/old/x.yml", 1))
	if len(notes) != 2 || notes[0].Text != "made with other files than these: container b (directory /old, /old/x.yml )" ||
		!strings.HasPrefix(notes[1].Text, "/srv/shop/docker-compose.override.yml is not used here; ") {
		t.Errorf("notes %+v, want the container of other files and the override", notes)
	}
	both := pfMade("d", "shop", "/srv/shop", "/srv/shop/docker-compose.yml,/srv/shop/docker-compose.override.yml", 1)
	notes = pfNotes(t, h, p, both, pfMade("e", "shop", "/srv/shop", "-", 1))
	if len(notes) != 3 || !strings.HasPrefix(notes[0].Text, "container e was made from a file that Darkpanel cannot read again") ||
		notes[1].Op != "-" || !strings.HasSuffix(notes[1].Text, "docker compose up -d --force-recreate with all of them on the host first") {
		t.Errorf("notes %+v, want the container without a file and how to keep what the second file gives", notes)
	}
	p.Files = append(p.Files, "/srv/shop/docker-compose.override.yml")
	if notes := pfNotes(t, h, p); len(notes) != 0 {
		t.Errorf("notes %+v, want none of an override that is used", notes)
	}
}

// The plan runs the files of now, whichever the page has read before.
func TestUpOfAMovedProject(t *testing.T) {
	h := newDKHost(t)
	was := cuProject(t, h)
	h.files["/opt"], h.files["/opt/shop"] = dkFile{Mode: ccDirMode}, dkFile{Mode: ccDirMode}
	h.files["/opt/shop/compose.yaml"] = h.files[was.Files[0]]
	is := was
	is.Directory, is.Files, is.EnvFiles = "/opt/shop", []string{"/opt/shop/compose.yaml"}, nil
	cuConfig(h, is, nil)
	h.docker.put(dkContainer("shop-web-1", dkRunning, dkLabels(map[string]string{projectLabelName: "shop", serviceLabel: "web",
		projectLabelDir: is.Directory, projectLabelFiles: is.Files[0], imageLabel: "sha256:" + dkID("image:shop-web-1")})))
	out, err := cuPlan(t, h, h.dk().composeUp(), cuInput)
	if err != nil || !cuHasLine(out.Diff, " ", "directory /opt/shop") || !cuHasLine(out.Diff, " ", "file /opt/shop/compose.yaml") {
		t.Errorf("the plan %+v (%v), want the directory and file that the container was made with", out.Diff, err)
	}
	// What the plan says of the files is approved with it.
	h.files["/opt/shop/compose.override.yaml"] = dkFile{}
	if noted, err := cuPlan(t, h, h.dk().composeUp(), cuInput); err != nil || noted.StateHash == out.StateHash {
		t.Errorf("the state hash stays %s with a note more (%v)", noted.StateHash, err)
	}
}
