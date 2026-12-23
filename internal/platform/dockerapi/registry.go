package dockerapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
)

// RegistryAuth is a sign-in to a registry. ServerAddress is the registry's
// host with its port, https://index.docker.io/v1/ for Docker Hub. The zero
// value sends none.
type RegistryAuth struct{ Username, Password, ServerAddress string }

// String keeps the sign-in out of what %v and %s make of it, which the text log
// writes too. %#v and JSON show it.
func (RegistryAuth) String() string { return "[redacted]" }

// wire is the sign-in as the Engine reads it.
func (a RegistryAuth) wire() map[string]string {
	return map[string]string{"username": a.Username, "password": a.Password, "serveraddress": a.ServerAddress}
}

// header is the value of X-Registry-Auth.
func (a RegistryAuth) header() string {
	b, _ := json.Marshal(a.wire())
	return base64.URLEncoding.EncodeToString(b)
}

// CheckAuth has the daemon ask the registry of auth whether it takes the
// sign-in. Some registries take every one. The text of its error is the
// registry's, which may repeat the password: neither show nor log it.
func (c *Client) CheckAuth(ctx context.Context, auth RegistryAuth) error {
	_, err := c.call(ctx, request{method: http.MethodPost, path: "/auth", body: auth.wire()}, nil)
	return err
}
