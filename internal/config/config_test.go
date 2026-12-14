package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBindDefaultsToPublic(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SARK_CONFIG_DIR", dir)
	if c := Default(); c.Bind != "0.0.0.0" || c.LocalOnly() {
		t.Fatalf("default bind = %q", c.Bind)
	}
	// configs written by older versions have "bind": "" (meant all interfaces)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"port":8686,"bind":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Bind != "0.0.0.0" || c.LocalOnly() {
		t.Fatalf("empty bind should load as 0.0.0.0, got %q", c.Bind)
	}
	// explicit local-only choice is kept
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"port":8686,"bind":"127.0.0.1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, _ = Load(); c.Bind != "127.0.0.1" || !c.LocalOnly() {
		t.Fatalf("explicit 127.0.0.1 not kept: %q", c.Bind)
	}
}

func TestValidBind(t *testing.T) {
	for _, b := range []string{"", "127.0.0.1", "0.0.0.0", "::", "::1", "10.0.0.5"} {
		if err := ValidBind(b); err != nil {
			t.Errorf("%q: %v", b, err)
		}
	}
	for _, b := range []string{"0.0.0.0:80", "example.com", "1.2.3", "a b"} {
		if ValidBind(b) == nil {
			t.Errorf("%q should be rejected", b)
		}
	}
}
