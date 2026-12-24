package coretest

import (
	_ "embed"
	"encoding/json"
	"testing"
)

//go:embed missing-programs.json
var missingPrograms []byte

// MissingProgram is what module says on a host without the program it needs. The
// web interface knows these sentences by their first words, and its tests read
// the same file.
func MissingProgram(t *testing.T, module string) string {
	t.Helper()
	reasons := map[string]string{}
	if err := json.Unmarshal(missingPrograms, &reasons); err != nil {
		t.Fatal(err)
	}
	if reasons[module] == "" {
		t.Fatalf("missing-programs.json has no sentence of %s", module)
	}
	return reasons[module]
}
