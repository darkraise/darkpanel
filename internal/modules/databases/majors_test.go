package databases

import (
	"slices"
	"strings"
	"testing"
)

func TestMajors(t *testing.T) {
	var got []string
	for _, m := range Majors {
		got = append(got, m.Engine+" "+m.Version+" "+m.DataPath)
		if m.EndOfSupport == "" {
			t.Errorf("%s %s records no end-of-support date", m.Engine, m.Version)
		}
	}
	// PostgreSQL 19 and MySQL 9.7 LTS are offered because their official
	// images existed on 2026-12-07; see the dated comment above Majors.
	want := []string{
		"postgres 15 /var/lib/postgresql/data", "postgres 16 /var/lib/postgresql/data", "postgres 17 /var/lib/postgresql/data",
		"postgres 18 /var/lib/postgresql", "postgres 19 /var/lib/postgresql",
		"mysql 8.4 /var/lib/mysql", "mysql 9.7 /var/lib/mysql",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Majors = %q, want %q", got, want)
	}
	// MySQL offers LTS series only: an innovation release is supported for
	// about three months, shorter than an instance lives.
	lts := map[string]bool{"8.4": true, "9.7": true}
	for _, m := range Majors {
		if m.Engine == EngineMySQL && !lts[m.Version] {
			t.Errorf("MySQL %s is not an LTS series", m.Version)
		}
	}
	for _, c := range []struct {
		engine, version string
		ok              bool
		image           string
	}{
		{EnginePostgres, "16", true, "postgres:16"}, {EngineMySQL, "8.4", true, "mysql:8.4"},
		{EnginePostgres, "14", false, ""}, {EngineMySQL, "9.6", false, ""}, {EngineMySQL, "16", false, ""},
		{"mariadb", "11", false, ""}, {EnginePostgres, "", false, ""},
	} {
		m, ok := majorOf(c.engine, c.version)
		if ok != c.ok || (ok && m.Image() != c.image) {
			t.Errorf("majorOf(%q, %q) = %+v, %v; want ok %v with image %q", c.engine, c.version, m, ok, c.ok, c.image)
		}
	}
	if text := offeredMajors(EngineMySQL); !strings.Contains(text, "8.4") || strings.Contains(text, "16") {
		t.Errorf("offeredMajors(mysql) = %q", text)
	}
}
