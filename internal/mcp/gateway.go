package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"

	"psbx/internal/podman"
)

// A gateway fronts several MCP servers on one endpoint, aggregates their tools
// and refuses tools/call for anything outside the sandbox's policy.

type jsonrpc struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type serverProc struct {
	name string
	spec Server
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	mu   sync.Mutex
}

func startServer(name string, spec Server, p *podman.Podman) (*serverProc, error) {
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.Env = commandEnv(spec, p)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &serverProc{name: name, spec: spec, cmd: cmd, in: stdin, out: bufio.NewReader(stdout)}, nil
}

// request sends one message and returns the next line, which is how MCP servers
// answer sequential requests.
func (s *serverProc) request(payload []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.in.Write(append(payload, '\n')); err != nil {
		return nil, err
	}
	line, err := s.out.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return line, nil
}

// send writes a notification, which by definition has no response.
func (s *serverProc) send(payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.in.Write(append(payload, '\n'))
	return err
}

func (s *serverProc) stop() {
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
}

type Gateway struct {
	Podman  *podman.Podman
	Servers map[string]Server
	Enabled []string
	Allow   []string // allowed tool names; empty means every tool of enabled servers
	procs   map[string]*serverProc
	tools   map[string]string // tool name -> server
}

func (g *Gateway) allowed(tool string) bool {
	if len(g.Allow) == 0 {
		return true
	}
	for _, name := range g.Allow {
		if name == tool || name == "*" {
			return true
		}
	}
	return false
}

func (g *Gateway) boot() error {
	g.procs = map[string]*serverProc{}
	g.tools = map[string]string{}
	for _, name := range g.Enabled {
		spec, ok := g.Servers[name]
		if !ok {
			continue
		}
		proc, err := startServer(name, spec, g.Podman)
		if err != nil {
			fmt.Printf("psbx: mcp server %s failed to start: %v\n", name, err)
			continue
		}
		g.procs[name] = proc
		init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"psbx","version":"1"}}}`
		if _, err := proc.request([]byte(init)); err != nil {
			fmt.Printf("psbx: mcp server %s did not initialise: %v\n", name, err)
			continue
		}
		_ = proc.send([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
		raw, err := proc.request([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
		if err != nil {
			continue
		}
		var resp struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			continue
		}
		for _, tool := range resp.Result.Tools {
			if _, clash := g.tools[tool.Name]; !clash {
				g.tools[tool.Name] = name
			}
		}
	}
	return nil
}

func (g *Gateway) Close() {
	for _, proc := range g.procs {
		proc.stop()
	}
}

// Serve listens on addr and proxies MCP traffic for one sandbox.
func (g *Gateway) Serve(addr string) error {
	if err := g.boot(); err != nil {
		return err
	}
	defer g.Close()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("cannot bind mcp gateway on %s: %w", addr, err)
	}
	fmt.Printf("psbx: mcp gateway on %s, servers=%s, tools=%d, policy=%s\n",
		addr, strings.Join(g.Enabled, ","), len(g.tools), policyLabel(g.Allow))
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go g.session(conn)
	}
}

func policyLabel(allow []string) string {
	if len(allow) == 0 {
		return "all tools of enabled servers"
	}
	return strings.Join(allow, ",")
}

func (g *Gateway) session(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		line = []byte(strings.TrimSpace(string(line)))
		if len(line) == 0 {
			continue
		}
		var req jsonrpc
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			g.reply(conn, req.ID, `{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"psbx-gateway","version":"1"}}`)
		case "notifications/initialized", "notifications/cancelled":
			// no response
		case "ping":
			g.reply(conn, req.ID, `{}`)
		case "tools/list":
			g.listTools(conn, req)
		case "tools/call":
			g.callTool(conn, req)
		default:
			g.error(conn, req.ID, -32601, "method not supported by the psbx gateway: "+req.Method)
		}
	}
}

func (g *Gateway) reply(conn net.Conn, id json.RawMessage, result string) {
	out := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, idText(id), result)
	_, _ = conn.Write([]byte(out + "\n"))
}

func (g *Gateway) error(conn net.Conn, id json.RawMessage, code int, message string) {
	payload, _ := json.Marshal(message)
	out := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%s}}`, idText(id), code, payload)
	_, _ = conn.Write([]byte(out + "\n"))
}

func idText(id json.RawMessage) string {
	if len(id) == 0 {
		return "null"
	}
	return string(id)
}

func (g *Gateway) listTools(conn net.Conn, req jsonrpc) {
	var collected []json.RawMessage
	for name, proc := range g.procs {
		raw, err := proc.request([]byte(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`))
		if err != nil {
			continue
		}
		var resp struct {
			Result struct {
				Tools []json.RawMessage `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			continue
		}
		for _, tool := range resp.Result.Tools {
			var meta struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(tool, &meta); err != nil {
				continue
			}
			if g.allowed(meta.Name) {
				collected = append(collected, tool)
			}
		}
		_ = name
	}
	if collected == nil {
		collected = []json.RawMessage{}
	}
	body, _ := json.Marshal(collected)
	g.reply(conn, req.ID, `{"tools":`+string(body)+`}`)
}

func (g *Gateway) callTool(conn net.Conn, req jsonrpc) {
	var params struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		g.error(conn, req.ID, -32602, "invalid params")
		return
	}
	if !g.allowed(params.Name) {
		g.error(conn, req.ID, -32600, "tool not permitted by sandbox policy: "+params.Name)
		return
	}
	server, ok := g.tools[params.Name]
	if !ok {
		g.error(conn, req.ID, -32601, "unknown tool: "+params.Name)
		return
	}
	proc, ok := g.procs[server]
	if !ok {
		g.error(conn, req.ID, -32603, "server unavailable: "+server)
		return
	}
	fwd, _ := json.Marshal(req)
	raw, err := proc.request(fwd)
	if err != nil {
		g.error(conn, req.ID, -32603, "server error: "+err.Error())
		return
	}
	var resp jsonrpc
	if err := json.Unmarshal(raw, &resp); err != nil {
		g.error(conn, req.ID, -32603, "bad response from server")
		return
	}
	if len(resp.Error) > 0 {
		out := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":%s}`, idText(req.ID), string(resp.Error))
		_, _ = conn.Write([]byte(out + "\n"))
		return
	}
	g.reply(conn, req.ID, string(resp.Result))
}
