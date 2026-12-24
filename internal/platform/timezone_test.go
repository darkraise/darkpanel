package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTimeZone(t *testing.T) {
	dir := t.TempDir()
	for target, want := range map[string]string{
		"/usr/share/zoneinfo/Asia/Ho_Chi_Minh": "Asia/Ho_Chi_Minh",
		"../usr/share/zoneinfo/Etc/UTC":        "Etc/UTC",
		"/somewhere/else":                      "",
	} {
		link := filepath.Join(dir, filepath.Base(target))
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if got := zoneOf(link); got != want {
			t.Errorf("the zone of a link to %s is %q, want %q", target, got, want)
		}
	}
	if got := zoneOf(filepath.Join(dir, "missing")); got != "UTC" {
		t.Errorf("without the file: %q, want UTC", got)
	}
	file := filepath.Join(dir, "copied")
	if err := os.WriteFile(file, []byte("TZif2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := zoneOf(file); got != "" {
		t.Errorf("a copied zone: %q, want none", got)
	}
}
