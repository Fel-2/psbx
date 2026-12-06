// Package mcp runs MCP servers on the host and exposes them to a sandbox over a
// socket bridge, so server credentials never enter the VM.
package mcp

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"psbx/internal/paths"
	"psbx/internal/podman"
)

const DefaultPort = 9101

type Server struct {
	Command string            `toml:"command"`
	Args    []string          `toml:"args"`
	Env     map[string]string `toml:"env"`
	Secrets []string          `toml:"secrets"`
}

type file struct {
	Servers map[string]Server `toml:"servers"`
}

func Servers() map[string]Server {
	data, err := os.ReadFile(paths.MCPFile())
	if err != nil {
		return map[string]Server{}
	}
	var f file
	if _, err := toml.Decode(string(data), &f); err != nil {
		return map[string]Server{}
	}
	return f.Servers
}

func BasePort(name string) int {
	total := 0
	for _, r := range name {
		total = (total*31 + int(r)) % 1000
	}
	return DefaultPort + total
}

func enabledPath(sandbox string) string {
	return filepath.Join(paths.SandboxDir(sandbox), "mcp.json")
}

type state struct {
	Enabled    []string `json:"enabled"`
	AllowTools []string `json:"allow_tools,omitempty"`
}

func readState(sandbox string) state {
	var st state
	data, err := os.ReadFile(enabledPath(sandbox))
	if err != nil {
		return st
	}
	_ = json.Unmarshal(data, &st)
	return st
}

func EnabledFor(sandbox string) []string { return readState(sandbox).Enabled }

// AllowTools is the gateway policy for a sandbox; empty means all tools.
func AllowTools(sandbox string) []string { return readState(sandbox).AllowTools }

func SetAllowTools(sandbox string, tools []string) error {
	st := readState(sandbox)
	uniq := map[string]bool{}
	var list []string
	for _, tool := range tools {
		if tool != "" && !uniq[tool] {
			uniq[tool] = true
			list = append(list, tool)
		}
	}
	sort.Strings(list)
	st.AllowTools = list
	data, _ := json.MarshalIndent(st, "", "  ")
	return os.WriteFile(enabledPath(sandbox), data, 0o644)
}

func SetEnabled(sandbox string, names []string) error {
	st := readState(sandbox)
	uniq := map[string]bool{}
	var list []string
	for _, n := range names {
		if n != "" && !uniq[n] {
			uniq[n] = true
			list = append(list, n)
		}
	}
	sort.Strings(list)
	st.Enabled = list
	data, _ := json.MarshalIndent(st, "", "  ")
	return os.WriteFile(enabledPath(sandbox), data, 0o644)
}

func claudeConfigPath(sandbox string) string {
	return filepath.Join(paths.SandboxDir(sandbox), "home", ".claude.json")
}

// ApplyClaude writes socat bridge entries into the sandbox's Claude config.
func ApplyClaude(sandbox string, names []string) error {
	path := claudeConfigPath(sandbox)
	doc := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &doc)
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	defs := Servers()
	for _, name := range names {
		if _, ok := defs[name]; !ok {
			continue
		}
		servers[name] = map[string]any{
			"type":    "stdio",
			"command": "socat",
			"args":    []string{"STDIO", fmt.Sprintf("TCP:127.0.0.1:%d", BasePort(name))},
		}
	}
	for name := range servers {
		if _, known := defs[name]; known {
			found := false
			for _, wanted := range names {
				if wanted == name {
					found = true
				}
			}
			if !found {
				delete(servers, name)
			}
		}
	}
	if len(servers) == 0 {
		delete(doc, "mcpServers")
	} else {
		doc["mcpServers"] = servers
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

func Snippet(name string) string {
	return fmt.Sprintf(`"%s": {
  "type": "stdio",
  "command": "socat",
  "args": ["STDIO", "TCP:127.0.0.1:%d"]
}`, name, BasePort(name))
}

func commandEnv(s Server, p *podman.Podman) []string {
	env := os.Environ()
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	for _, secret := range s.Secrets {
		if val, err := p.SecretValue(secret); err == nil && val != "" {
			env = append(env, secret+"="+val)
		}
	}
	return env
}

// Serve bridges TCP (from the sandbox) to a stdio MCP server (on the host).
func Serve(p *podman.Podman, name string, port int) error {
	defs := Servers()
	srv, ok := defs[name]
	if !ok {
		return fmt.Errorf("unknown mcp server %q (defined in %s)", name, paths.MCPFile())
	}
	if port == 0 {
		port = BasePort(name)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("cannot bind mcp bridge on port %d: %w", port, err)
	}
	fmt.Printf("psbx mcp bridge %q on 127.0.0.1:%d (credentials stay on the host)\n", name, port)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go session(conn, srv, p)
	}
}

func session(conn net.Conn, srv Server, p *podman.Podman) {
	defer conn.Close()
	cmd := exec.Command(srv.Command, srv.Args...)
	cmd.Env = commandEnv(srv, p)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(stdin, conn)
		_ = stdin.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, stdout)
	}()
	wg.Wait()
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func WriteExampleConfig() (string, error) {
	path := paths.MCPFile()
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, err
	}
	const example = `# psbx mcp servers. Commands run on the HOST; credentials never enter the sandbox.
# Enable per sandbox with: psbx mcp enable <server> --sandbox <name>
# Then start the bridge:   psbx mcp serve <server>

[servers.github]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-github"]
# env = { GITHUB_PERSONAL_ACCESS_TOKEN = "..." }
# secrets = ["GITHUB_PERSONAL_ACCESS_TOKEN"]
`
	if err := os.WriteFile(path, []byte(example), 0o644); err != nil {
		return path, err
	}
	return path, nil
}

func Names(defs map[string]Server) []string {
	out := make([]string, 0, len(defs))
	for name := range defs {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

var _ = strings.TrimSpace
