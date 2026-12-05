package azure

import (
	"context"
	"os"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/cache"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

// GetSharedMSALCache returns this CLI's file-based MSAL cache, so all
// credentials (base and tenant-specific) share one token cache. The file is
// config.MSALCachePath: msal_token_cache-go.json (.bin, DPAPI-encrypted, on
// Windows), or a per-AZ_SESSION file.
func GetSharedMSALCache() (cache.ExportReplace, error) {
	path, err := config.MSALCachePath()
	if err != nil {
		return nil, err
	}
	return &fileMSALCache{path: path}, nil
}

// fileMSALCache implements cache.ExportReplace interface for file-based token storage
type fileMSALCache struct {
	path string
}

func (f *fileMSALCache) Replace(ctx context.Context, cache cache.Unmarshaler, hints cache.ReplaceHints) error {
	data, err := config.ReadMSALCache(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // No cache file yet, that's OK
		}
		return err
	}

	return cache.Unmarshal(data)
}

func (f *fileMSALCache) Export(ctx context.Context, cache cache.Marshaler, hints cache.ExportHints) error {
	data, err := cache.Marshal()
	if err != nil {
		return err
	}

	return config.WriteMSALCache(f.path, data)
}
