// Package app holds the application identity. The name lives here only;
// release builds may override Name, Repo and Version via -ldflags -X.
package app

import (
	"os"
	"path/filepath"
	"runtime"
)

var (
	// Name is the binary, command, systemd unit, system user and directory name.
	Name = "sark"
	// Repo is the GitHub "owner/repo" used for self-update.
	Repo = "sahand363/sark"
	// Version is injected at build time by the release workflow; this default
	// names source builds.
	Version = "v0.4.2"
)

// ConfigDir returns /etc/<name>, or $<NAME>_CONFIG_DIR when set (dev use).
func ConfigDir() string {
	if v := os.Getenv(envPrefix() + "_CONFIG_DIR"); v != "" {
		return v
	}
	if d := windowsDir(); d != "" {
		return d
	}
	return filepath.Join("/etc", Name)
}

// DataDir returns /var/lib/<name>, or $<NAME>_DATA_DIR when set.
func DataDir() string {
	if v := os.Getenv(envPrefix() + "_DATA_DIR"); v != "" {
		return v
	}
	if d := windowsDir(); d != "" {
		return filepath.Join(d, "data")
	}
	return filepath.Join("/var/lib", Name)
}

// ConfigFile is the bootstrap config JSON path.
func ConfigFile() string { return filepath.Join(ConfigDir(), "config.json") }

// KeyFile is the AES-256 key used for encrypting secrets at rest.
func KeyFile() string { return filepath.Join(ConfigDir(), "secret.key") }

// TLSDir holds issued certificates.
func TLSDir() string { return filepath.Join(ConfigDir(), "tls") }

// BinPath is where the installed binary lives.
func BinPath() string { return filepath.Join("/usr/local/bin", Name) }

// UnitName is the systemd service unit.
func UnitName() string { return Name + ".service" }

// UnitPath is the systemd unit file location.
func UnitPath() string { return filepath.Join("/etc/systemd/system", UnitName()) }

// windowsDir is %APPDATA%\<name> on Windows ("" elsewhere): the desktop
// app keeps its config, key and data there.
func windowsDir() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	base := os.Getenv("APPDATA")
	if base == "" {
		if d, err := os.UserConfigDir(); err == nil {
			base = d
		}
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, Name)
}

func envPrefix() string {
	b := []byte(Name)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z':
			b[i] = c - 32
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
		default:
			b[i] = '_'
		}
	}
	return string(b)
}
