package platform

import "testing"

func TestAptWords(t *testing.T) {
	const login = "user:hunter2"
	const said = "E: Failed to fetch https://" + login + "@apt.example.com/dists/stable/InRelease  401  Unauthorized\nE: Some index files failed to download."
	const want = "E: Failed to fetch https://[redacted]@apt.example.com/dists/stable/InRelease  401  Unauthorized\nE: Some index files failed to download."
	if got := AptWords(said); got != want {
		t.Errorf("AptWords = %q, want %q", got, want)
	}
}
