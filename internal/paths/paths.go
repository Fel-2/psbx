// Package paths centralises every location psbx reads or writes.
package paths

import (
	"os"
	"path/filepath"
)

func Home() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func xdg(env, fallback string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	return filepath.Join(Home(), fallback)
}

func ConfigHome() string { return xdg("XDG_CONFIG_HOME", ".config") }
func DataHome() string   { return xdg("XDG_DATA_HOME", ".local/share") }
func StateHome() string  { return xdg("XDG_STATE_HOME", ".local/state") }

func ConfigDir() string             { return filepath.Join(ConfigHome(), "psbx") }
func DataDir() string               { return filepath.Join(DataHome(), "psbx") }
func StateDir() string              { return filepath.Join(StateHome(), "psbx") }
func ConfigFile() string            { return filepath.Join(ConfigDir(), "config.toml") }
func MCPFile() string               { return filepath.Join(ConfigDir(), "mcp.toml") }
func SandboxesDir() string          { return filepath.Join(DataDir(), "sandboxes") }
func BuildDir() string              { return filepath.Join(DataDir(), "build") }
func SandboxDir(name string) string { return filepath.Join(SandboxesDir(), name) }

func EnsureDirs() error {
	for _, d := range []string{ConfigDir(), DataDir(), StateDir(), SandboxesDir(), BuildDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}
