package auth

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cdobbyn/azure-go-cli/pkg/azure"
)

func TestResolveBrokerMode(t *testing.T) {
	cases := []struct {
		flag, env, cfg, want string
		wantErr              bool
	}{
		{"", "", "", BrokerAuto, false},
		{"always", "", "", BrokerAlways, false},
		{"never", "", "", BrokerNever, false},
		{"auto", "false", "", BrokerAuto, false}, // flag beats env
		{"always", "false", "", BrokerAlways, false},
		{"", "false", "", BrokerNever, false},
		{"", " FALSE ", "", BrokerNever, false},
		{"", "0", "", BrokerNever, false},
		{"", "off", "", BrokerNever, false},
		{"", "no", "", BrokerNever, false},
		{"", "true", "", BrokerAuto, false},
		{"", "on", "", BrokerAuto, false},
		{"", "maybe", "", "", true},
		{"sometimes", "", "", "", true},
		{"", "", "false", BrokerNever, false}, // config file used when env is unset
		{"", "", "True", BrokerAuto, false},
		{"", "true", "false", BrokerAuto, false}, // env beats config file
		{"always", "", "false", BrokerAlways, false},
		{"", "", "maybe", "", true},
	}
	for _, tc := range cases {
		got, err := resolveBrokerMode(tc.flag, tc.env, tc.cfg)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("resolveBrokerMode(%q, %q, %q) = %q, %v; want %q, err=%v", tc.flag, tc.env, tc.cfg, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestReadConfigValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	content := `[cloud]
name = AzureCloud
enable_broker_on_windows = true

# comment
[core]
; another comment
output = json
Enable_Broker_On_Windows : false
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readConfigValue(path, "core", "enable_broker_on_windows"); got != "false" {
		t.Errorf("readConfigValue core = %q, want false", got)
	}
	if got := readConfigValue(path, "core", "missing"); got != "" {
		t.Errorf("readConfigValue missing key = %q, want empty", got)
	}
	if got := readConfigValue(filepath.Join(t.TempDir(), "none"), "core", "enable_broker_on_windows"); got != "" {
		t.Errorf("readConfigValue missing file = %q, want empty", got)
	}
}

func TestBrokerConfigValueUsesAzureConfigDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte("[core]\nenable_broker_on_windows = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AZURE_CONFIG_DIR", dir)
	if got := brokerConfigValue(); got != "false" {
		t.Errorf("brokerConfigValue() = %q, want false", got)
	}
}

func TestChooseAuthMode(t *testing.T) {
	ok := func() error { return nil }
	unavailable := func() error { return azure.ErrBrokerUnavailable }
	errStarted := errors.New("broker must not be started")
	mustNotStart := func() error { return errStarted }

	cases := []struct {
		name        string
		useAzureCLI bool
		mode        string
		start       func() error
		want        string
		errContains string
	}{
		{"auto uses broker", false, BrokerAuto, ok, azure.AuthModeBroker, ""},
		{"auto falls back silently", false, BrokerAuto, unavailable, azure.AuthModeDefault, ""},
		{"always uses broker", false, BrokerAlways, ok, azure.AuthModeBroker, ""},
		{"always fails without broker", false, BrokerAlways, unavailable, "", "--broker always"},
		{"never skips broker", false, BrokerNever, mustNotStart, azure.AuthModeDefault, ""},
		{"azure-cli skips broker", true, BrokerAuto, mustNotStart, azure.AuthModeAzureCLI, ""},
		{"azure-cli with never", true, BrokerNever, mustNotStart, azure.AuthModeAzureCLI, ""},
		{"azure-cli with always conflicts", true, BrokerAlways, mustNotStart, "", "--use-azure-cli"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := chooseAuthMode(tc.useAzureCLI, tc.mode, tc.start)
			if errors.Is(err, errStarted) {
				t.Fatal(err)
			}
			if tc.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("err = %v; want it to contain %q", err, tc.errContains)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestChooseAuthModeAlwaysKeepsCause(t *testing.T) {
	_, err := chooseAuthMode(false, BrokerAlways, func() error { return azure.ErrBrokerUnavailable })
	if runtime.GOOS == "windows" && !errors.Is(err, azure.ErrBrokerUnavailable) {
		t.Fatalf("err = %v; want it to wrap ErrBrokerUnavailable", err)
	}
	if runtime.GOOS != "windows" && !strings.Contains(err.Error(), "only available on Windows") {
		t.Fatalf("err = %v; want the Windows-only message", err)
	}
}
