package azure

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cdobbyn/azure-go-cli/pkg/logger"
)

// spStoreFile is our Go-only service principal secret store. Python keeps
// its own in service_principal_entries.*; we never touch that file.
const spStoreFile = "service_principal_entries-go.json"

// ServicePrincipalStore persists service principal secrets, like Python's
// ServicePrincipalStore, as a JSON list in a 0600 file.
type ServicePrincipalStore struct {
	Path string
}

// DefaultServicePrincipalStore returns the store in the config dir
// ($AZURE_CONFIG_DIR, else ~/.azure).
// ponytail: own dir lookup until the Go-only-files PR's config dir helper lands.
func DefaultServicePrincipalStore() (*ServicePrincipalStore, error) {
	dir := os.Getenv("AZURE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".azure")
	}
	return &ServicePrincipalStore{Path: filepath.Join(dir, spStoreFile)}, nil
}

func (s *ServicePrincipalStore) load() ([]ServicePrincipalEntry, error) {
	data, err := os.ReadFile(s.Path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []ServicePrincipalEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", s.Path, err)
	}
	return entries, nil
}

func (s *ServicePrincipalStore) save(entries []ServicePrincipalEntry) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	// Write then rename, so a crash never leaves a half-written secret file.
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

// Load mirrors ServicePrincipalStore.load_entry: an exact client+tenant
// match, else the client's first entry (assumed to be an app credential).
func (s *ServicePrincipalStore) Load(clientID, tenant string) (ServicePrincipalEntry, error) {
	entries, err := s.load()
	if err != nil {
		return ServicePrincipalEntry{}, err
	}
	var matched []ServicePrincipalEntry
	for _, e := range entries {
		if e.ClientID == clientID {
			if e.Tenant == tenant {
				return e, nil
			}
			matched = append(matched, e)
		}
	}
	if len(matched) == 0 {
		return ServicePrincipalEntry{}, fmt.Errorf("Could not retrieve credential from local cache for service principal %s. Run `az login` for this service principal.", clientID)
	}
	logger.Warning("Could not retrieve credential from local cache for service principal %s under tenant %s. Trying credential under tenant %s, assuming that is an app credential.", clientID, tenant, matched[0].Tenant)
	return matched[0], nil
}

// Save replaces any entry with the same client ID and tenant.
func (s *ServicePrincipalStore) Save(entry ServicePrincipalEntry) error {
	entries, err := s.load()
	if err != nil {
		return err
	}
	kept := []ServicePrincipalEntry{}
	for _, e := range entries {
		if e.ClientID != entry.ClientID || e.Tenant != entry.Tenant {
			kept = append(kept, e)
		}
	}
	return s.save(append(kept, entry))
}

// Remove deletes every entry for clientID. A missing client is not an error.
func (s *ServicePrincipalStore) Remove(clientID string) error {
	entries, err := s.load()
	if err != nil {
		return err
	}
	kept := []ServicePrincipalEntry{}
	for _, e := range entries {
		if e.ClientID != clientID {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(entries) {
		return nil
	}
	return s.save(kept)
}

// Clear deletes the store file (logout_all_service_principal).
func (s *ServicePrincipalStore) Clear() error {
	if err := os.Remove(s.Path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
