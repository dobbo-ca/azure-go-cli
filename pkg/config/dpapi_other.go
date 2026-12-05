//go:build !windows

package config

import "errors"

// msalCacheExt is the token cache extension. Like the Python Azure CLI's
// default outside Windows, the cache is plaintext JSON.
const msalCacheExt = ".json"

var errNoDPAPI = errors.New("an encrypted (.bin) token cache can only be read on Windows")

func protect([]byte) ([]byte, error)   { return nil, errNoDPAPI }
func unprotect([]byte) ([]byte, error) { return nil, errNoDPAPI }
