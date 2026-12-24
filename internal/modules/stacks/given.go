package stacks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// givenLabel is the label of the role key that given fingerprints values under.
const givenLabel = "stacks.given/v1"

// givenChange is what a plan calls a value of given that changed.
const givenChange = "the value of a config or secret"

// givenUse is the name under which a service is given a config or a secret.
type givenUse string

// UnmarshalJSON reads both forms that Compose has for it: the name alone, and
// an object with it as the source.
func (u *givenUse) UnmarshalJSON(b []byte) error {
	var long struct {
		Source string `json:"source"`
	}
	if json.Unmarshal(b, (*string)(u)) == nil {
		return nil
	}
	err := json.Unmarshal(b, &long)
	*u = givenUse(long.Source)
	return err
}

// given has a keyed fingerprint of the values that each service of cfg gets as
// its configs and secrets, for those it gets as a value and not as a file.
// Compose copies such a value into a container it makes and leaves it out of
// the hash by which it recreates one. values are the stack's env values, since
// cfg has only the name of a variable there.
func given(key, cfg []byte, values map[string]string) (map[string]string, error) {
	type object struct {
		File        string `json:"file"`
		Content     string `json:"content"`
		Environment string `json:"environment"`
	}
	var doc struct {
		Services map[string]struct {
			Configs []givenUse `json:"configs"`
			Secrets []givenUse `json:"secrets"`
		} `json:"services"`
		Configs map[string]object `json:"configs"`
		Secrets map[string]object `json:"secrets"`
	}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		return nil, fmt.Errorf("stacks: read the configs and secrets of the configuration: %w", err)
	}
	out := map[string]string{}
	for name, s := range doc.Services {
		var got [][]string
		add := func(kind string, uses []givenUse, objects map[string]object) {
			for _, u := range uses {
				if o := objects[string(u)]; o.File == "" {
					got = append(got, []string{kind, string(u), o.Content, o.Environment, values[o.Environment]})
				}
			}
		}
		add("config", s.Configs, doc.Configs)
		add("secret", s.Secrets, doc.Secrets)
		if len(got) == 0 {
			continue
		}
		b, _ := json.Marshal(got)
		m := hmac.New(sha256.New, key)
		m.Write(b)
		out[name] = hex.EncodeToString(m.Sum(nil))
	}
	return out, nil
}

// givenNow is given of cfg with the values stack name has stored, and was what
// its containers were given.
func givenNow(ctx context.Context, env core.Env, name string, cfg []byte) (now, was map[string]string, err error) {
	values, err := storedEnv(ctx, env, name)
	if err != nil {
		return nil, nil, err
	}
	if now, err = given(env.Sealer.Derive(givenLabel), cfg, values); err != nil {
		return nil, nil, err
	}
	var text string
	if err := env.DB.Read().QueryRowContext(ctx, "SELECT given_json FROM stacks_stacks WHERE name = ?", name).Scan(&text); err != nil {
		return nil, nil, fmt.Errorf("stacks: read what the containers of %s were given: %w", name, err)
	}
	if err := json.Unmarshal([]byte(text), &was); err != nil {
		return nil, nil, fmt.Errorf("stacks: read what the containers of %s were given: %w", name, err)
	}
	return now, was, nil
}

func saveGiven(ctx context.Context, env core.Env, name string, now map[string]string) error {
	b, _ := json.Marshal(now)
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE stacks_stacks SET given_json = ? WHERE name = ?", string(b), name)
		return err
	}); err != nil {
		return fmt.Errorf("stacks: record what the containers of %s are given: %w", name, err)
	}
	return nil
}

// renewal is what an up of a stack does about the values its services are given.
type renewal struct {
	Anew []string // the services whose containers have to be made anew
	now  map[string]string
}

// renew is the renewal of an up of cfg. It forgets what the containers of Anew
// were given, so that whatever comes of this up, the next one makes them anew
// too, until done records it.
func (m module) renew(ctx context.Context, env core.Env, st stackCtx, cfg []byte) (renewal, error) {
	now, was, err := givenNow(ctx, env, st.name, cfg)
	if err != nil {
		return renewal{}, err
	}
	if len(now) == 0 {
		return renewal{now: now}, nil
	}
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: projectFilter(st.name)})
	if err != nil {
		return renewal{}, dockerFailure("list", "the containers of project "+st.name, err)
	}
	r := renewal{now: now}
	for _, name := range slices.Sorted(maps.Keys(now)) {
		if now[name] == was[name] {
			continue
		}
		delete(was, name)
		if slices.ContainsFunc(list, func(c dockerapi.ContainerSummary) bool {
			return c.Labels[projectLabel] == st.name && c.Labels[serviceLabel] == name
		}) {
			r.Anew = append(r.Anew, name)
		}
	}
	return r, saveGiven(ctx, env, st.name, was)
}

// done records that the containers of st were given the values of r.
func (r renewal) done(ctx context.Context, env core.Env, st stackCtx) error {
	return saveGiven(context.WithoutCancel(ctx), env, st.name, r.now)
}

// markGiven adds a key to each service of old whose containers cfg gives
// another value than they have.
func markGiven(ctx context.Context, env core.Env, name string, cfg []byte, old map[string]map[string]json.RawMessage) error {
	now, was, err := givenNow(ctx, env, name, cfg)
	if err != nil {
		return err
	}
	for service, value := range now {
		s, ok := old[service]
		switch before, known := was[service]; {
		case !ok || before == value:
		case known:
			s[givenChange] = nil
		default:
			s["perhaps "+givenChange] = nil
		}
	}
	return nil
}
