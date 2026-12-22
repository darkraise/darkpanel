package cloudflare

import (
	"context"
	"net/http"
	"testing"

	"github.com/darkraise/darkpanel/internal/controller/cloud/cloudfake"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// TestDNSBareDeleteAnswer: Cloudflare documents the answer to a deletion as
// the id alone. That counts as done, for the records of tunnel host names
// too, and nothing less does.
func TestDNSBareDeleteAnswer(t *testing.T) {
	ctx := context.Background()
	w := hrNew(t)
	w.srv.BareDeletes(true)
	if _, err := w.def.Handler.Apply(ctx, w.h.env("01J00000000000000000000002"), hrIn); err != nil || len(w.records(t)) != 0 {
		t.Errorf("a tunnel host name: %v, the fake holds %d records", err, len(w.records(t)))
	}

	for name, body := range map[string]string{
		"no id":               `{"result":{}}`,
		"no result":           `{}`,
		"a failure beside it": `{"success":false,"errors":[{"code":1234,"message":"x"}],"result":{"id":"r1"}}`,
	} {
		raw, a := apRaw(t)
		raw.Fail(http.MethodDelete, "/zones/z1/dns_records/r1", cloudfake.Fault{Status: 200, Body: body})
		if err := a.DeleteDNSRecord(ctx, "z1", "r1"); err == nil {
			t.Errorf("%s: %s counts as done", name, body)
		}
	}
	raw, a := apRaw(t)
	raw.Fail(http.MethodPost, "/accounts/"+apAccount+"/cfd_tunnel", cloudfake.Fault{Status: 200, Body: `{"result":{"id":"t1"}}`})
	_, err := a.CreateTunnel(ctx, "n")
	_ = apWantCode(t, err, errcode.CloudUncertainOutcome)
}
