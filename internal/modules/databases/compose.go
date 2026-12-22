package databases

import (
	"fmt"
	"io/fs"
	"strconv"

	"go.yaml.in/yaml/v4"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
)

// The names of an instance's files in its directory, and their modes: the
// Compose file holds no secret, the environment file holds the superuser
// password.
const (
	composeFileName             = "compose.yaml"
	envFileName                 = ".env"
	instanceDirMode fs.FileMode = 0o750
	composeMode     fs.FileMode = 0o640
	envMode         fs.FileMode = 0o600
)

// serviceName is the one service of an instance's project.
const serviceName = "db"

// projectName is an instance's Compose project and container.
func projectName(name string) string { return "darkpanel-db-" + name }

// volumeName is an instance's data volume, which outlives the instance
// unless its removal asks otherwise.
func volumeName(name string) string { return projectName(name) + "-data" }

type composeFile struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
	Volumes  map[string]composeVolume  `yaml:"volumes"`
	Networks map[string]composeNetwork `yaml:"networks"`
}

type composeService struct {
	Image       string            `yaml:"image"`
	Container   string            `yaml:"container_name"`
	Restart     string            `yaml:"restart"`
	EnvFile     []string          `yaml:"env_file"`
	Environment map[string]string `yaml:"environment"`
	Labels      map[string]string `yaml:"labels"`
	Healthcheck composeHealth     `yaml:"healthcheck"`
	Volumes     []string          `yaml:"volumes"`
	Networks    []string          `yaml:"networks"`
	Ports       []string          `yaml:"ports,omitempty"`
	MemLimit    string            `yaml:"mem_limit,omitempty"`
}

type composeHealth struct {
	Test        []string `yaml:"test"`
	Interval    string   `yaml:"interval"`
	Timeout     string   `yaml:"timeout"`
	Retries     int      `yaml:"retries"`
	StartPeriod string   `yaml:"start_period"`
}

type composeVolume struct {
	Name   string            `yaml:"name"`
	Labels map[string]string `yaml:"labels"`
}

type composeNetwork struct {
	External bool `yaml:"external"`
}

// engineSpec is what differs between the engines in an instance's project.
type engineSpec struct {
	port        int
	passwordEnv string
	// health asks over TCP: both official images run a first server on the
	// socket alone while they initialise, which must not count as healthy.
	health []string
}

func engineOf(engine string) (engineSpec, bool) {
	switch engine {
	case EnginePostgres:
		return engineSpec{ //nolint:gosec // G101: passwordEnv is an environment variable's name
			port: 5432, passwordEnv: "POSTGRES_PASSWORD",
			health: []string{"CMD", "pg_isready", "-U", "postgres", "-h", "127.0.0.1"},
		}, true
	case EngineMySQL:
		return engineSpec{ //nolint:gosec // G101: passwordEnv is an environment variable's name
			port: 3306, passwordEnv: "MYSQL_ROOT_PASSWORD",
			health: []string{"CMD", "mysqladmin", "ping", "-h", "127.0.0.1"},
		}, true
	}
	return engineSpec{}, false
}

// environment is what the image of m makes a new instance with.
func (m Major) environment() map[string]string {
	if m.Engine == EngineMySQL {
		// root signs in on the container's socket only; applications use the
		// users the module creates.
		return map[string]string{"MYSQL_ROOT_HOST": "localhost"}
	}
	args := "--auth-host=scram-sha-256"
	// A restore over a database is one transaction, which holds a lock for
	// every object. The initdb of 15 takes no settings.
	if pgMajor(m.Version) >= 16 {
		args += " --set max_locks_per_transaction=256"
	}
	return map[string]string{"POSTGRES_INITDB_ARGS": args}
}

// renderCompose is an instance's compose.yaml. The superuser password is
// not in it: the service reads it from the environment file beside it.
func renderCompose(r record) ([]byte, error) {
	m, ok := majorOf(r.Engine, r.Major)
	e, known := engineOf(r.Engine)
	if !ok || !known {
		return nil, fmt.Errorf("databases: %s %s is not offered", r.Engine, r.Major)
	}
	owned := map[string]string{core.LabelModule: ID}
	svc := composeService{
		Image: m.Image(), Container: projectName(r.Name), Restart: "unless-stopped", EnvFile: []string{envFileName},
		Environment: m.environment(), Labels: owned,
		Healthcheck: composeHealth{Test: e.health, Interval: "5s", Timeout: "5s", Retries: 12, StartPeriod: "60s"},
		Volumes:     []string{volumeName(r.Name) + ":" + m.DataPath},
		Networks:    []string{compose.DataNetwork},
	}
	if r.Port != 0 {
		svc.Ports = []string{"127.0.0.1:" + strconv.Itoa(r.Port) + ":" + strconv.Itoa(e.port)}
	}
	if r.MemoryMiB != 0 {
		svc.MemLimit = strconv.Itoa(r.MemoryMiB) + "m"
	}
	out, err := yaml.Marshal(composeFile{
		Name:     projectName(r.Name),
		Services: map[string]composeService{serviceName: svc},
		Volumes:  map[string]composeVolume{volumeName(r.Name): {Name: volumeName(r.Name), Labels: owned}},
		Networks: map[string]composeNetwork{compose.DataNetwork: {External: true}},
	})
	if err != nil {
		return nil, fmt.Errorf("databases: render %s: %w", composeFileName, err)
	}
	return out, nil
}

// renderEnv is an instance's environment file: the superuser password,
// which newPassword makes of letters and digits, so it needs no quoting.
func renderEnv(engine, superPassword string) []byte {
	e, _ := engineOf(engine)
	return []byte(e.passwordEnv + "=" + superPassword + "\n")
}

// dockerPath is the one program the module runs.
const dockerPath = "/usr/bin/docker"

// composeArgs is the allowlisted argument vector of a Compose verb on the
// instance name below tree.
func composeArgs(tree, name string, verb ...string) []string {
	dir := tree + "/" + name
	return append([]string{"compose", "--project-directory", dir, "-p", projectName(name), "-f", dir + "/" + composeFileName}, verb...)
}
