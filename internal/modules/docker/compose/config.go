// Package compose reads the resolved configuration of a Compose project, the
// output of `docker compose config --format json`, and holds the refusals
// Darkpanel applies to it (spec 3, "Compose").
package compose

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// MaxConfigBytes is the largest configuration Parse accepts.
const MaxConfigBytes = 4 << 20

// Config is the part of a resolved Compose configuration that Darkpanel reads.
type Config struct {
	Name     string
	TopKeys  []string           // every top-level key, sorted
	Services map[string]Service // by service name
	Networks map[string]Object  // top-level networks, volumes, configs, secrets by key
	Volumes  map[string]Object
	Configs  map[string]Object
	Secrets  map[string]Object
}

// Service is one service of a Config.
type Service struct {
	Keys          []string // every key of the service, sorted
	Image         string
	PullPolicy    string // "" when it gives none
	Build         bool   // a build member is present
	Provider      bool   // a provider member is present
	ContainerName string
	Networks      []string // network keys the service joins, sorted
	Volumes       []string // named-volume sources of its volume mounts, sorted
	Configs       []string // keys of the configs and of the secrets it is given, sorted
	Secrets       []string
	Labels        map[string]string
	// ContainerRefs are the containers the service names through
	// network_mode, pid or ipc ("container:<name>"), volumes_from
	// ("container:<name>[:ro|:rw]") and external_links ("<name>[:<alias>]"),
	// sorted and distinct.
	ContainerRefs []string
	// Shares are the services whose network, processes or IPC it uses
	// ("service:<name>"), sorted and distinct.
	Shares []string
	Scale  *int // how many containers it declares, nil when it leaves that open
}

// Containers is how many containers s declares: one unless it says otherwise.
func (s Service) Containers() int {
	if s.Scale == nil {
		return 1
	}
	return *s.Scale
}

// MayPull reports whether an up may pull the image of s although the host has
// it: always, or once the last pull is as old as the policy says.
func (s Service) MayPull() bool {
	switch s.PullPolicy {
	case "", "missing", "if_not_present", "never", "build":
		return false
	}
	return true
}

// GivenByValue is the first config or secret that service gets as a value and
// not as a file, such as "secret key", and "" when there is none.
func (c Config) GivenByValue(service string) string {
	for _, key := range c.Services[service].Configs {
		if c.Configs[key].File == "" {
			return "config " + key
		}
	}
	for _, key := range c.Services[service].Secrets {
		if c.Secrets[key].File == "" {
			return "secret " + key
		}
	}
	return ""
}

// Object is one top-level network, volume, config or secret of a Config.
type Object struct {
	Keys     []string // every key of the object, sorted
	Name     string   // the resolved "name" member, "" when absent
	File     string   // of a config or a secret, "" when its value is given otherwise
	External bool
	Labels   map[string]string
}

// Includes reports whether file, a Compose file, takes in others with include.
// Compose reads those, and a .env beside each, and names none of them in what it
// prints. A file that is no YAML counts as one that does.
func Includes(file []byte) bool {
	dec := yaml.NewDecoder(bytes.NewReader(file))
	for {
		var doc struct {
			Include yaml.Node `yaml:"include"`
		}
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil || !doc.Include.IsZero() {
			return true
		}
	}
}

// Declared are the services that files, the Compose files of a project, have. It is not
// ok for one that includes others or is no YAML, which does not tell.
func Declared(files ...[]byte) (services map[string]bool, ok bool) {
	services = map[string]bool{}
	for _, file := range files {
		if Includes(file) {
			return nil, false
		}
		dec := yaml.NewDecoder(bytes.NewReader(file))
		for {
			var doc struct {
				Services map[string]yaml.Node `yaml:"services"`
			}
			if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, false
			}
			for name := range doc.Services {
				services[name] = true
			}
		}
	}
	return services, true
}

// NeverPulled are the services that files, the Compose files of a project in
// their order, give a pull policy with which no image is pulled for them. It
// resolves nothing: a policy from a variable or from another file is not seen,
// nor any of a file that is no YAML.
func NeverPulled(files ...[]byte) map[string]bool {
	never := map[string]bool{}
	for _, file := range files {
		dec := yaml.NewDecoder(bytes.NewReader(file))
		for {
			var doc struct {
				Services map[string]struct {
					Policy string `yaml:"pull_policy"`
				} `yaml:"services"`
			}
			if dec.Decode(&doc) != nil {
				break
			}
			for name, s := range doc.Services {
				if s.Policy != "" {
					never[name] = s.Policy == "never" || s.Policy == "build"
				}
			}
		}
	}
	return never
}

// Profiles are the profiles that files, the Compose files of a project, give each
// service that has any. It resolves nothing, and leaves out a file that is no YAML.
func Profiles(files ...[]byte) map[string][]string {
	out := map[string][]string{}
	for _, file := range files {
		dec := yaml.NewDecoder(bytes.NewReader(file))
		for {
			var doc struct {
				Services map[string]struct {
					Profiles []string `yaml:"profiles"`
				} `yaml:"services"`
			}
			if dec.Decode(&doc) != nil {
				break
			}
			for name, s := range doc.Services {
				if len(s.Profiles) > 0 {
					out[name] = append(out[name], s.Profiles...)
				}
			}
		}
	}
	return out
}

// BuiltHere are the services that files, the Compose files of a project in
// their order, give a build and no image: Compose names what it builds for them
// itself, and no registry has it. named are those with a build and an image, or
// that extend another one, which may have one: what is built for them may be in
// a registry too. It resolves nothing, and there is none of either when a file
// is no YAML.
func BuiltHere(files ...[]byte) (unnamed, named map[string]bool) {
	built, called := map[string]bool{}, map[string]bool{}
	for _, file := range files {
		dec := yaml.NewDecoder(bytes.NewReader(file))
		for {
			var doc struct {
				Services map[string]struct {
					Build   yaml.Node `yaml:"build"`
					Image   yaml.Node `yaml:"image"`
					Extends yaml.Node `yaml:"extends"`
				} `yaml:"services"`
			}
			if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, nil
			}
			for name, s := range doc.Services {
				built[name] = built[name] || !s.Build.IsZero()
				called[name] = called[name] || !s.Image.IsZero() || !s.Extends.IsZero()
			}
		}
	}
	unnamed, named = map[string]bool{}, map[string]bool{}
	for name, is := range built {
		switch {
		case is && called[name]:
			named[name] = true
		case is:
			unnamed[name] = true
		}
	}
	return unnamed, named
}

// ImageName is the image a service runs: its image member, else
// "<project>-<service>" (Compose's name for a built image).
func ImageName(project, service string, s Service) string {
	if s.Image != "" {
		return s.Image
	}
	return project + "-" + service
}

// Parse reads the output of `docker compose config --format json`. It accepts
// one JSON object of at most MaxConfigBytes with no data after it, and the
// members it reads must have the types Compose documents. Every other member
// is recorded by key only.
func Parse(data []byte) (Config, error) {
	if len(data) > MaxConfigBytes {
		return Config{}, fmt.Errorf("compose: configuration exceeds the limit of %d bytes", MaxConfigBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	top, err := readObject(dec, "configuration")
	if err != nil {
		return Config{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("compose: configuration has data after the top-level object")
	}

	c := Config{TopKeys: keysOf(top)}
	for _, m := range top {
		switch m.key {
		case "name":
			c.Name, err = stringOf(m.val, "name")
		case "services":
			c.Services, err = entriesOf(m.val, "services", parseService)
		case "networks":
			c.Networks, err = entriesOf(m.val, "networks", parseObject)
		case "volumes":
			c.Volumes, err = entriesOf(m.val, "volumes", parseObject)
		case "configs":
			c.Configs, err = entriesOf(m.val, "configs", parseObject)
		case "secrets":
			c.Secrets, err = entriesOf(m.val, "secrets", parseObject)
		}
		if err != nil {
			return Config{}, err
		}
	}
	return c, nil
}

func parseService(path string, raw json.RawMessage) (Service, error) {
	ms, err := objectOf(raw, path)
	if err != nil {
		return Service{}, err
	}
	s := Service{Keys: keysOf(ms)}
	var refs, shares []string
	var replicas *int
	for _, m := range ms {
		p := path + "." + m.key
		switch m.key {
		case "network_mode", "pid", "ipc":
			var v string
			if v, err = stringOf(m.val, p); err == nil {
				if ref, ok := strings.CutPrefix(v, "container:"); ok {
					refs = append(refs, ref)
				} else if name, ok := strings.CutPrefix(v, "service:"); ok {
					shares = append(shares, name)
				}
			}
		case "volumes_from":
			var vs []string
			if vs, err = stringsOf(m.val, p); err == nil {
				for _, v := range vs {
					if rest, ok := strings.CutPrefix(v, "container:"); ok {
						ref, _, _ := strings.Cut(rest, ":")
						refs = append(refs, ref)
					}
				}
			}
		case "external_links":
			var vs []string
			if vs, err = stringsOf(m.val, p); err == nil {
				for _, v := range vs {
					ref, _, _ := strings.Cut(v, ":")
					refs = append(refs, ref)
				}
			}
		case "pull_policy":
			s.PullPolicy, err = stringOf(m.val, p)
		case "image":
			s.Image, err = stringOf(m.val, p)
		case "container_name":
			s.ContainerName, err = stringOf(m.val, p)
		case "labels":
			s.Labels, err = labelsOf(m.val, p)
		case "networks":
			var nets []member
			if nets, err = objectOf(m.val, p); err == nil {
				s.Networks = keysOf(nets)
			}
		case "volumes":
			s.Volumes, err = sourcesOf(m.val, p, "volume")
		case "configs":
			s.Configs, err = sourcesOf(m.val, p, "")
		case "secrets":
			s.Secrets, err = sourcesOf(m.val, p, "")
		case "build":
			s.Build = true
		case "provider":
			s.Provider = true
		case "scale":
			s.Scale, err = countOf(m.val, p)
		case "deploy":
			var section []member
			if section, err = objectOf(m.val, p); err == nil {
				for _, d := range section {
					if d.key == "replicas" {
						replicas, err = countOf(d.val, p+".replicas")
					}
				}
			}
		}
		if err != nil {
			return Service{}, err
		}
	}
	if s.Scale == nil {
		s.Scale = replicas
	}
	s.ContainerRefs, s.Shares = distinct(refs), distinct(shares)
	return s, nil
}

// distinct sorts names and leaves out the empty and the repeated; nil for none.
func distinct(names []string) []string {
	if names = slices.DeleteFunc(names, func(n string) bool { return n == "" }); len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func parseObject(path string, raw json.RawMessage) (Object, error) {
	ms, err := objectOf(raw, path)
	if err != nil {
		return Object{}, err
	}
	o := Object{Keys: keysOf(ms)}
	for _, m := range ms {
		p := path + "." + m.key
		switch m.key {
		case "name":
			o.Name, err = stringOf(m.val, p)
		case "file":
			o.File, err = stringOf(m.val, p)
		case "external":
			o.External, err = boolOf(m.val, p)
		case "labels":
			o.Labels, err = labelsOf(m.val, p)
		}
		if err != nil {
			return Object{}, err
		}
	}
	return o, nil
}

// NetworkHashes is what Compose labels each network with that it makes from
// resolved, the output of `docker compose config --format json`, by its key: the
// label com.docker.compose.config-hash. That output doubles each "$".
func NetworkHashes(resolved []byte) (map[string]string, error) {
	var cfg struct {
		Networks map[string]json.RawMessage `json:"networks"`
	}
	if err := json.Unmarshal(resolved, &cfg); err != nil {
		return nil, fmt.Errorf("compose: read the networks: %w", err)
	}
	hashes := make(map[string]string, len(cfg.Networks))
	for key, raw := range cfg.Networks {
		var b bytes.Buffer
		if err := json.Compact(&b, raw); err != nil {
			return nil, fmt.Errorf("compose: read network %s: %w", key, err)
		}
		sum := sha256.Sum256(bytes.ReplaceAll(b.Bytes(), []byte("$$"), []byte("$")))
		hashes[key] = hex.EncodeToString(sum[:])
	}
	return hashes, nil
}

// sourcesOf returns the sorted, distinct sources that the elements of raw name,
// those of type typ alone when it is not "".
func sourcesOf(raw json.RawMessage, path, typ string) ([]string, error) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, fmt.Errorf("compose: %s must be an array", path)
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(raw, &elems); err != nil {
		return nil, fmt.Errorf("compose: %s: %w", path, err)
	}
	var sources []string
	for i, e := range elems {
		p := fmt.Sprintf("%s[%d]", path, i)
		ms, err := objectOf(e, p)
		if err != nil {
			return nil, err
		}
		var got, source string
		for _, m := range ms {
			switch m.key {
			case "type":
				got, err = stringOf(m.val, p+".type")
			case "source":
				source, err = stringOf(m.val, p+".source")
			}
			if err != nil {
				return nil, err
			}
		}
		if typ == "" || got == typ {
			sources = append(sources, source)
		}
	}
	return distinct(sources), nil
}

// member is one key of a JSON object and its raw value.
type member struct {
	key string
	val json.RawMessage
}

// readObject reads the next value of dec, which must be an object, and returns
// its members in document order. A repeated key is an error. path names the
// object in errors.
func readObject(dec *json.Decoder, path string) ([]member, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("compose: %s: %w", path, err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("compose: %s must be an object", path)
	}
	var ms []member
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("compose: %s: %w", path, err)
		}
		key, _ := kt.(string)
		if seen[key] {
			return nil, fmt.Errorf("compose: duplicate key %q in %s", key, path)
		}
		seen[key] = true
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("compose: %s.%s: %w", path, key, err)
		}
		ms = append(ms, member{key, bytes.TrimSpace(v)})
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("compose: %s: %w", path, err)
	}
	return ms, nil
}

func objectOf(raw json.RawMessage, path string) ([]member, error) {
	return readObject(json.NewDecoder(bytes.NewReader(raw)), path)
}

// entriesOf reads an object whose members are all objects, parsing each with
// parse. An empty object gives a nil map.
func entriesOf[T any](raw json.RawMessage, path string, parse func(path string, raw json.RawMessage) (T, error)) (map[string]T, error) {
	ms, err := objectOf(raw, path)
	if err != nil {
		return nil, err
	}
	var out map[string]T
	for _, m := range ms {
		v, err := parse(path+"."+m.key, m.val)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = make(map[string]T, len(ms))
		}
		out[m.key] = v
	}
	return out, nil
}

// labelsOf reads an object whose values are all strings. An empty object gives
// a nil map.
func labelsOf(raw json.RawMessage, path string) (map[string]string, error) {
	ms, err := objectOf(raw, path)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	for _, m := range ms {
		v, err := stringOf(m.val, path+"."+m.key)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = make(map[string]string, len(ms))
		}
		out[m.key] = v
	}
	return out, nil
}

func stringOf(raw json.RawMessage, path string) (string, error) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", fmt.Errorf("compose: %s must be a string", path)
	}
	return s, nil
}

// stringsOf reads an array whose elements are all strings.
func stringsOf(raw json.RawMessage, path string) ([]string, error) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, fmt.Errorf("compose: %s must be an array", path)
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(raw, &elems); err != nil {
		return nil, fmt.Errorf("compose: %s: %w", path, err)
	}
	out := make([]string, 0, len(elems))
	for i, e := range elems {
		s, err := stringOf(e, fmt.Sprintf("%s[%d]", path, i))
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func boolOf(raw json.RawMessage, path string) (bool, error) {
	switch string(raw) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("compose: %s must be a boolean", path)
}

// countOf reads a number of containers.
func countOf(raw json.RawMessage, path string) (*int, error) {
	n, err := strconv.Atoi(string(raw))
	if err != nil || n < 0 {
		return nil, fmt.Errorf("compose: %s must be a number of containers", path)
	}
	return &n, nil
}

// keysOf returns the keys of ms, sorted; nil for none.
func keysOf(ms []member) []string {
	var keys []string
	for _, m := range ms {
		keys = append(keys, m.key)
	}
	slices.Sort(keys)
	return keys
}
