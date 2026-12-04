// Package winreg is a minimal Windows registry helper for beam's installer, written on raw
// advapi32 calls to keep beam free of third-party dependencies. It only touches
// HKEY_CURRENT_USER: beam installs per user, so it never needs admin rights for the registry.
//
// The implementation is Windows-only (registry_windows.go); this file exists so the package has
// at least one file on every OS and "go build ./..." doesn't complain elsewhere.
package winreg
