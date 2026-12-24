package docs_test

import (
	"strings"
	"testing"
)

// TestRegistryDocuments: beside the page of the docker module, these say what a
// host's sign-ins to container registries mean for their readers.
func TestRegistryDocuments(t *testing.T) {
	dcSays(t, "docs/user/notifications.md", "a container registry no longer takes the sign-in stored on a host")
	dcSays(t, "docs/user/uninstall.md",
		"the passwords of the host's sign-ins to container registries, which root can read in `/var/lib/darkpanel/agent/docker-config/config.json`",
		"remove the sign-ins in its **Docker** tab before you uninstall, and revoke the tokens at their registries")
	// No backup holds the sign-ins, so a rebuilt host needs them before its stacks.
	for page, steps := range map[string][2]string{
		"docs/runbook.md":             {"Sign the host in again to the registries of its private images", "Restore the snapshots you need"},
		"docs/user/modules/stacks.md": {"On a rebuilt host, [sign in](docker.md#signing-in) again to the registries", "Deploy the stack. Its containers start with the data they had"},
	} {
		text := strings.Join(strings.Fields(dcRead(t, page)), " ")
		if first, then := strings.Index(text, steps[0]), strings.Index(text, steps[1]); first < 0 || then < first {
			t.Errorf("%s does not say %q before %q", page, steps[0], steps[1])
		}
	}
	dcMentions(t, "docs/security/parsers.md",
		"| `dockerapi.ClassifyRegistry` |", "| `dockerapi.RegistryDenied` |",
		"| `registryauth.Normalize` |", "| `registryauth.Of` |", "| `registryauth.refusedServices` |")

	d := w10tmParse(dcRead(t, w10tmPage))
	for part, sentences := range map[string][]string{
		"Threats": {
			"A registry password leaking into a plan, a read, an error, a log or a message",
			"A writer of a stack's repository reading the file that holds the passwords of the host's sign-ins",
			"A hostile registry, or a name that looks like a well-known one",
			"A sign-in that no longer works locking the account out",
		},
		"Mitigations": {
			"need an admin and a step-up, so no API token can do either",
			"mode 0600 and owned by root",
			"refuses `use_api_socket`", "Compose has no home directory",
			"`ghcr.io.evil.example` is another registry",
			"fills its registry in only when that is well known or the host is signed in to it",
			"without the user and the password in any form in which they are sent or repeated",
			"at most once in 15 minutes, and by the daily check once in 23 hours",
			"Removing Docker through Darkpanel does the same with every sign-in",
		},
		"Residual risk": {
			"can run every image that the host's sign-ins can read",
			"Root on a host reads the passwords of that host's sign-ins",
			"own Compose project that mounts their file or sets `use_api_socket`",
			"`uninstall --keep-data` keeps all of this and the file",
			"A registry gets the password that is typed for it",
			"The writer of a stack can name an image at a registry of their own",
			"A compromised controller sees the passwords that are typed",
			"The first Compose run after a token expired sends it once for each image",
			"read from Docker's words",
			"can remove the sign-ins by uninstalling Docker",
			"Docker connect to the host and port that an admin names",
		},
	} {
		for _, s := range dcMissing(v1r25Part(d, "Data services/"+part), sentences) {
			t.Errorf("the threat model's %s of the data services do not say %q", part, s)
		}
	}
}
