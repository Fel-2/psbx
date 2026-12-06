// Package kits loads sandbox definitions and layers them with mixins.
package kits

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"psbx/internal/assets"
	"psbx/internal/paths"
)

type Resources struct {
	CPUs   int `toml:"cpus"`
	RAMMiB int `toml:"ram_mib"`
}

type Workspace struct {
	Path string `toml:"path"`
}

type Network struct {
	Allow []string `toml:"allow"`
}

type MCP struct {
	Enable []string `toml:"enable"`
}

type Kit struct {
	Name        string            `toml:"name"`
	Description string            `toml:"description"`
	Image       string            `toml:"image"`
	Agent       string            `toml:"agent"`
	Command     []string          `toml:"command"`
	Packages    []string          `toml:"packages"`
	Mixin       any               `toml:"mixin"`
	Env         map[string]string `toml:"env"`
	Mounts      map[string]string `toml:"mounts"`
	Files       map[string]string `toml:"files"`
	Resources   Resources         `toml:"resources"`
	Workspace   Workspace         `toml:"workspace"`
	Network     Network           `toml:"network"`
	MCP         MCP               `toml:"mcp"`

	Source string `toml:"-"`
}

func (k Kit) Mixins() []string {
	switch v := k.Mixin.(type) {
	case string:
		if v == "" {
			return nil
		}
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return v
	}
	return nil
}

func (k Kit) EnvOr() map[string]string {
	if k.Env == nil {
		return map[string]string{}
	}
	return k.Env
}

func (k Kit) MountsOr() map[string]string {
	if k.Mounts == nil {
		return map[string]string{}
	}
	return k.Mounts
}

// SearchPaths is where kit names resolve, in order.
func SearchPaths() []string {
	return []string{
		filepath.Join(".", ".psbx", "kits"),
		filepath.Join(paths.ConfigDir(), "kits"),
		"embedded:kits",
	}
}

func suffixes() []string { return []string{".toml"} }

func decode(path string, data []byte) (Kit, error) {
	var k Kit
	if _, err := toml.Decode(string(data), &k); err != nil {
		return k, err
	}
	k.Source = path
	if k.Name == "" {
		base := filepath.Base(path)
		k.Name = strings.TrimSuffix(base, filepath.Ext(base))
	}
	return k, nil
}

func readEmbedded(name string) (Kit, bool) {
	for _, suf := range suffixes() {
		data, err := fs.ReadFile(assets.FS, "kits/"+name+suf)
		if err != nil {
			continue
		}
		k, err := decode("embedded:kits/"+name+suf, data)
		if err != nil {
			return Kit{}, false
		}
		return k, true
	}
	return Kit{}, false
}

// remoteURL turns https URLs and github.com/owner/repo/path references into a
// fetchable raw URL.
func remoteURL(name string) string {
	if strings.HasPrefix(name, "http://") || strings.HasPrefix(name, "https://") {
		return name
	}
	if !strings.HasPrefix(name, "github.com/") {
		return ""
	}
	parts := strings.SplitN(strings.TrimPrefix(name, "github.com/"), "/", 3)
	if len(parts) < 3 || parts[2] == "" {
		return ""
	}
	return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/HEAD/%s", parts[0], parts[1], parts[2])
}

func fetchRemote(name string) (Kit, error) {
	url := remoteURL(name)
	if url == "" {
		return Kit{}, fmt.Errorf("not a remote kit reference: %s", name)
	}
	dir := filepath.Join(paths.DataDir(), "kits-cache")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Kit{}, err
	}
	sum := sha256.Sum256([]byte(url))
	cache := filepath.Join(dir, hex.EncodeToString(sum[:8])+".toml")
	if data, err := os.ReadFile(cache); err == nil {
		return decode(cache, data)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return Kit{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return Kit{}, fmt.Errorf("fetching %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Kit{}, err
	}
	if err := os.WriteFile(cache, body, 0o644); err != nil {
		return Kit{}, err
	}
	return decode(cache, body)
}

func resolve(name string) (Kit, bool) {
	if remoteURL(name) != "" {
		if k, err := fetchRemote(name); err == nil {
			return k, true
		}
		return Kit{}, false
	}
	if st, err := os.Stat(name); err == nil && !st.IsDir() {
		data, err := os.ReadFile(name)
		if err != nil {
			return Kit{}, false
		}
		k, err := decode(name, data)
		if err != nil {
			return Kit{}, false
		}
		return k, true
	}
	for _, dir := range SearchPaths() {
		if dir == "embedded:kits" {
			if k, ok := readEmbedded(name); ok {
				return k, true
			}
			continue
		}
		for _, suf := range suffixes() {
			path := filepath.Join(dir, name+suf)
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			k, err := decode(path, data)
			if err != nil {
				return Kit{}, false
			}
			return k, true
		}
	}
	return Kit{}, false
}

// Load resolves a kit by name or path, applying its mixins underneath it.
func Load(name string) (Kit, error) {
	return load(name, map[string]bool{})
}

func load(name string, seen map[string]bool) (Kit, error) {
	if remoteURL(name) != "" {
		k, err := fetchRemote(name)
		if err != nil {
			return Kit{}, fmt.Errorf("remote kit %s: %w", name, err)
		}
		k.Name = strings.TrimSuffix(filepath.Base(strings.TrimPrefix(name, "github.com/")), ".toml")
		return k, nil
	}
	if seen[name] {
		return Kit{}, fmt.Errorf("kit cycle detected at %q", name)
	}
	seen[name] = true
	kit, ok := resolve(name)
	if !ok {
		return Kit{}, fmt.Errorf("unknown kit %q (searched %s)", name, strings.Join(SearchPaths(), ", "))
	}
	var merged Kit
	for _, mixin := range kit.Mixins() {
		base, err := load(mixin, seen)
		if err != nil {
			return Kit{}, err
		}
		merged = Merge(merged, base)
	}
	out := Merge(merged, kit)
	out.Mixin = nil
	return out, nil
}

// Merge layers overlay on top of base. Later kits win; lists and maps union.
func Merge(base, overlay Kit) Kit {
	out := base
	if overlay.Name != "" {
		out.Name = overlay.Name
	}
	if overlay.Description != "" {
		out.Description = overlay.Description
	}
	if overlay.Image != "" {
		out.Image = overlay.Image
	}
	if overlay.Agent != "" {
		out.Agent = overlay.Agent
	}
	if len(overlay.Command) > 0 {
		out.Command = append([]string{}, overlay.Command...)
	}
	out.Packages = union(out.Packages, overlay.Packages)
	if overlay.Env != nil {
		merged := map[string]string{}
		for k, v := range out.Env {
			merged[k] = v
		}
		for k, v := range overlay.Env {
			merged[k] = v
		}
		out.Env = merged
	}
	if overlay.Files != nil {
		merged := map[string]string{}
		for k, v := range out.Files {
			merged[k] = v
		}
		for k, v := range overlay.Files {
			merged[k] = v
		}
		out.Files = merged
	}
	if overlay.Mounts != nil {
		merged := map[string]string{}
		for k, v := range out.Mounts {
			merged[k] = v
		}
		for k, v := range overlay.Mounts {
			merged[k] = v
		}
		out.Mounts = merged
	}
	if overlay.Resources.CPUs > 0 {
		out.Resources.CPUs = overlay.Resources.CPUs
	}
	if overlay.Resources.RAMMiB > 0 {
		out.Resources.RAMMiB = overlay.Resources.RAMMiB
	}
	if overlay.Workspace.Path != "" {
		out.Workspace.Path = overlay.Workspace.Path
	}
	out.Network.Allow = union(out.Network.Allow, overlay.Network.Allow)
	out.MCP.Enable = union(out.MCP.Enable, overlay.MCP.Enable)
	if overlay.Source != "" {
		out.Source = overlay.Source
	}
	return out
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(a)+len(b))
	for _, item := range append(append([]string{}, a...), b...) {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// List returns every kit visible on the search path, keyed by name.
func List() map[string]Kit {
	found := map[string]Kit{}
	for _, dir := range SearchPaths() {
		if dir == "embedded:kits" {
			entries, err := fs.ReadDir(assets.FS, "kits")
			if err != nil {
				continue
			}
			for _, e := range entries {
				name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
				if k, ok := readEmbedded(name); ok {
					if _, exists := found[k.Name]; !exists {
						found[k.Name] = k
					}
				}
			}
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".toml" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			k, err := decode(filepath.Join(dir, e.Name()), data)
			if err != nil {
				continue
			}
			if _, exists := found[k.Name]; !exists {
				found[k.Name] = k
			}
		}
	}
	return found
}

func SortedNames(found map[string]Kit) []string {
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

const scaffold = `name = %q
description = "describe what this kit gives the agent"

# image = "docker.io/library/node:22-bookworm-slim"
# agent = "claude"
# packages = ["postgresql-client", "redis-tools"]

[resources]
cpus = 2
ram_mib = 2048

[workspace]
path = "same"

[env]
# NODE_ENV = "development"

[mounts]
# "~/.gitconfig" = "/home/agent/.gitconfig:ro"

[network]
allow = ["github.com", "registry.npmjs.org", "api.anthropic.com"]

[mcp]
enable = []
`

func Scaffold(name string) string {
	return fmt.Sprintf(scaffold, name)
}
