package auth

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cdobbyn/azure-go-cli/pkg/azure"
)

// Broker modes for az login --broker.
const (
	BrokerAuto   = "auto"   // WAM when available, browser retry if it fails
	BrokerAlways = "always" // WAM only; never fall back to the browser
	BrokerNever  = "never"  // browser only; msalruntime.dll is never loaded
)

// brokerEnvVar is Python azure-cli's environment form of
// `az config set core.enable_broker_on_windows=false`.
const brokerEnvVar = "AZURE_CORE_ENABLE_BROKER_ON_WINDOWS"

// brokerConfigKey names the setting in Python azure-cli's config file.
const brokerConfigKey = "[core] enable_broker_on_windows"

// resolveBrokerMode picks the broker mode from the --broker flag, then the
// AZURE_CORE_ENABLE_BROKER_ON_WINDOWS environment variable, then
// [core] enable_broker_on_windows in the config file (cfg), then auto. Both
// take the boolean spellings Python's configparser accepts: false means
// never, true means auto (Python's default).
func resolveBrokerMode(flag, env, cfg string) (string, error) {
	switch flag {
	case BrokerAuto, BrokerAlways, BrokerNever:
		return flag, nil
	case "":
	default:
		return "", fmt.Errorf("invalid --broker value %q: use auto, always or never", flag)
	}
	value, source := env, brokerEnvVar
	if strings.TrimSpace(env) == "" {
		value, source = cfg, brokerConfigKey
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return BrokerAuto, nil
	case "1", "yes", "true", "on":
		return BrokerAuto, nil
	case "0", "no", "false", "off":
		return BrokerNever, nil
	default:
		return "", fmt.Errorf("invalid %s value %q: use true or false", source, value)
	}
}

// azureConfigDir is Python azure-cli's config directory: $AZURE_CONFIG_DIR,
// else ~/.azure.
func azureConfigDir() string {
	if dir := os.Getenv("AZURE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".azure")
}

// brokerConfigValue returns [core] enable_broker_on_windows from the config
// file that `az config set` writes, or "" if the file or setting is missing.
func brokerConfigValue() string {
	dir := azureConfigDir()
	if dir == "" {
		return ""
	}
	return readConfigValue(filepath.Join(dir, "config"), "core", "enable_broker_on_windows")
}

// readConfigValue reads key in section of an INI file the way Python's
// configparser does: section names match exactly, option names match without
// case, "=" or ":" separates the value, and lines that start with "#" or ";"
// are comments. It returns "" when the file, section or key is missing.
func readConfigValue(path, section, key string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	inSection := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' && strings.HasSuffix(line, "]") {
			inSection = strings.TrimSpace(line[1:len(line)-1]) == section
			continue
		}
		if !inSection {
			continue
		}
		i := strings.IndexAny(line, "=:")
		if i < 0 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(line[:i]), key) {
			return strings.TrimSpace(line[i+1:])
		}
	}
	return ""
}

// chooseAuthMode decides the sign-in mode for az login. startBroker loads the
// WAM broker; it is not called in azure-cli mode or with --broker never.
func chooseAuthMode(useAzureCLI bool, brokerMode string, startBroker func() error) (string, error) {
	if useAzureCLI {
		if brokerMode == BrokerAlways {
			return "", fmt.Errorf("--broker always cannot be combined with --use-azure-cli")
		}
		return azure.AuthModeAzureCLI, nil
	}
	if brokerMode == BrokerNever {
		return azure.AuthModeDefault, nil
	}
	if err := startBroker(); err != nil {
		if brokerMode == BrokerAlways {
			if runtime.GOOS != "windows" {
				return "", fmt.Errorf("--broker always: the WAM broker is only available on Windows")
			}
			return "", fmt.Errorf("--broker always: the WAM broker is unavailable: %w", err)
		}
		// A broker that won't start is normal, not an error worth showing.
		return azure.AuthModeDefault, nil
	}
	return azure.AuthModeBroker, nil
}
