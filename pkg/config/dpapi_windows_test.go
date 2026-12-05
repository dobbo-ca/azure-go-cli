package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestMSALCacheEncrypted(t *testing.T) {
	dir := testDir(t)
	path, err := MSALCachePath()
	if err != nil || path != filepath.Join(dir, "msal_token_cache-go.bin") {
		t.Fatalf("got %q, %v", path, err)
	}
	secret := []byte(`{"RefreshToken":{"secret":"rt"}}`)
	if err := WriteMSALCache(path, secret); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte("rt")) {
		t.Fatalf("cache is not encrypted at rest: %q, %v", raw, err)
	}
	if got := readCache(t, path); got != string(secret) {
		t.Fatalf("round trip: got %q", got)
	}
}

// A plaintext cache from an earlier version is encrypted and then removed.
func TestPlainCacheEncrypted(t *testing.T) {
	dir := testDir(t)
	plain := filepath.Join(dir, "msal_token_cache-go.json")
	writeFile(t, plain, `{"cache":1}`)
	path, err := MSALCachePath()
	if err != nil {
		t.Fatal(err)
	}
	if got := readCache(t, path); got != `{"cache":1}` {
		t.Fatalf("got %q", got)
	}
	if _, err := os.Stat(plain); !os.IsNotExist(err) {
		t.Fatalf("plaintext cache kept: %v", err)
	}
}
