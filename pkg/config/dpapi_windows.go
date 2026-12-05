//go:build windows

package config

import (
	"bytes"
	"unsafe"

	"golang.org/x/sys/windows"
)

// msalCacheExt is the token cache extension. Like the Python Azure CLI on
// Windows, the cache is DPAPI-encrypted, and .bin marks that.
const msalCacheExt = ".bin"

// protect encrypts data for the current Windows user with DPAPI, as
// msal-extensions' FilePersistenceWithDataProtection does for the Python
// Azure CLI: no entropy, CRYPTPROTECT_UI_FORBIDDEN.
func protect(data []byte) ([]byte, error) { return dpapi(data, true) }

// unprotect decrypts data that protect encrypted.
func unprotect(data []byte) ([]byte, error) { return dpapi(data, false) }

func dpapi(data []byte, encrypt bool) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(data))}
	if len(data) > 0 {
		in.Data = &data[0]
	}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return bytes.Clone(unsafe.Slice(out.Data, out.Size)), nil
}
