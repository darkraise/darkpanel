package databases

import (
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
)

const testSuper = "SuperPassword0123456789abcdefghij"

func TestComposeFile(t *testing.T) {
	type service struct {
		Image       string            `yaml:"image"`
		Container   string            `yaml:"container_name"`
		Restart     string            `yaml:"restart"`
		EnvFile     []string          `yaml:"env_file"`
		Environment map[string]string `yaml:"environment"`
		Labels      map[string]string `yaml:"labels"`
		Healthcheck struct {
			Test []string `yaml:"test"`
		} `yaml:"healthcheck"`
		Volumes  []string `yaml:"volumes"`
		Networks []string `yaml:"networks"`
		Ports    []string `yaml:"ports"`
		MemLimit string   `yaml:"mem_limit"`
	}
	type file struct {
		Name     string             `yaml:"name"`
		Services map[string]service `yaml:"services"`
		Volumes  map[string]struct {
			Name   string            `yaml:"name"`
			Labels map[string]string `yaml:"labels"`
		} `yaml:"volumes"`
		Networks map[string]struct {
			External bool `yaml:"external"`
		} `yaml:"networks"`
	}
	owned := map[string]string{core.LabelModule: ID}
	for _, c := range []struct {
		name    string
		rec     record
		image   string
		mount   string
		health  []string
		env     map[string]string
		ports   []string
		mem     string
		envFile string
	}{
		{"PostgreSQL 16", record{Name: "pg1", Engine: EnginePostgres, Major: "16"}, "postgres:16",
			"darkpanel-db-pg1-data:/var/lib/postgresql/data", []string{"CMD", "pg_isready", "-U", "postgres", "-h", "127.0.0.1"},
			map[string]string{"POSTGRES_INITDB_ARGS": "--auth-host=scram-sha-256 --set max_locks_per_transaction=256"}, nil, "", "POSTGRES_PASSWORD=" + testSuper + "\n"},
		{"PostgreSQL 18 with a port and a limit", record{Name: "pg-18", Engine: EnginePostgres, Major: "18", Port: 5433, MemoryMiB: 512},
			"postgres:18", "darkpanel-db-pg-18-data:/var/lib/postgresql", []string{"CMD", "pg_isready", "-U", "postgres", "-h", "127.0.0.1"},
			map[string]string{"POSTGRES_INITDB_ARGS": "--auth-host=scram-sha-256 --set max_locks_per_transaction=256"}, []string{"127.0.0.1:5433:5432"}, "512m",
			"POSTGRES_PASSWORD=" + testSuper + "\n"},
		{"MySQL 8.4", record{Name: "my1", Engine: EngineMySQL, Major: "8.4", Port: 3307}, "mysql:8.4",
			"darkpanel-db-my1-data:/var/lib/mysql", []string{"CMD", "mysqladmin", "ping", "-h", "127.0.0.1"},
			map[string]string{"MYSQL_ROOT_HOST": "localhost"}, []string{"127.0.0.1:3307:3306"}, "",
			"MYSQL_ROOT_PASSWORD=" + testSuper + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw, err := renderCompose(c.rec)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), testSuper) || strings.Contains(string(raw), "PASSWORD") {
				t.Errorf("compose.yaml holds a password:\n%s", raw)
			}
			var f file
			if err := yaml.Unmarshal(raw, &f); err != nil {
				t.Fatalf("compose.yaml does not parse: %v\n%s", err, raw)
			}
			project := "darkpanel-db-" + c.rec.Name
			want := service{
				Image: c.image, Container: project, Restart: "unless-stopped", EnvFile: []string{".env"}, Environment: c.env,
				Labels: owned, Volumes: []string{c.mount}, Networks: []string{compose.DataNetwork}, Ports: c.ports, MemLimit: c.mem,
			}
			want.Healthcheck.Test = c.health
			if got := f.Services["db"]; f.Name != project || len(f.Services) != 1 || !reflect.DeepEqual(got, want) {
				t.Errorf("project %q, services\n%+v\nwant one service db of %q\n%+v", f.Name, f.Services, project, want)
			}
			if c.ports == nil && strings.Contains(string(raw), "ports") {
				t.Errorf("compose.yaml has a ports key without a loopback port:\n%s", raw)
			}
			if c.mem == "" && strings.Contains(string(raw), "mem_limit") {
				t.Errorf("compose.yaml has a mem_limit without a memory limit:\n%s", raw)
			}
			vol := f.Volumes[project+"-data"]
			if len(f.Volumes) != 1 || vol.Name != project+"-data" || !reflect.DeepEqual(vol.Labels, owned) {
				t.Errorf("volumes = %+v, want the one owned volume %s-data", f.Volumes, project)
			}
			if net := f.Networks[compose.DataNetwork]; len(f.Networks) != 1 || !net.External {
				t.Errorf("networks = %+v, want %s declared external", f.Networks, compose.DataNetwork)
			}
			if got := string(renderEnv(c.rec.Engine, testSuper)); got != c.envFile {
				t.Errorf(".env = %q, want %q", got, c.envFile)
			}
		})
	}
	const manyLocks = " --set max_locks_per_transaction=256"
	for major, more := range map[string]string{"15": "", "16": manyLocks, "17": manyLocks, "18": manyLocks, "19": manyLocks} {
		raw, err := renderCompose(record{Name: "pg1", Engine: EnginePostgres, Major: major})
		if want := " POSTGRES_INITDB_ARGS: --auth-host=scram-sha-256" + more + "\n"; err != nil || !strings.Contains(string(raw), want) {
			t.Errorf("series %s starts with (%v)\n%s\nwant %q", major, err, raw, want)
		}
	}
	if composeMode != 0o640 || envMode != 0o600 {
		t.Errorf("modes: compose.yaml %o, .env %o; want 640 and 600", composeMode, envMode)
	}
	if _, err := renderCompose(record{Name: "x", Engine: EnginePostgres, Major: "14"}); err == nil {
		t.Error("a major that is not offered rendered a Compose file")
	}
}
