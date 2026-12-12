package auth

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/cdobbyn/azure-go-cli/pkg/azure"
)

// Login and logout must never write or delete the Python CLI's files in the
// shared config dir.
func TestLoginLogoutLeavePythonFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AZURE_CONFIG_DIR", dir)
	t.Setenv("AZ_SESSION", "")
	t.Setenv("PATH", "") // no real az for the azure-cli credential to run
	t.Cleanup(func() { azure.SetAuthMode(azure.AuthModeDefault) })
	python := map[string]string{
		"azureProfile.json":              `{"installationId":"x","authMode":"azure-cli"}`,
		"msal_token_cache.json":          `{"python":1}`,
		"msal_http_cache.bin":            "http",
		"service_principal_entries.json": "[]",
	}
	for f, data := range python {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Login(ctx, LoginOptions{UseAzureCLI: true, BrokerMode: BrokerNever}); err == nil {
		t.Fatal("login with no az on PATH succeeded")
	}
	if err := Logout(""); err != nil {
		t.Fatal(err)
	}

	for f, data := range python {
		got, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil || string(got) != data {
			t.Errorf("%s changed: %q, %v", f, got, err)
		}
	}
}
