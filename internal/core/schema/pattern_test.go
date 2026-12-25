package schema

import (
	"io/fs"
	"os"
	"regexp"
	"testing"
)

func TestPatternWords(t *testing.T) {
	for pattern, want := range map[string]string{
		"^[a-z0-9][a-z0-9.-]{0,62}$":               "must have 1 to 63 characters, each a-z, 0-9, hyphen or dot, and start with a-z or 0-9",
		"^[A-Za-z0-9][A-Za-z0-9 ._-]{0,47}$":       "must have 1 to 48 characters, each a-z, A-Z, 0-9, space, hyphen, dot or underscore, and start with a-z, A-Z or 0-9",
		"^[a-z_][a-z0-9_-]{0,31}$":                 "must have 1 to 32 characters, each a-z, 0-9, hyphen or underscore, and start with a-z or underscore",
		"^[0-9]{6}$":                               "must have 6 digits and nothing else",
		"^[0-9]{1,20}$":                            "must have 1 to 20 digits and nothing else",
		"^[0-9a-f]{8,64}$":                         "must have 8 to 64 characters, each a-f or 0-9",
		"^[A-Za-z0-9 :._/-]{0,64}$":                "must have 0 to 64 characters, each a-z, A-Z, 0-9, space, hyphen, dot, slash, colon or underscore",
		"^[a-z][a-z0-9-]*$":                        "must have at least 1 character, each a-z, 0-9 or hyphen, and start with a-z",
		"^[a-z]$":                                  "must have 1 character, each a-z",
		"[a-z]{2}":                                 "",
		"^tag:[a-z0-9][a-z0-9-]{0,62}$":            "",
		"^(any|[0-9A-Fa-f:./]{2,43})$":             "",
		"^[a-z]([a-z0-9-]{0,10}[a-z0-9])?$":        "",
		"^[^/]{1,9}$":                              "",
		"^([01][0-9]|2[0-3]):[0-5][0-9]$":          "",
		"^[a-z0-9@]{1,9}$":                         "",
		"^[0-9][0-9]*[a-z]$":                       "",
		"^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$":      "",
		"^v[0-9]+\\.[0-9]+\\.[0-9]+$":              "",
		"^([0-9A-HJKMNP-TV-Z]{26}|manual-[0-9]+)$": "",
	} {
		got, ok := patternWords(pattern)
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q, %v; want %q", pattern, got, ok, want)
		}
	}
}

// TestEveryFormatHasWords: the refusal of a format that a schema of an action uses says
// what the value should look like.
func TestEveryFormatHasWords(t *testing.T) {
	schemas := os.DirFS("../../../schemas")
	files, err := fs.Glob(schemas, "*/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no schemas: %v", err)
	}
	for _, file := range files {
		data, err := fs.ReadFile(schemas, file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`"format": "([^"]+)"`).FindAllSubmatch(data, -1) {
			if formatWords[string(m[1])] == "" {
				t.Errorf("%s: no words for the format %s", file, m[1])
			}
		}
	}
}
