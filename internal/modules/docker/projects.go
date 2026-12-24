package docker

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func (k dk) projectsResource() core.ResourceDef {
	return withColumns(core.DefineResource(ID+".projects", k.projects), "name", "running", "unhealthy", "containers", "directory", "lastRun", "filesIssue")
}

// projects lists every recorded Compose project. A project stays listed after
// its containers are gone, so it can be brought up again, until its files are
// gone too.
func (k dk) projects(ctx context.Context, env core.Env) (ProjectList, error) {
	// Stopped containers still name their project.
	containers, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return ProjectList{}, engineError("containers", "", err)
	}
	if err := discoverProjects(ctx, env.DB, env.Clock.Now(), containers); err != nil {
		return ProjectList{}, err
	}
	rows, err := listProjects(ctx, env.DB)
	if err != nil {
		return ProjectList{}, err
	}
	names := map[string][]string{}
	running, unhealthy := map[string]int{}, map[string]int{}
	for _, c := range containers {
		project := c.Labels[projectLabelName]
		if project == "" {
			continue
		}
		names[project] = append(names[project], projectContainerName(c.Names))
		if c.State == "running" {
			running[project]++
			if healthOf(c.Status) == "unhealthy" {
				unhealthy[project]++
			}
		}
	}
	out := make([]Project, 0, len(rows))
	for _, row := range rows {
		if len(names[row.Name]) == 0 && filesGone(k.d.lstat, row) {
			continue
		}
		hash := k.configHash(row)
		members := slices.Clone(names[row.Name])
		if members == nil {
			members = []string{}
		}
		slices.Sort(members)
		p := Project{
			Name: row.Name, Directory: row.Directory, Files: row.Files, EnvFiles: k.envFiles(row), Profiles: row.Profiles,
			ConfigHash: hash, HashChanged: k.filesChanged(row, hash),
			Containers: members, Running: running[row.Name], Unhealthy: unhealthy[row.Name], FirstSeen: row.FirstSeen,
		}
		if projectOwnerOf(row.Name, row.Directory) == ownerDocker && !strings.HasPrefix(row.Name, "darkpanel") {
			p.FilesIssue = k.filesIssue(row, hash)
		}
		if !row.LastRun.IsZero() {
			lastRun := row.LastRun
			p.LastRun = &lastRun
		}
		out = append(out, p)
	}
	return ProjectList{Projects: out}, nil
}

// filesIssue is why a Compose action would refuse the files of p, whose
// configHash is hash, "" when it would not.
func (k dk) filesIssue(p projectRow, hash string) string {
	err := k.checkProjectPaths(p)
	switch e := errcode.From(err); {
	case err == nil && hash == "":
		return "one of the project's files cannot be read, or is larger than 4 MiB"
	case err == nil:
		return ""
	case e.Detail != "":
		return e.ForEveryone()
	}
	return "the project's files cannot be checked; the agent's log has the reason"
}

// filesGone reports whether none of p's Compose files is there any more.
func filesGone(lstat func(string) (fs.FileInfo, error), p projectRow) bool {
	return len(p.Files) > 0 && !slices.ContainsFunc(p.Files, func(path string) bool {
		_, err := lstat(path)
		return !errors.Is(err, fs.ErrNotExist)
	})
}

func projectContainerName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.TrimPrefix(names[0], "/")
}
