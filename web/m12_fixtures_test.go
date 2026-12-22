package web

import (
	"os"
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
