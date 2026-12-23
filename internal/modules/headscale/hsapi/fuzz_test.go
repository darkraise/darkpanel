package hsapi

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// FuzzAnswer: whatever a server answers, the client does not panic, and of a refusal a person sees one short line.
func FuzzAnswer(f *testing.F) {
	for _, s := range []string{
		`{"nodes":[{"id":"1","nodeKey":"nodekey:7c","ipAddresses":["100.64.0.1"],"name":"laptop","user":{"id":"1","name":"alice"},"expiry":"0001-01-01T00:00:00Z","givenName":"laptop","tags":[]}]}`,
		`{"preAuthKeys":[{"user":null,"id":"2","key":"hskey-auth-apKW9v2fAnKC-***","expiration":"2027-01-02T03:04:05.500Z","aclTags":["tag:server"]}]}`,
		`{"apiKeys":[{"id":"1","prefix":"hskey-api-exHNti6Fid18-***","expiration":"2027-03-23T13:46:27Z"}]}`,
		`{"code":2,"message":"loading ACL from database: acl policy not found","details":[]}`,
		`{"code":2,"message":"node not found in registration cache","details":[]}`, "{\"message\":\"a\\u0000b\\nc\"}", `Unauthorized`, `null`,
		`{"version":"v0.29.9","publicKey":"mkey:` + strings.Repeat("0a", 32) + `"}`, "{\"version\":\"0.29.9\\u001b[2J\\n\",\"publicKey\":\"mkey:x\"}",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, answer []byte) {
		var nodes struct{ Nodes []nodeJSON }
		if decode(answer, &nodes) == nil {
			for _, n := range nodes.Nodes {
				if got := n.node(); got.User != "" && len(got.Tags) > 0 {
					t.Errorf("a device of %q with the tags %q", got.User, got.Tags)
				}
			}
		}
		var keys struct{ PreAuthKeys []keyJSON }
		if decode(answer, &keys) == nil {
			for _, k := range keys.PreAuthKeys {
				if got := k.key(); len(got.Prefix) > len("hskey-auth-")+12 {
					t.Errorf("%q shows more of a key than its first characters", got.Prefix)
				}
			}
		}
		var id Identity
		if decode(answer, &id) == nil {
			if got, err := id.checked(); err == nil && (len(got.Version) > 14 || len(got.PublicKey) != 69 || strings.ContainsFunc(got.Version+got.PublicKey, func(r rune) bool { return r < '.' || r > 'y' })) {
				t.Errorf("the server is taken for %+v", got)
			}
		}
		err := refusal(answer)
		var coded *errcode.Error
		if !errors.As(err, &coded) || !Answered(err) {
			t.Fatalf("the refusal is %v, want one with a code that the server gave", err)
		}
		if d := coded.Detail; d == "" || !utf8.ValidString(d) || utf8.RuneCountInString(d) > maxLine || strings.ContainsFunc(d, unicode.IsControl) {
			t.Errorf("a person sees %q", d)
		}
		if !json.Valid(answer) && coded.Code != errcode.HeadscaleRefused {
			t.Errorf("an answer that is no JSON is %s", coded.Code)
		}
	})
}
