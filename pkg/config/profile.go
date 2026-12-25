package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

const (
	ConfigDir      = ".azure"
	TokenCacheFile = "accessTokens.json"
	AuthRecordFile = "authRecord.json"
)

type Profile struct {
	Subscriptions        []Subscription                   `json:"subscriptions"`
	AuthenticationRecord *azidentity.AuthenticationRecord `json:"authenticationRecord,omitempty"`
	// AuthMode is empty for the default MSAL interactive flow, "azure-cli" to
	// borrow tokens from the Python Azure CLI (az), or "broker" for the
	// Windows WAM broker.
	AuthMode string `json:"authMode,omitempty"`
	// BrokerAccountID identifies the WAM broker account this login used. Only
	// set in "broker" mode, where it keys every later silent acquisition.
	BrokerAccountID string `json:"brokerAccountId,omitempty"`
}

type Subscription struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	State           string `json:"state"`
	User            User   `json:"user"`
	IsDefault       bool   `json:"isDefault"`
	TenantID        string `json:"tenantId"`
	EnvironmentName string `json:"environmentName"`
	HomeTenantID    string `json:"homeTenantId"`
}

type User struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// AssignedIdentityInfo is set for managed identity logins: "MSI", or
	// "MSIClient-<id>", "MSIObject-<id>", "MSIResource-<id>" (Python's
	// assignedIdentityInfo).
	AssignedIdentityInfo string `json:"assignedIdentityInfo,omitempty"`
	// UseCertSNIssuerAuth is set for a service principal that signed in with
	// --use-cert-sn-issuer.
	UseCertSNIssuerAuth bool `json:"useCertSNIssuerAuth,omitempty"`
}

// Dir returns the config directory: $AZURE_CONFIG_DIR if set, else ~/.azure,
// as Python's azure.cli.core._environment.get_config_dir does.
func Dir() (string, error) {
	if d := os.Getenv("AZURE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(home, ConfigDir), nil
}

// goFile returns <Dir>/<base>-go[-<session>]<ext>. The -go names keep this
// CLI's state apart from the Python CLI's azureProfile.json and
// msal_token_cache.*, which live in the same directory.
func goFile(base, ext string) (string, error) {
	return sessionFile(base+"-go", ext)
}

// SecretFile returns <Dir>/<base>-go[-<AZ_SESSION>] with the token cache's
// extension: .bin on Windows, where ReadMSALCache and WriteMSALCache encrypt
// it with DPAPI, else .json. Python keeps its secret files the same way.
func SecretFile(base string) (string, error) {
	return goFile(base, msalCacheExt)
}

// sessionFile returns <Dir>/<base>[-<session>]<ext>, where session is
// AZ_SESSION. AZ_SESSION is only a file-name suffix, so path separators in it
// are rejected.
func sessionFile(base, ext string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	name := base + ext
	if session := os.Getenv("AZ_SESSION"); session != "" {
		if strings.ContainsAny(session, `/\`) {
			return "", fmt.Errorf("invalid AZ_SESSION %q: it must not contain path separators", session)
		}
		name = base + "-" + session + ext
	}
	return filepath.Join(dir, name), nil
}

// GetConfigPath returns this CLI's profile path, azureProfile-go.json (or
// azureProfile-go-<AZ_SESSION>.json) in Dir.
func GetConfigPath() (string, error) {
	path, err := goFile("azureProfile", ".json")
	if err != nil {
		return "", err
	}
	migrateLegacy(path)
	return path, nil
}

// MSALCachePath returns this CLI's MSAL token cache path in Dir:
// msal_token_cache-go.json (or msal_token_cache-go-<AZ_SESSION>.json), and
// .bin instead of .json on Windows, where the cache is DPAPI-encrypted.
func MSALCachePath() (string, error) {
	if _, err := GetConfigPath(); err != nil { // runs the one-time migration
		return "", err
	}
	path, err := goFile("msal_token_cache", msalCacheExt)
	if err != nil {
		return "", err
	}
	if msalCacheExt != ".json" {
		encryptPlainCache(path)
	}
	return path, nil
}

// encryptPlainCache moves a plaintext msal_token_cache-go*.json, written by
// an earlier version, to the encrypted path, unless that already exists.
// Best effort; a failure means a fresh az login.
func encryptPlainCache(path string) {
	plain := strings.TrimSuffix(path, msalCacheExt) + ".json"
	data, err := os.ReadFile(plain)
	if err != nil {
		return
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if WriteMSALCache(path, data) != nil {
			return
		}
	}
	_ = os.Remove(plain)
}

// ReadMSALCache reads an MSAL token cache file. A .bin file is
// DPAPI-encrypted, like the Python Azure CLI's msal_token_cache.bin.
func ReadMSALCache(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil || filepath.Ext(path) != ".bin" {
		return data, err
	}
	return unprotect(data)
}

// WriteMSALCache writes an MSAL token cache file atomically, encrypted with
// DPAPI when its extension is .bin.
func WriteMSALCache(path string, data []byte) error {
	if filepath.Ext(path) == ".bin" {
		var err error
		if data, err = protect(data); err != nil {
			return err
		}
	}
	return WriteFileAtomic(path, data)
}

// migrateLegacy copies a profile and token cache written by older versions
// of this CLI, which shared the Python CLI's file names, to the -go names.
// It runs only while the -go profile is missing, and only when the legacy
// profile is ours: it has authenticationRecord or authMode, and no
// installationId. Python writes installationId and keeps unknown keys, so a
// file Python took over can still hold our stale keys. The legacy files are never modified or deleted, as they may
// belong to the Python CLI by now, so an azureProfile-go.migrated marker stops
// a later logout from being undone by a second copy. Best effort; a failure
// means a fresh az login.
func migrateLegacy(profilePath string) {
	if _, err := os.Stat(profilePath); !os.IsNotExist(err) {
		return
	}
	marker := strings.TrimSuffix(profilePath, ".json") + ".migrated"
	if _, err := os.Stat(marker); err == nil {
		return
	}
	legacyProfile, err := sessionFile("azureProfile", ".json")
	if err != nil {
		return
	}
	data, err := os.ReadFile(legacyProfile)
	if err != nil {
		return
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &keys) != nil {
		return
	}
	_, hasRecord := keys["authenticationRecord"]
	_, hasMode := keys["authMode"]
	_, hasPythonID := keys["installationId"]
	if (!hasRecord && !hasMode) || hasPythonID {
		return
	}
	// Only the default sign-in mode used the token cache; in azure-cli mode
	// the legacy cache file is the Python CLI's own.
	if !hasMode {
		legacyCache, err1 := sessionFile("msal_token_cache", ".json")
		goCache, err2 := goFile("msal_token_cache", msalCacheExt)
		if err1 == nil && err2 == nil {
			if _, err := os.Stat(goCache); os.IsNotExist(err) {
				if cacheData, err := os.ReadFile(legacyCache); err == nil {
					_ = WriteMSALCache(goCache, cacheData)
				}
			}
		}
	}
	if WriteFileAtomic(profilePath, data) == nil {
		_ = WriteFileAtomic(marker, nil)
	}
}

// WriteFileAtomic writes data to path with mode 0600 through a temp file in
// the same directory and a rename, so readers never see a partial file.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// On Windows the rename fails while another process has the file open
	// for a read, so retry briefly.
	// ponytail: fixed retry, add a lock file if contention shows up.
	for i := 0; ; i++ {
		err = os.Rename(tmp.Name(), path)
		if err == nil || runtime.GOOS != "windows" || i == 10 {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func Save(profile *Profile) error {
	configPath, err := GetConfigPath()
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal profile: %w", err)
	}

	if err := WriteFileAtomic(configPath, data); err != nil {
		return fmt.Errorf("failed to write profile: %w", err)
	}

	return nil
}

func Load() (*Profile, error) {
	configPath, err := GetConfigPath()
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("not logged in. Please run 'az login'")
		}
		return nil, fmt.Errorf("failed to read profile: %w", err)
	}

	var profile Profile
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &profile); err != nil {
		return nil, fmt.Errorf("failed to parse profile: %w", err)
	}

	return &profile, nil
}

func GetDefaultSubscription() (string, error) {
	profile, err := Load()
	if err != nil {
		return "", err
	}

	for i := range profile.Subscriptions {
		if profile.Subscriptions[i].IsDefault {
			return profile.Subscriptions[i].ID, nil
		}
	}

	if len(profile.Subscriptions) > 0 {
		return profile.Subscriptions[0].ID, nil
	}

	return "", fmt.Errorf("no subscription found")
}

// DefaultUserName returns the user of the default subscription, or "".
func DefaultUserName() string {
	profile, err := Load()
	if err != nil {
		return ""
	}
	for _, s := range profile.Subscriptions {
		if s.IsDefault {
			return s.User.Name
		}
	}
	if len(profile.Subscriptions) > 0 {
		return profile.Subscriptions[0].User.Name
	}
	return ""
}

// GetSubscription returns the subscription ID to use
// If subscriptionIDOrName is provided, it looks up the subscription by ID or name
// Otherwise, it returns the default subscription
func GetSubscription(subscriptionIDOrName string) (string, error) {
	// If no override provided, use default
	if subscriptionIDOrName == "" {
		return GetDefaultSubscription()
	}

	// Load profile to find matching subscription
	profile, err := Load()
	if err != nil {
		return "", err
	}

	// Try to find by ID or name
	for i := range profile.Subscriptions {
		if profile.Subscriptions[i].ID == subscriptionIDOrName ||
			profile.Subscriptions[i].Name == subscriptionIDOrName {
			return profile.Subscriptions[i].ID, nil
		}
	}

	// If not found in profile, assume it's a valid subscription ID
	// (user might be using a subscription they have access to but isn't in profile)
	return subscriptionIDOrName, nil
}

// GetTenantID returns the tenant ID for a given subscription ID
func GetTenantID(subscriptionID string) (string, error) {
	profile, err := Load()
	if err != nil {
		return "", err
	}

	// Find subscription by ID
	for i := range profile.Subscriptions {
		if profile.Subscriptions[i].ID == subscriptionID {
			if profile.Subscriptions[i].TenantID == "" {
				return "", fmt.Errorf("tenant ID not found for subscription %s", subscriptionID)
			}
			return profile.Subscriptions[i].TenantID, nil
		}
	}

	return "", fmt.Errorf("subscription %s not found in profile", subscriptionID)
}

// Delete removes this CLI's profile and MSAL token cache. It never touches
// the Python CLI's azureProfile.json, msal_token_cache.*, msal_http_cache.bin
// or service_principal_entries.*.
func Delete() error {
	configPath, err := GetConfigPath()
	if err != nil {
		return err
	}
	cachePath, err := MSALCachePath()
	if err != nil {
		return err
	}
	if err := os.Remove(configPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove profile: %w", err)
	}
	// Clear the token cache too, so old tokens do not persist across accounts.
	_ = os.Remove(cachePath) // best effort
	return nil
}
