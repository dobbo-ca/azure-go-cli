package credplugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("loadFixture(%s): %v", name, err)
	}
	return data
}

func TestConvert_LegacyAzureAuthProvider(t *testing.T) {
	in := loadFixture(t, "legacy_azure_input.yaml")
	want := loadFixture(t, "legacy_azure_expected.yaml")

	got, changed, err := Convert(in, ConvertOptions{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if !changed {
		t.Fatal("changed=false, want true")
	}
	if string(got) != string(want) {
		t.Errorf("output mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestConvert_ExistingKubeloginExec(t *testing.T) {
	in := loadFixture(t, "kubelogin_exec_input.yaml")
	want := loadFixture(t, "kubelogin_exec_expected.yaml")

	got, changed, err := Convert(in, ConvertOptions{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if !changed {
		t.Fatal("changed=false, want true")
	}
	if string(got) != string(want) {
		t.Errorf("output mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestConvert_MultiUser_OnlyAADUserRewritten(t *testing.T) {
	in := loadFixture(t, "multi_user_input.yaml")
	want := loadFixture(t, "multi_user_expected.yaml")
	got, changed, err := Convert(in, ConvertOptions{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if !changed {
		t.Fatal("changed=false, want true")
	}
	if string(got) != string(want) {
		t.Errorf("output mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestConvert_AdminOnly_Unchanged(t *testing.T) {
	in := loadFixture(t, "admin_only.yaml")
	got, changed, err := Convert(in, ConvertOptions{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if changed {
		t.Errorf("changed=true, want false")
	}
	if string(got) != string(in) {
		t.Errorf("admin-only kubeconfig should be returned byte-for-byte unchanged when changed=false")
	}
}

func TestConvert_AlreadyConverted_Unchanged(t *testing.T) {
	in := loadFixture(t, "already_converted.yaml")
	got, changed, err := Convert(in, ConvertOptions{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if changed {
		t.Errorf("changed=true, want false")
	}
	if string(got) != string(in) {
		t.Errorf("already-converted kubeconfig should be returned byte-for-byte unchanged")
	}
}

func TestConvert_MalformedYAML(t *testing.T) {
	_, _, err := Convert([]byte("not: valid: yaml: ::"), ConvertOptions{})
	if err == nil {
		t.Fatal("want parse error, got nil")
	}
}

func TestConvert_AbsolutePath(t *testing.T) {
	in := loadFixture(t, "legacy_azure_input.yaml")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	got, changed, err := Convert(in, ConvertOptions{AbsolutePath: true})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if !changed {
		t.Fatal("changed=false, want true")
	}
	if !strings.Contains(string(got), "command: "+exe) {
		t.Errorf("absolute-path output should contain %q\noutput:\n%s", "command: "+exe, got)
	}
	if strings.Contains(string(got), "command: az\n") {
		t.Errorf("absolute-path output should not contain bare `command: az`\noutput:\n%s", got)
	}
}

func TestConvert_NonUserKubeloginModes_Unchanged(t *testing.T) {
	base := string(loadFixture(t, "kubelogin_exec_input.yaml"))
	for _, login := range []string{
		"- --login\n      - spn",
		"- -l\n      - msi",
		"- --login=workloadidentity",
		"- --login\n      - azurepipelines",
		"- -lspn",
		"- --login\n      - devicecode\n      - --login\n      - spn", // pflag: last wins
	} {
		in := []byte(strings.Replace(base, "- --login\n      - azurecli", login, 1))
		if string(in) == base {
			t.Fatalf("fixture substitution failed for %q", login)
		}
		got, changed, err := Convert(in, ConvertOptions{})
		if err != nil {
			t.Fatalf("Convert(%q): %v", login, err)
		}
		if changed || string(got) != string(in) {
			t.Errorf("%q: changed=%v, want the entry left unchanged", login, changed)
		}
	}
}

func TestLoginMode(t *testing.T) {
	args := func(a ...interface{}) map[string]interface{} { return map[string]interface{}{"args": a} }
	for _, tc := range []struct {
		exec map[string]interface{}
		want string
	}{
		{args("get-token"), ""},
		{args("get-token", "-l", "azurecli"), "azurecli"},
		{args("get-token", "-l=msi"), "msi"},
		{args("get-token", "--server-id", "x"), ""},
		{map[string]interface{}{
			"args": []interface{}{"get-token"},
			"env":  []interface{}{map[string]interface{}{"name": "AAD_LOGIN_METHOD", "value": "workloadidentity"}},
		}, "workloadidentity"},
	} {
		if got := loginMode(tc.exec); got != tc.want {
			t.Errorf("loginMode(%v) = %q, want %q", tc.exec, got, tc.want)
		}
	}
}
