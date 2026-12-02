package azure

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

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
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	// Write a fresh 0600 temp file (O_EXCL, so never a planted file or
	// symlink) then rename, so a crash never leaves a half-written store.
	f, err := os.CreateTemp(filepath.Dir(s.Path), spStoreFile+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(f.Name(), s.Path)
	}
	if werr != nil {
		os.Remove(f.Name())
	}
	return werr
}

// lock serialises read-modify-write across processes (Python wraps the
// store in a CrossPlatLock), so parallel CI logins sharing a config dir do
// not drop each other's entries.
// ponytail: O_EXCL lock file, breaks a lock older than 10s left by a crash.
func (s *ServicePrincipalStore) lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
		return nil, err
	}
	name := s.Path + ".lock"
	for deadline := time.Now().Add(15 * time.Second); ; {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			f.Close()
			return func() { os.Remove(name) }, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		if fi, serr := os.Stat(name); serr == nil && time.Since(fi.ModTime()) > 10*time.Second {
			os.Remove(name)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for lock %s", name)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// update runs fn on the entries under the lock and saves the result if
// fn reports a change.
func (s *ServicePrincipalStore) update(fn func([]ServicePrincipalEntry) ([]ServicePrincipalEntry, bool)) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	entries, err := s.load()
	if err != nil {
		return err
	}
	if entries, changed := fn(entries); changed {
		return s.save(entries)
	}
	return nil
}

// Load mirrors ServicePrincipalStore.load_entry: an exact client+tenant
// match, else the client's first entry (assumed to be an app credential).
// The fallback entry is returned with Tenant set to the requested tenant,
// since Python always authenticates against the requested tenant.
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
	e := matched[0]
	e.Tenant = tenant
	return e, nil
}

// Save replaces any entry with the same client ID and tenant.
func (s *ServicePrincipalStore) Save(entry ServicePrincipalEntry) error {
	return s.update(func(entries []ServicePrincipalEntry) ([]ServicePrincipalEntry, bool) {
		kept := []ServicePrincipalEntry{}
		for _, e := range entries {
			if e.ClientID != entry.ClientID || e.Tenant != entry.Tenant {
				kept = append(kept, e)
			}
		}
		return append(kept, entry), true
	})
}

// Remove deletes every entry for clientID. A missing client is not an error.
func (s *ServicePrincipalStore) Remove(clientID string) error {
	return s.update(func(entries []ServicePrincipalEntry) ([]ServicePrincipalEntry, bool) {
		kept := []ServicePrincipalEntry{}
		for _, e := range entries {
			if e.ClientID != clientID {
				kept = append(kept, e)
			}
		}
		return kept, len(kept) != len(entries)
	})
}

// Clear deletes the store file (logout_all_service_principal).
func (s *ServicePrincipalStore) Clear() error {
	if err := os.Remove(s.Path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
