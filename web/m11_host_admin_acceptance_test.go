package web

import (
	"io/fs"
	"strings"
	"testing"
)

// TestMainBundleSize holds the size of what a browser loads at start.
func TestA74_XtermIsNotInTheMainBundle(t *testing.T) {
	index, err := fs.ReadFile(Dist, "dist/index.html")
	if err != nil {
		t.Skipf("no built web UI: %v", err)
	}
	m := mainScript.FindSubmatch(index)
	if m == nil {
		t.Fatal("index.html loads no assets/index-*.js chunk")
	}
	chunk, err := fs.ReadFile(Dist, "dist/"+string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"@xterm", "xterm-helper-textarea", "xterm-screen"} {
		if strings.Contains(string(chunk), marker) {
			t.Errorf("the main chunk holds xterm (%q)", marker)
		}
	}
}
