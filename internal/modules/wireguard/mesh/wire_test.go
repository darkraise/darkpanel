package mesh

import (
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/schema"
)

func TestNames(t *testing.T) {
	for _, s := range []string{"a", "office", "web-2", "a1", "twelve-chars"} {
		if !ValidName(s) {
			t.Errorf("%q is refused", s)
		}
		if n := Interface(s); len(n) > 15 {
			t.Errorf("the interface %q is longer than the kernel takes", n)
		}
	}
	for _, s := range []string{"", "-a", "a-", "1a", "Office", "of fice", "of.fice", "of/fice", "office\n", "thirteenchars", "../etc"} {
		if ValidName(s) {
			t.Errorf("%q is taken", s)
		}
	}
}

// applied is an input of wireguard.interface.apply as the controller sends it.
const applied = `{"network":"01JFR9B3T5Y6K7M8N9P0QRSTVW","name":"office","revision":"5f1c","address":"10.83.7.1/24","port":51820,"mtu":1420,"peers":[
	{"name":"web-2","publicKey":"3p7bfXt9wbTTW2HC7OQ1Nz+DQ8hbeGdNrfx+FG+IK08=","address":"10.83.7.2","endpoint":"[2001:db8::7]:51820","keepalive":25},
	{"name":"phone","publicKey":"hSDwCYkwp1R0i33ctD73Wg2/Og0mOBr066SpjqqbTmo=","address":"10.83.7.130"}]}`

// TestInterfaceApplyInput: the host's side of the module takes nothing that
// could name another file or unit, or let a peer in with more than its own
// address.
func TestInterfaceApplyInput(t *testing.T) {
	v := schema.NewValidator()
	def := core.ActionDef{Spec: core.ActionSpec{Name: "wireguard.interface.apply", Version: 1}, InputType: reflect.TypeFor[InterfaceApplyInput]()}
	if err := v.ValidateInput(def, json.RawMessage(applied)); err != nil {
		t.Fatalf("the controller's input: %v", err)
	}
	var in InterfaceApplyInput
	if err := json.Unmarshal([]byte(applied), &in); err != nil {
		t.Fatal(err)
	}
	if in.Address != netip.MustParsePrefix("10.83.7.1/24") || len(in.Peers) != 2 || in.Peers[0].Endpoint != netip.MustParseAddrPort("[2001:db8::7]:51820") ||
		in.Peers[1].Endpoint.IsValid() || in.Peers[1].Keepalive != 0 {
		t.Errorf("read as %+v", in)
	}
	peer := `{"name":"x","publicKey":"3p7bfXt9wbTTW2HC7OQ1Nz+DQ8hbeGdNrfx+FG+IK08=","address":"10.83.7.9"},`
	for name, change := range map[string][2]string{
		"/name":                {`"office"`, `"../office"`},
		"/network":             {`"01JFR9B3T5Y6K7M8N9P0QRSTVW"`, `"office"`},
		"/address":             {`"10.83.7.1/24"`, `"10.83.7.1"`},
		"/port":                {`"port":51820`, `"port":22`},
		"/mtu":                 {`"mtu":1420`, `"mtu":1500`},
		"/peers/1/address":     {`"10.83.7.130"`, `"0.0.0.0/0"`},
		"/peers/1/publicKey":   {`"hSDwCYkwp1R0i33ctD73Wg2/Og0mOBr066SpjqqbTmo="`, `"none"`},
		"/peers/1/allowed":     {`"address":"10.83.7.130"`, `"address":"10.83.7.130","allowed":["0.0.0.0/0"]`},
		"/peers/0/endpoint":    {`"[2001:db8::7]:51820"`, `"web-2.example.com:51820"`},
		"/revision":            {`"5f1c"`, `""`},
		"/peers (163 at most)": {`"peers":[`, `"peers":[` + strings.Repeat(peer, 162)},
	} {
		raw := strings.Replace(applied, change[0], change[1], 1)
		err := v.ValidateInput(def, json.RawMessage(raw))
		var e *errcode.Error
		path, _, _ := strings.Cut(name, " ")
		if !errors.As(err, &e) || len(e.Fields) != 1 || e.Fields[0].Path != path {
			t.Errorf("%s: %v, want it refused there", name, err)
		}
	}
}
