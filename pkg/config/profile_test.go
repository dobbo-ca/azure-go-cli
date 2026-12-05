package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// testDir points the config dir at a temp dir and clears AZ_SESSION.
func testDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AZURE_CONFIG_DIR", dir)
	t.Setenv("AZ_SESSION", "")
	return dir
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func readCache(t *testing.T, path string) string {
	t.Helper()
	data, err := ReadMSALCache(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLoadStripsBOM(t *testing.T) {
	dir := testDir(t)
	data := append([]byte("\xef\xbb\xbf"), `{"subscriptions":[{"id":"s1"}]}`...)
	if err := os.WriteFile(filepath.Join(dir, "azureProfile-go.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := Load()
	if err != nil || len(p.Subscriptions) != 1 || p.Subscriptions[0].ID != "s1" {
		t.Fatalf("got %+v, %v", p, err)
	}
}

func TestDir(t *testing.T) {
	t.Setenv("AZURE_CONFIG_DIR", "/custom")
	if d, _ := Dir(); d != "/custom" {
		t.Fatalf("got %q", d)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AZURE_CONFIG_DIR", "")
	if d, _ := Dir(); d != filepath.Join(home, ".azure") {
		t.Fatalf("got %q", d)
	}
}

func TestGoFileNames(t *testing.T) {
	dir := testDir(t)
	cases := []struct{ session, profile, cache string }{
		{"", "azureProfile-go.json", "msal_token_cache-go" + msalCacheExt},
		{"foo", "azureProfile-go-foo.json", "msal_token_cache-go-foo" + msalCacheExt},
	}
	for _, c := range cases {
		t.Setenv("AZ_SESSION", c.session)
		p, err := GetConfigPath()
		if err != nil || p != filepath.Join(dir, c.profile) {
			t.Errorf("session %q: profile %q, %v", c.session, p, err)
		}
		m, err := MSALCachePath()
		if err != nil || m != filepath.Join(dir, c.cache) {
			t.Errorf("session %q: cache %q, %v", c.session, m, err)
		}
	}
	for _, bad := range []string{"a/b", `a\b`, "../x"} {
		t.Setenv("AZ_SESSION", bad)
		if _, err := GetConfigPath(); err == nil {
			t.Errorf("AZ_SESSION %q: want error", bad)
		}
	}
}

const goProfile = `{"subscriptions":[{"id":"s1","isDefault":true}],"authenticationRecord":{"homeAccountId":"h","version":"1.0"}}`

func TestMigrateGoShapedProfile(t *testing.T) {
	dir := testDir(t)
	writeFile(t, filepath.Join(dir, "azureProfile.json"), goProfile)
	writeFile(t, filepath.Join(dir, "msal_token_cache.json"), `{"cache":1}`)

	p, err := Load()
	if err != nil || len(p.Subscriptions) != 1 {
		t.Fatalf("got %+v, %v", p, err)
	}
	if got := readCache(t, filepath.Join(dir, "msal_token_cache-go"+msalCacheExt)); got != `{"cache":1}` {
		t.Fatalf("cache not copied: %q", got)
	}

	// Logout removes only the copies, and a later load does not copy again.
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("logout undone by a second migration")
	}
	if readFile(t, filepath.Join(dir, "azureProfile.json")) != goProfile ||
		readFile(t, filepath.Join(dir, "msal_token_cache.json")) != `{"cache":1}` {
		t.Fatal("legacy files changed")
	}
}

func TestMigrateAzureCLIModeSkipsCache(t *testing.T) {
	dir := testDir(t)
	writeFile(t, filepath.Join(dir, "azureProfile.json"), `{"subscriptions":[],"authMode":"azure-cli"}`)
	writeFile(t, filepath.Join(dir, "msal_token_cache.json"), `{"python":1}`)
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "msal_token_cache-go"+msalCacheExt)); !os.IsNotExist(err) {
		t.Fatalf("Python's cache copied in azure-cli mode: %v", err)
	}
}

func TestMigrateSkipsPythonProfile(t *testing.T) {
	dir := testDir(t)
	writeFile(t, filepath.Join(dir, "azureProfile.json"), `{"installationId":"x","subscriptions":[{"id":"s1"}]}`)
	writeFile(t, filepath.Join(dir, "msal_token_cache.json"), `{"python":1}`)
	if _, err := Load(); err == nil {
		t.Fatal("Python profile was migrated")
	}
	for _, f := range []string{"azureProfile-go.json", "msal_token_cache-go" + msalCacheExt} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s created: %v", f, err)
		}
	}
}

// Python keeps unknown keys, so a profile it took over can still hold ours.
func TestMigrateSkipsPythonTakenOverProfile(t *testing.T) {
	dir := testDir(t)
	writeFile(t, filepath.Join(dir, "azureProfile.json"), `{"installationId":"x","subscriptions":[],"authenticationRecord":{"homeAccountId":"h","version":"1.0"}}`)
	if _, err := Load(); err == nil {
		t.Fatal("Python profile was migrated")
	}
}

func TestMigrateSession(t *testing.T) {
	dir := testDir(t)
	t.Setenv("AZ_SESSION", "foo")
	writeFile(t, filepath.Join(dir, "azureProfile-foo.json"), goProfile)
	writeFile(t, filepath.Join(dir, "msal_token_cache-foo.json"), `{"cache":1}`)
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := readCache(t, filepath.Join(dir, "msal_token_cache-go-foo"+msalCacheExt)); got != `{"cache":1}` {
		t.Fatalf("cache not copied: %q", got)
	}
}

// Save and Delete must never write or delete the Python CLI's files.
func TestSaveDeleteLeavePythonFiles(t *testing.T) {
	dir := testDir(t)
	python := map[string]string{
		"azureProfile.json":              `{"installationId":"x"}`,
		"msal_token_cache.json":          `{"python":1}`,
		"msal_token_cache.bin":           "bin",
		"msal_http_cache.bin":            "http",
		"service_principal_entries.json": "[]",
		"service_principal_entries.bin":  "bin",
	}
	for f, data := range python {
		writeFile(t, filepath.Join(dir, f), data)
	}
	if err := Save(&Profile{Subscriptions: []Subscription{{ID: "s1"}}}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "msal_token_cache-go.json"), `{"go":1}`)
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"azureProfile-go.json", "msal_token_cache-go" + msalCacheExt} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s not removed: %v", f, err)
		}
	}
	for f, data := range python {
		if got := readFile(t, filepath.Join(dir, f)); got != data {
			t.Errorf("%s changed: %q", f, got)
		}
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := testDir(t)
	path := filepath.Join(dir, "sub", "f.json")
	for _, data := range []string{"one", "two"} {
		if err := WriteFileAtomic(path, []byte(data)); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, path); got != data {
			t.Fatalf("got %q", got)
		}
	}
	// Windows has no Unix permission bits; Go reports 0666 there.
	if fi, _ := os.Stat(path); runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("temp file left behind: %v", entries)
	}
}
