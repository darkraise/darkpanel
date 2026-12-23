package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"testing"
)

// startGrowthLimit is how far the scripts loaded at start may grow past the
// recorded baseline, gzipped.
const startGrowthLimit = 30 * 1024

// dnsLimit is how large the chunk of the DNS pages may be, gzipped.
const dnsLimit = 18 * 1024

var (
	// mainScript finds the entry chunk index.html loads.
	mainScript = regexp.MustCompile(`<script[^>]+src="/(assets/index-[^"]+\.js)"`)
	// preloadScript finds the chunks index.html names for the entry's imports.
	preloadScript = regexp.MustCompile(`<link rel="modulepreload"[^>]+href="/(assets/[^"]+\.js)"`)
	// staticImport finds the chunks a chunk imports. A lazy chunk is import("./x.js"), which it leaves out.
	staticImport = regexp.MustCompile(`\b(?:import|from)\s*"\./([^"]+\.js)"`)
	// lazyTexts name one text each of pages that load only when they are opened.
	lazyTexts = []string{"About the security check", "Hosts with critical or high findings", "This domain does not use Cloudflare name servers yet", "No Headscale server"}
)

// TestMainBundleSize keeps the scripts a browser loads at start, the main
// chunk and everything it imports, within the baseline plus the growth limit,
// and keeps xterm and the pages of lazyTexts in chunks of their own. It counts
// them together because the bundler moves shared code between the main chunk and
// its imports.
func TestMainBundleSize(t *testing.T) {
	index, err := fs.ReadFile(Dist, "dist/index.html")
	if err != nil {
		if os.Getenv("DARKPANEL_REQUIRE_UI") == "1" {
			t.Fatalf("no built web UI: %v", err)
		}
		t.Skip("no built web UI; set DARKPANEL_REQUIRE_UI=1 to require one")
	}
	m := mainScript.FindSubmatch(index)
	if m == nil {
		t.Fatal("index.html loads no assets/index-*.js chunk")
	}
	raw, err := os.ReadFile("bundle-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	var baseline struct {
		StartGzipBytes int `json:"startGzipBytes"`
	}
	if err := json.Unmarshal(raw, &baseline); err != nil || baseline.StartGzipBytes <= 0 {
		t.Fatalf("bundle-baseline.json holds no startGzipBytes: %v", err)
	}

	files := []string{string(m[1])}
	for _, p := range preloadScript.FindAllSubmatch(index, -1) {
		files = append(files, string(p[1]))
	}
	seen := map[string]bool{}
	total := 0
	for len(files) > 0 {
		name := files[0]
		files = files[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		chunk, err := fs.ReadFile(Dist, "dist/"+name)
		if err != nil {
			t.Fatal(err)
		}
		size := gzipSize(t, chunk)
		total += size
		t.Logf("%s: %d bytes gzipped", name, size)
		for _, marker := range []string{"@xterm", "xterm-helper-textarea"} {
			if bytes.Contains(chunk, []byte(marker)) {
				t.Errorf("%s, loaded at start, holds xterm (%q); xterm belongs in the console's lazy chunk", name, marker)
			}
		}
		for _, text := range lazyTexts {
			if bytes.Contains(chunk, []byte(text)) {
				t.Errorf("%s, loaded at start, holds %q; its page belongs in a lazy chunk", name, text)
			}
		}
		for _, i := range staticImport.FindAllSubmatch(chunk, -1) {
			files = append(files, "assets/"+string(i[1]))
		}
	}
	chunks, err := fs.Glob(Dist, "dist/assets/*.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range lazyTexts {
		if !slices.ContainsFunc(chunks, func(name string) bool {
			chunk, err := fs.ReadFile(Dist, name)
			return err == nil && bytes.Contains(chunk, []byte(text))
		}) {
			t.Errorf("no script holds %q any more; name another text of its page", text)
		}
	}
	t.Logf("%d scripts at start: %d bytes gzipped", len(seen), total)
	if limit := baseline.StartGzipBytes + startGrowthLimit; total > limit {
		t.Errorf("the %d scripts loaded at start are %d bytes gzipped, over the limit %d (baseline %d + %d)", len(seen), total, limit, baseline.StartGzipBytes, startGrowthLimit)
	}
}

// TestDNSBundleSize keeps the DNS pages in one chunk of their own, within its limit.
func TestDNSBundleSize(t *testing.T) {
	chunks, err := fs.Glob(Dist, "dist/assets/dns-pages-*.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(Dist, "dist/index.html"); err != nil && os.Getenv("DARKPANEL_REQUIRE_UI") != "1" {
		t.Skip("no built web UI; set DARKPANEL_REQUIRE_UI=1 to require one")
	}
	if len(chunks) != 1 {
		t.Fatalf("the DNS pages are in the chunks %q, not in one", chunks)
	}
	chunk, err := fs.ReadFile(Dist, chunks[0])
	if err != nil {
		t.Fatal(err)
	}
	size := gzipSize(t, chunk)
	t.Logf("%s: %d bytes gzipped", chunks[0], size)
	if size > dnsLimit {
		t.Errorf("%s is %d bytes gzipped, over the limit %d", chunks[0], size, dnsLimit)
	}
}

func gzipSize(t *testing.T, b []byte) int {
	t.Helper()
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	_, _ = w.Write(b)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return gz.Len()
}
