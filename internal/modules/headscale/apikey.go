package headscale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// keyAD is what the API key is sealed with.
	keyAD = "headscale_server.api_key_ct.1"
	// keyLife is how long an API key works, keyLifeFlag the same for the server's command, and keySpare how much of it is
	// left when it is due for another one.
	keyLife     = 90 * 24 * time.Hour
	keyLifeFlag = "90d"
	keySpare    = 30 * 24 * time.Hour
)

var apiKeyForm = lazyregexp.New(`^hskey-api-([A-Za-z0-9_-]{12})-[A-Za-z0-9_-]{64}$`)

// apiKeyOf reads what the command that makes an API key prints, one JSON string, and returns the key and its prefix.
func apiKeyOf(out []byte) (key, prefix string, ok bool) {
	if json.Unmarshal(out, &key) != nil {
		return "", "", false
	}
	form := apiKeyForm.FindStringSubmatch(key)
	if form == nil {
		return "", "", false
	}
	return key, form[1], true
}

// short holds what a command prints that has little to say.
type short struct{ bytes.Buffer }

func (s *short) Write(p []byte) (int, error) {
	if s.Len()+len(p) > 4<<10 {
		return 0, errors.New("headscale: the command prints more than it should")
	}
	return s.Buffer.Write(p)
}

// makeKey has the server make an API key and records it, sealed, in r. The command needs no older key, so a server whose
// key is lost gets one as well. What it prints reaches no error and no log, since it holds the key.
func (m module) makeKey(ctx context.Context, env core.Env, r *row) error {
	var out short
	code, _, err := m.d.docker.ExecAttach(ctx, containerName,
		dockerapi.ExecCreate{Cmd: []string{"headscale", "apikeys", "create", "--expiration", keyLifeFlag, "--output", "json"}}, nil, &out)
	if err != nil {
		return dockerError("run the command that makes an API key", err)
	}
	if code != 0 {
		return refuse(errcode.HeadscaleNotReady, "the server's command that makes an API key ended with exit status %d", code)
	}
	key, prefix, ok := apiKeyOf(bytes.TrimSpace(out.Bytes()))
	if !ok {
		return refuse(errcode.HeadscaleNotReady, "the server's command that makes an API key printed something else")
	}
	sealed, err := env.Sealer.Seal(keyAD, []byte(key))
	if err != nil {
		return err
	}
	now := env.Clock.Now()
	r.APIKeyCT, r.APIKeyPrefix, r.APIKeyExpires = sealed, prefix, now.Add(keyLife)
	return saveRow(ctx, env.DB, now, r)
}

// soleKey deletes every API key of the server but the one that Darkpanel holds. Whoever took one from a lost host would
// otherwise keep the power over the network.
func (m module) soleKey(ctx context.Context, env core.Env, r *row) error {
	api, err := m.client(env, r)
	if err != nil {
		return err
	}
	keys, err := api.APIKeys(ctx)
	for _, k := range keys {
		if err == nil && k.Prefix != r.APIKeyPrefix {
			err = api.DeleteAPIKey(ctx, k.Prefix)
		}
	}
	return m.answer(ctx, env, r, err)
}
