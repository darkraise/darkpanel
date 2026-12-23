package fake

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// TestServeFake serves an account with the domain example.com over TLS, until it is interrupted or terminated, for a
// real controller in a lab: there /etc/hosts leads api.cloudflare.com to it, and the system trusts the authority of its
// certificate. Its binary runs where Go is not installed:
//
//	go test -c -o fake.test ./internal/modules/cloudflare/fake
//	DARKPANEL_SERVE_FAKE=0.0.0.0:443 DARKPANEL_SERVE_CERT=cert.pem DARKPANEL_SERVE_KEY=key.pem \
//	  ./fake.test -test.run '^TestServeFake$' -test.timeout 0
func TestServeFake(t *testing.T) {
	addr := os.Getenv("DARKPANEL_SERVE_FAKE")
	if addr == "" {
		t.Skip("serves the fake for a lab; set DARKPANEL_SERVE_FAKE to the address")
	}
	s := New(t)
	zone := s.AddZone("example.com")
	s.AddRecord(zone, Record{Type: "A", Name: "example.com", Content: "203.0.113.10"})
	s.AddRecord(zone, Record{Type: "MX", Name: "example.com", Content: "mail.example.net", Priority: 10})
	plain, err := url.Parse(s.URL())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Addr: addr, Handler: httputil.NewSingleHostReverseProxy(plain), ReadHeaderTimeout: 10 * time.Second}
	ended := make(chan error, 1)
	go func() {
		ended <- srv.ListenAndServeTLS(os.Getenv("DARKPANEL_SERVE_CERT"), os.Getenv("DARKPANEL_SERVE_KEY"))
	}()
	t.Cleanup(func() { _ = srv.Close() })
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)

	fmt.Printf("serving %s, account %s, token %s\n", addr, AccountID, Token)
	select {
	case <-stop:
	case err := <-ended:
		t.Fatal(err)
	}
}
