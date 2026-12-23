package docker

import (
	"path/filepath"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/paths"
)

// stacksTree holds the stacks module's projects. Their containers carry no
// module label, since Compose writes their labels from the stack's own
// files, so the project's recorded working directory says who owns it.
var stacksTree = filepath.Join(paths.DataRoot, "stacks")

// projectOwner returns the module that owns the Compose project recorded in
// dir, "" when none does.
func projectOwner(dir string) string {
	if rel, err := filepath.Rel(stacksTree, filepath.Clean(dir)); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return "stacks"
	}
	return ""
}

// ownerOf returns the module that labelled an Engine object, "" when none did.
func ownerOf(labels map[string]string) string { return labels[core.LabelModule] }

// ContainerOwner returns the module that labelled a container or owns the
// Compose project it belongs to, "" when none does, and the stack whose
// project it is.
func ContainerOwner(labels map[string]string) (module, stack string) {
	if module = ownerOf(labels); module != "" {
		return module, ""
	}
	project := labels[projectLabelName]
	switch module = projectOwnerOf(project, labels[projectLabelDir]); module {
	case ownerDocker:
		return "", ""
	case ownerStacks:
		return module, project
	}
	return module, ""
}

// refuseOwned refuses a change to an object another module manages; an
// unlabelled object is not refused.
func refuseOwned(kind, name string, labels map[string]string) error {
	owner := ownerOf(labels)
	if owner == "" {
		return nil
	}
	return core.Definite(errcode.New(errcode.DockerOwned, kind+" "+name+" belongs to module "+owner))
}
