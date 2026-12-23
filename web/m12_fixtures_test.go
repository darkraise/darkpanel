package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

// TestRecoveryKitFixture holds the recovery kit of the web tests, the mock API
// and the boards to the one the controller writes: its schema says of the texts
// only that they are strings.
func TestRecoveryKitFixture(t *testing.T) {
	const file = "src/modules/m12-fixtures.ts"
	fixtures, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G101: the access key of Amazon's documentation, not a credential
	offsite := controller.Target{Kind: controller.KindS3, Endpoint: "https://s3.eu-central-1.amazonaws.com",
		Bucket: "acme-backups", Prefix: "darkpanel", AccessKeyID: "AKIAIOSFODNN7EXAMPLE"}
	kit := controller.KitOf(offsite, offsite.Location("web-1"), "", "")
	for field, text := range map[string]string{"location": kit.Location, "restoreCommand": kit.RestoreCommand, "alsoNeeded": kit.AlsoNeeded} {
		if want := field + `: "` + text + `"`; !strings.Contains(string(fixtures), want) {
			t.Errorf("%s lacks the kit's\n%s", file, want)
		}
	}
}

// TestQuotedTexts holds what the fixtures quote of the controller's plans and
// refusals to its source, so that the pages and boards show the words an admin
// reads. What stands between two names has to be there as it is.
func TestQuotedTexts(t *testing.T) {
	read := func(file string) string {
		t.Helper()
		b, err := os.ReadFile(file) //nolint:gosec // G304: a source file of the repository
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const file, from = "src/modules/m12-fixtures.ts", "../internal/modules/backups/controller/"
	fixtures := read(file)
	source := regexp.MustCompile(`" ?\+\s*"`).ReplaceAllString(read(from+"destinations.go")+read(from+"repo_init.go"), "")
	// The controller picks these among others.
	const ways = `make a new key pair and add its public key to the server|enter the password and the location that its recovery kit names`
	for _, way := range strings.Split(ways, "|") {
		if !strings.Contains(source, way) {
			t.Errorf("the controller does not say %q", way)
		}
	}
	name := regexp.MustCompile(ways + `|https?://\S+|\bs3\b|Offsite S3|01[0-9A-Z]{24}|\b[a-z]+-[0-9]\b|old-name|[0-9]+`)
	for _, quote := range []string{"newKeyPairRefusal", "withholdRefusal", "locationRefusal", "planRestored", "planWithheld"} {
		_, block, ok := strings.Cut(fixtures, "export const "+quote)
		if !ok {
			t.Errorf("%s has no %s", file, quote)
			continue
		}
		block, _, _ = strings.Cut(block, "\n\n")
		for _, text := range regexp.MustCompile(`"([^"\n]*)"`).FindAllStringSubmatch(block, -1) {
			for _, part := range name.Split(text[1], -1) {
				if !strings.Contains(source, part) {
					t.Errorf("%s quotes in %s what the controller does not say: %q", file, quote, part)
				}
			}
		}
	}
}
