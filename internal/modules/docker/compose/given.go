package compose

import (
	"encoding/json"
	"errors"
	"path"
	"strconv"
	"strings"
)

// Given is what a resolved configuration gives the containers of one service from
// the host, for a comparison with what a container has.
type Given struct {
	Ports []Port
	// Mounts has the host path or the name of the volume at each path in the
	// container, "" where the files name none.
	Mounts map[string]string
	// Inherits says that it also has mounts which the files do not list there.
	Inherits bool
	// Networks are the resolved names.
	Networks []string
	Memory   int64 // bytes, 0 without a limit, as the two below
	CPUs     float64
	Pids     int64
}

// Port is a published port. Published is "" when Docker chooses one, and may be a
// range.
type Port struct {
	HostIP, Published, Target, Protocol string
}

// quantity is a number that Compose prints as one or as a string.
type quantity string

func (q *quantity) UnmarshalJSON(data []byte) error {
	*q = quantity(strings.Trim(string(data), `"`))
	return nil
}

func (q quantity) number() float64 {
	n, _ := strconv.ParseFloat(string(q), 64)
	return n
}

// GivenOf reads the Given of each service from resolved, the output of docker
// compose config --format json.
func GivenOf(resolved []byte) (map[string]Given, error) {
	type name struct {
		Name string `json:"name"`
	}
	type file struct {
		Source string `json:"source"`
		Target string `json:"target"`
	}
	var cfg struct {
		Networks map[string]name `json:"networks"`
		Volumes  map[string]name `json:"volumes"`
		Services map[string]struct {
			Ports []struct {
				HostIP    string   `json:"host_ip"`
				Published string   `json:"published"`
				Target    quantity `json:"target"`
				Protocol  string   `json:"protocol"`
			} `json:"ports"`
			Volumes []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
				Target string `json:"target"`
			} `json:"volumes"`
			Tmpfs       []string                   `json:"tmpfs"`
			Configs     []file                     `json:"configs"`
			Secrets     []file                     `json:"secrets"`
			Networks    map[string]json.RawMessage `json:"networks"`
			NetworkMode string                     `json:"network_mode"`
			VolumesFrom []string                   `json:"volumes_from"`
			APISocket   bool                       `json:"use_api_socket"`
			MemLimit    quantity                   `json:"mem_limit"`
			CPUs        quantity                   `json:"cpus"`
			PidsLimit   quantity                   `json:"pids_limit"`
			Deploy      struct {
				Resources struct {
					Limits struct {
						CPUs   quantity `json:"cpus"`
						Memory quantity `json:"memory"`
						Pids   quantity `json:"pids"`
					} `json:"limits"`
				} `json:"resources"`
			} `json:"deploy"`
		} `json:"services"`
	}
	if json.Unmarshal(resolved, &cfg) != nil {
		return nil, errors.New("compose: the configuration cannot be read")
	}
	out := map[string]Given{}
	for service, s := range cfg.Services {
		limits := s.Deploy.Resources.Limits
		g := Given{
			Mounts:   map[string]string{},
			Inherits: len(s.VolumesFrom) > 0 || s.APISocket,
			Memory:   int64(max(s.MemLimit.number(), limits.Memory.number())),
			CPUs:     max(s.CPUs.number(), limits.CPUs.number()),
			Pids:     int64(max(s.PidsLimit.number(), limits.Pids.number(), 0)),
		}
		for _, p := range s.Ports {
			g.Ports = append(g.Ports, Port{p.HostIP, p.Published, string(p.Target), p.Protocol})
		}
		for _, v := range s.Volumes {
			source := v.Source
			if v.Type == "volume" && source != "" {
				source = cfg.Volumes[source].Name
			}
			g.Mounts[path.Clean(v.Target)] = source
		}
		for _, t := range s.Tmpfs {
			at, _, _ := strings.Cut(t, ":")
			g.Mounts[path.Clean(at)] = ""
		}
		for _, given := range []struct {
			files []file
			in    string
		}{{s.Configs, "/"}, {s.Secrets, "/run/secrets"}} {
			for _, f := range given.files {
				at := f.Target
				if at == "" {
					at = f.Source
				}
				if !path.IsAbs(at) {
					at = path.Join(given.in, at)
				}
				g.Mounts[path.Clean(at)] = ""
			}
		}
		for key := range s.Networks {
			g.Networks = append(g.Networks, cfg.Networks[key].Name)
		}
		if s.NetworkMode != "" {
			g.Networks = append(g.Networks, s.NetworkMode, map[string]string{"default": "bridge"}[s.NetworkMode])
		}
		out[service] = g
	}
	return out, nil
}
