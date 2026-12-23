package dockerapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestRegistryAuthSent(t *testing.T) {
	auth := RegistryAuth{Username: "acme-bot", Password: `pa"ss>wörd`, ServerAddress: "ghcr.io"} //nolint:gosec // G101: made up
	want := map[string]string{"username": auth.Username, "password": auth.Password, "serveraddress": auth.ServerAddress}
	sent := map[string]http.Header{}
	var body map[string]string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1.49/auth", func(w http.ResponseWriter, r *http.Request) {
		sent["auth"], body = r.Header, nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"IdentityToken":"t0ken","Status":"Login Succeeded"}`)
	})
	mux.HandleFunc("POST /v1.49/images/create", func(_ http.ResponseWriter, r *http.Request) { sent["pull"] = r.Header })
	mux.HandleFunc("GET /v1.49/distribution/", func(w http.ResponseWriter, r *http.Request) {
		sent["inspect"] = r.Header
		_, _ = io.WriteString(w, `{"Descriptor":{"digest":"sha256:feed"}}`)
	})
	c := newFakeDaemon(t, "1.49", mux)
	ctx := t.Context()

	for _, a := range []RegistryAuth{auth, {}} {
		s, err := c.PullImage(ctx, "ghcr.io/acme/app:1", a)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		if _, err := c.DistributionInspect(ctx, "ghcr.io/acme/app:1", a); err != nil {
			t.Fatal(err)
		}
		for _, call := range []string{"pull", "inspect"} {
			values, ok := sent[call]["X-Registry-Auth"]
			if a == (RegistryAuth{}) {
				if ok {
					t.Errorf("%s without a sign-in sent X-Registry-Auth %q", call, values)
				}
				continue
			}
			var got map[string]string
			raw, err := base64.URLEncoding.DecodeString(strings.Join(values, ""))
			if err == nil {
				err = json.Unmarshal(raw, &got)
			}
			if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s sent the sign-in %v (%v), want %v", call, got, err, want)
			}
		}
	}

	if err := c.CheckAuth(ctx, auth); err != nil || fmt.Sprint(body) != fmt.Sprint(want) {
		t.Errorf("CheckAuth = %v with the body %v, want none and %v", err, body, want)
	}
	if v, ok := sent["auth"]["X-Registry-Auth"]; ok {
		t.Errorf("CheckAuth sent X-Registry-Auth %q beside its body", v)
	}
	for _, format := range []string{"%v", "%+v", "%s"} {
		if got := fmt.Sprintf(format, auth); got != "[redacted]" {
			t.Errorf("a sign-in printed with %s reads %q", format, got)
		}
	}
}

func TestRegistryCheckAuthFailure(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1.49/auth", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"Get \"https://ghcr.io/v2/\": denied: denied"}`)
	})
	err := newFakeDaemon(t, "1.49", mux).CheckAuth(t.Context(), RegistryAuth{Username: "acme", Password: "wrong", ServerAddress: "ghcr.io"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != 500 {
		t.Fatalf("CheckAuth = %v, want the daemon's 500", err)
	}
}
