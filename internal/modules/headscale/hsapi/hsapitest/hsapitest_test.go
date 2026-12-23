package hsapitest_test

import (
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi/fake"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi/hsapitest"
)

func TestFake(t *testing.T) {
	s := fake.New()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	hsapitest.Run(t, srv.URL, s.NewAPIKey(time.Hour))
}

// TestServer runs where HEADSCALE_TEST_URL and HEADSCALE_TEST_KEY name a new server of the pinned release.
func TestServer(t *testing.T) {
	base, key := os.Getenv("HEADSCALE_TEST_URL"), os.Getenv("HEADSCALE_TEST_KEY")
	if base == "" || key == "" {
		t.Skip("HEADSCALE_TEST_URL and HEADSCALE_TEST_KEY name no server")
	}
	hsapitest.Run(t, base, key)
}
