package headscale

import (
	"bytes"
	"os"
	"regexp"
	"testing"
)

// TestImage: the module runs a release by its digest, the one that the harness tests.
func TestImage(t *testing.T) {
	if !regexp.MustCompile(`^ghcr\.io/juanfont/headscale:0\.29\.\d+@sha256:[0-9a-f]{64}$`).MatchString(Image) || !releaseForm.MatchString(releaseOf(Image)) {
		t.Errorf("Image = %q, want a release of 0.29 with its digest", Image)
	}
	if b, err := os.ReadFile("../../../test/harness/images.json"); err != nil || !bytes.Contains(b, []byte(`"`+Image+`"`)) {
		t.Errorf("the harness does not pin %s (%v)", Image, err)
	}
}
