// Package cli parses arguments and dispatches to the command implementations.
package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"psbx/internal/agents"
	"psbx/internal/config"
	"psbx/internal/doctor"
	"psbx/internal/images"
	"psbx/internal/kits"
	"psbx/internal/mcp"
	"psbx/internal/paths"
	"psbx/internal/podman"
	"psbx/internal/proxy"
	"psbx/internal/sandbox"
	"psbx/internal/spec"
)

const Version = "0.2.0"

var aliases = map[string]string{
	"n": "name", "k": "kit", "e": "env", "q": "quiet", "f": "force", "h": "help", "p": "publish",
}

var boolFlags = map[string]bool{
	"quiet": true, "json": true, "force": true, "dry-run": true,
	"no-workspace": true, "clone": true, "proxy": true, "gpu": true, "enforce": true, "transparent": true, "stdin": true, "help": true,
	"version": true,
}

type Args struct {
	Pos   []string
	Flags map[string][]string
	Bools map[string]bool
	Pass  []string
}

func Parse(argv []string) (*Args, error) {
	a := &Args{Flags: map[string][]string{}, Bools: map[string]bool{}}
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if tok == "--" {
			a.Pass = append(a.Pass, argv[i+1:]...)
			break
		}
		if len(tok) > 1 && strings.HasPrefix(tok, "-") {
			name := strings.TrimLeft(tok, "-")
			value := ""
			hasValue := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				value = name[eq+1:]
				name = name[:eq]
				hasValue = true
			}
			if long, ok := aliases[name]; ok {
				name = long
			}
			if boolFlags[name] {
				a.Bools[name] = true
				continue
			}
			if !hasValue {
				if i+1 >= len(argv) {
					return nil, fmt.Errorf("flag --%s needs a value", name)
				}
				value = argv[i+1]
				i++
			}
			a.Flags[name] = append(a.Flags[name], value)
			continue
		}
		a.Pos = append(a.Pos, tok)
	}
	return a, nil
}

func (a *Args) Str(key string) string {
	if v, ok := a.Flags[key]; ok && len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

func (a *Args) List(key string) []string { return a.Flags[key] }

func (a *Args) Bool(key string) bool { return a.Bools[key] }

func (a *Args) IntOr(key string, def int) int {
	raw := a.Str(key)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

func fail(err error) int {
	fmt.Fprintf(os.Stderr, "psbx: %v\n", err)
	return 1
}

func openPodman() (*podman.Podman, error) {
	p := podman.New()
	if p.Version() == "" {
		return nil, fmt.Errorf("podman not found — install it first (pacman -S podman)")
	}
	return p, nil
}

// Run executes one command line and returns the process exit code.
func Run(argv []string) int {
	a, err := Parse(argv)
	if err != nil {
		return fail(err)
	}
	if a.Bool("version") {
		fmt.Printf("psbx %s\n", Version)
		return 0
	}
	if a.Bool("help") || len(a.Pos) == 0 {
		usage()
		return 0
	}
	if err := paths.EnsureDirs(); err != nil {
		return fail(err)
	}
	cmd, rest := a.Pos[0], a.Pos[1:]
	switch cmd {
	case "run":
		err = cmdRun(a, rest)
	case "create":
		err = cmdCreate(a, rest)
	case "ls", "ps":
		err = cmdLs(a)
	case "exec":
		err = cmdExec(a, rest)
	case "shell":
		err = cmdShell(a, rest)
	case "cp":
		err = cmdCp(rest)
	case "port":
		err = cmdPort(a, rest)
	case "stop":
		err = cmdEach(rest, sandbox.Stop, "stopped")
	case "start":
		err = cmdEach(rest, sandbox.Start, "started")
	case "rm":
		err = cmdEach(rest, sandbox.Remove, "removed")
	case "prune":
		err = cmdPrune(a)
	case "inspect":
		err = cmdInspect(a, rest)
	case "logs":
		err = cmdLogs(a, rest)
	case "login":
		err = cmdLogin(a, rest)
	case "df":
		err = cmdDf()
	case "doctor":
		err = cmdDoctor(a)
	case "images":
		err = cmdImages(a, rest)
	case "kit":
		err = cmdKit(rest)
	case "secret":
		err = cmdSecret(a, rest)
	case "mcp":
		err = cmdMcp(a, rest)
	case "proxy":
		err = cmdProxy(a)
	case "ca":
		err = cmdCA()
	case "completion":
		err = cmdCompletion(rest)
	case "tui":
		err = cmdTUI(a)
	case "env":
		err = cmdEnv(a, rest)
	case "reset":
		err = cmdReset(a)
	case "settings":
		err = cmdSettings(a, rest)
	case "diagnose":
		err = cmdDiagnose(a)
	case "config":
		err = cmdConfig()
	case "version":
		fmt.Printf("psbx %s\n", Version)
	case "help":
		usage()
	default:
		err = fmt.Errorf("unknown command %q (try: psbx help)", cmd)
	}
	if err != nil {
		return fail(err)
	}
	return 0
}

func usage() {
	fmt.Print(`psbx — microVM-isolated agent sandboxes on podman + krun

  psbx run [agent] [path]      create if needed, start the agent (default: cwd)
  psbx create [agent] [path]   create without starting
  psbx ls                      list sandboxes
  psbx exec NAME -- CMD...     run a command inside the VM (over ssh)
  psbx shell [NAME]            interactive shell in the VM
  psbx cp SRC DST              NAME:/path on either side
  psbx port add NAME [B:]H[:G]  publish a guest port on the host
  psbx port ls|rm              list and remove published ports
  psbx stop|start|rm NAME...   lifecycle
  psbx prune                   remove every stopped sandbox
  psbx inspect NAME            how the sandbox is wired
  psbx logs NAME               agent console output
  psbx login NAME              refresh agent credentials from the host
  psbx df                      disk per sandbox
  psbx doctor                  host readiness for microVMs

  psbx images build|ls         guest images (one-off build)
  psbx kit ls|show|new|path    sandbox kits
  psbx secret set|ls|rm        secrets handed to sandboxes
  psbx mcp ls|init|enable|serve|snippet
  psbx proxy --allow HOST      egress allowlist proxy
  psbx config                  resolved configuration
  psbx tui                     interactive dashboard
  psbx env ls|up|down          declarative sandboxes from psbxenv.toml
  psbx settings set K=V        write a config value
  psbx diagnose                write a diagnostics bundle
  psbx reset                   delete every sandbox, image and cache
  psbx completion bash|zsh|fish  shell completion

run flags: -n/--name -k/--kit -e/--env --agent --cpus --ram --no-workspace
           --clone (host repo read-only, agent gets a private clone) -p/--publish
           --proxy --allow -q/--quiet   (append "-- CMD" to override the agent)
`)
}

func resolveTargets(a *Args, rest []string) (string, string) {
	agentName := a.Str("agent")
	workspace := ""
	if len(rest) > 0 {
		if _, ok := agents.Get(rest[0]); ok {
			agentName = rest[0]
			if len(rest) > 1 {
				workspace = rest[1]
			}
		} else {
			workspace = rest[0]
		}
	}
	if a.Bool("no-workspace") {
		workspace = ""
	} else if workspace == "" {
		if cwd, err := os.Getwd(); err == nil {
			workspace = cwd
		}
	}
	return agentName, workspace
}

func defaultName(workspace, agentName string) string {
	if workspace != "" {
		return spec.Sanitize(filepath.Base(workspace))
	}
	if agentName != "" {
		return spec.Sanitize(agentName)
	}
	return "sandbox"
}

func envPairs(items []string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range items {
		idx := strings.IndexByte(item, '=')
		if idx <= 0 {
			return nil, fmt.Errorf("--env expects K=V, got %q", item)
		}
		out[item[:idx]] = item[idx+1:]
	}
	return out, nil
}

func buildSpec(a *Args, rest []string) (*spec.Spec, config.Config, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, cfg, err
	}
	agentName, workspace := resolveTargets(a, rest)
	var kitList []kits.Kit
	for _, name := range a.List("kit") {
		k, err := kits.Load(name)
		if err != nil {
			return nil, cfg, err
		}
		kitList = append(kitList, k)
	}
	env, err := envPairs(a.List("env"))
	if err != nil {
		return nil, cfg, err
	}
	name := a.Str("name")
	if name == "" {
		name = defaultName(workspace, agentName)
	}
	o := spec.Overrides{
		Name:       name,
		Agent:      agentName,
		CPUs:       a.IntOr("cpus", 0),
		RAMMiB:     a.IntOr("ram", 0),
		Env:        env,
		Command:    a.Pass,
		Clone:      a.Bool("clone"),
		Workspaces: a.List("workspace"),
		GPU:        a.Bool("gpu"),
	}
	s, err := spec.Build(name, agentName, workspace, kitList, cfg, o)
	return s, cfg, err
}

func warnMemory(s *spec.Spec) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				return
			}
			kb, _ := strconv.Atoi(fields[1])
			avail := kb / 1024
			if avail < s.RAMAnnotation()+512 {
				fmt.Fprintf(os.Stderr, "psbx: only %d MiB free, sandbox wants %d MiB — lower it with --ram\n", avail, s.RAMAnnotation())
			}
			return
		}
	}
}

func applyKitMCP(s *spec.Spec) {
	names := mcp.EnabledFor(s.Name)
	for _, k := range s.Kits {
		names = append(names, k.MCP.Enable...)
	}
	if len(names) == 0 {
		return
	}
	if err := mcp.SetEnabled(s.Name, names); err != nil {
		return
	}
	_ = mcp.ApplyClaude(s.Name, names)
	fmt.Printf("psbx: mcp enabled for %s: %s\n", s.Name, strings.Join(names, ", "))
	for _, name := range names {
		fmt.Printf("psbx: start its bridge with: psbx mcp serve %s\n", name)
	}
}

func applyPublish(s *spec.Spec, items []string) error {
	for _, item := range items {
		pb, err := spec.ParsePort(item)
		if err != nil {
			return err
		}
		s.Ports = append(s.Ports, pb)
	}
	return nil
}

func cmdRun(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	s, cfg, err := buildSpec(a, rest)
	if err != nil {
		return err
	}
	warnMemory(s)
	if a.Bool("proxy") {
		url, err := startProxy(p, cfg, a.List("allow"), a.Bool("enforce"))
		if err != nil {
			return err
		}
		s.Proxy = url
	}
	s.Enforce = a.Bool("enforce")
	if err := applyPublish(s, a.List("publish")); err != nil {
		return err
	}
	if _, found := sandbox.Find(p, s.Name); !found {
		if err := sandbox.Create(p, s, false, a.Bool("quiet")); err != nil {
			return err
		}
		applyKitMCP(s)
	}
	return sandbox.Run(p, s, a.Bool("quiet"))
}

func cmdCreate(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	s, cfg, err := buildSpec(a, rest)
	if err != nil {
		return err
	}
	warnMemory(s)
	if a.Bool("proxy") {
		url, err := startProxy(p, cfg, a.List("allow"), a.Bool("enforce"))
		if err != nil {
			return err
		}
		s.Proxy = url
	}
	s.Enforce = a.Bool("enforce")
	if err := applyPublish(s, a.List("publish")); err != nil {
		return err
	}
	if err := sandbox.Create(p, s, a.Bool("force"), a.Bool("quiet")); err != nil {
		return err
	}
	applyKitMCP(s)
	fmt.Printf("psbx: created %s (%s, %d vCPU, %d MiB)\n", s.Name, s.Agent.Name, s.CPUAnnotation(), s.RAMAnnotation())
	return nil
}

func cmdLs(a *Args) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	rows, err := sandbox.List(p)
	if err != nil {
		return err
	}
	if a.Bool("json") {
		data, _ := json.MarshalIndent(rows, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	if len(rows) == 0 {
		fmt.Println("no sandboxes. psbx run claude")
		return nil
	}
	if a.Bool("quiet") {
		for _, r := range rows {
			fmt.Println(r.Name)
		}
		return nil
	}
	table := [][]string{{"NAME", "AGENT", "STATUS", "CPU", "RAM", "WORKSPACE"}}
	for _, r := range rows {
		ram := "-"
		if r.RAM != "" {
			ram = r.RAM + "M"
		}
		ws := r.Workspace
		if ws == "" {
			ws = "(none)"
		}
		table = append(table, []string{r.Name, r.Agent, r.Status, orDash(r.CPUs), ram, ws})
	}
	printTable(table)
	return nil
}

func orDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func printTable(rows [][]string) {
	if len(rows) == 0 {
		return
	}
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			if i < len(widths) && len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}
	for idx, row := range rows {
		parts := make([]string, len(row))
		for i, cell := range row {
			parts[i] = padRight(cell, widths[i])
		}
		fmt.Println(strings.TrimRight(strings.Join(parts, "  "), " "))
		if idx == 0 {
			lines := make([]string, len(widths))
			for i, w := range widths {
				lines[i] = strings.Repeat("-", w)
			}
			fmt.Println(strings.Join(lines, "  "))
		}
	}
}

func padRight(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return s + strings.Repeat(" ", width-len(s))
}

func cmdExec(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return fmt.Errorf("psbx exec NAME -- command")
	}
	if len(a.Pass) == 0 {
		return fmt.Errorf("psbx exec NAME -- command")
	}
	return sandbox.Exec(p, rest[0], a.Pass, nil)
}

func cmdShell(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	name := ""
	if len(rest) > 0 {
		name = rest[0]
	} else {
		rows, err := sandbox.List(p)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Status == "running" {
				name = r.Name
				break
			}
		}
		if name == "" {
			return fmt.Errorf("no running sandbox — psbx run <agent>")
		}
	}
	tty := true
	return sandbox.Exec(p, name, []string{"bash", "-l"}, &tty)
}

func cmdCp(rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if len(rest) < 2 {
		return fmt.Errorf("psbx cp SRC DST")
	}
	return sandbox.Copy(p, rest[0], rest[1])
}

func cmdPort(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	sub := "ls"
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch sub {
	case "add":
		if len(rest) < 3 {
			return fmt.Errorf("psbx port add NAME [BIND:]HOST[:GUEST]")
		}
		fmt.Println("psbx: ports are published by podman, so the sandbox is recreated (filesystem is kept)")
		pb, err := sandbox.AddPort(p, rest[1], rest[2], false)
		if err != nil {
			return err
		}
		fmt.Printf("psbx: %s:%d -> %s:%d\n", pb.Bind, pb.Host, rest[1], pb.Guest)
		return nil
	case "ls":
		name := ""
		if len(rest) > 1 {
			name = rest[1]
		}
		list, err := sandbox.ListPorts(p, name)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("no published ports")
			return nil
		}
		table := [][]string{{"BIND", "HOST", "GUEST"}}
		for _, pb := range list {
			table = append(table, []string{pb.Bind, fmt.Sprint(pb.Host), fmt.Sprint(pb.Guest)})
		}
		printTable(table)
		return nil
	case "rm":
		if len(rest) < 3 {
			return fmt.Errorf("psbx port rm NAME HOSTPORT")
		}
		port, convErr := strconv.Atoi(rest[2])
		if convErr != nil {
			return fmt.Errorf("bad port %q", rest[2])
		}
		if err := sandbox.RemovePort(p, rest[1], port, false); err != nil {
			return err
		}
		fmt.Printf("psbx: unpublished %d\n", port)
		return nil
	}
	return fmt.Errorf("psbx port add|ls|rm")
}

func cmdEach(names []string, fn func(*podman.Podman, string) error, verb string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return fmt.Errorf("give at least one sandbox name")
	}
	for _, name := range names {
		if err := fn(p, name); err != nil {
			return err
		}
		fmt.Printf("psbx: %s %s\n", verb, name)
	}
	return nil
}

func cmdPrune(a *Args) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if a.Bool("dry-run") {
		rows, err := sandbox.List(p)
		if err != nil {
			return err
		}
		found := false
		for _, r := range rows {
			if r.Status != "running" && r.Status != "paused" {
				fmt.Println(r.Name)
				found = true
			}
		}
		if !found {
			fmt.Println("nothing to prune")
		}
		return nil
	}
	removed, err := sandbox.Prune(p)
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		fmt.Println("psbx: nothing to prune")
		return nil
	}
	fmt.Printf("psbx: removed %d sandbox(es): %s\n", len(removed), strings.Join(removed, ", "))
	return nil
}

func cmdInspect(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return fmt.Errorf("psbx inspect NAME")
	}
	row, found := sandbox.Find(p, rest[0])
	if !found {
		return fmt.Errorf("no such sandbox: %s", rest[0])
	}
	meta := sandbox.ReadMeta(row.Name)
	enabled := mcp.EnabledFor(row.Name)
	if a.Bool("json") {
		payload := map[string]any{"podman": row, "meta": meta, "mcp": enabled}
		data, _ := json.MarshalIndent(payload, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	fmt.Printf("name       %s\n", row.Name)
	fmt.Printf("agent      %s\n", row.Agent)
	fmt.Printf("status     %s\n", row.Status)
	fmt.Printf("workspace  %s\n", orNone(row.Workspace))
	fmt.Printf("resources  %s vCPU / %s MiB\n", row.CPUs, row.RAM)
	fmt.Printf("image      %s\n", orNone(meta.Image))
	fmt.Printf("kits       %s\n", orNone(row.Kits))
	if meta.SSHPort > 0 {
		fmt.Printf("ssh        ssh -p %d -i %s agent@127.0.0.1\n", meta.SSHPort, meta.SSHKey)
	}
	if len(meta.Mounts) > 0 {
		fmt.Println("mounts")
		for _, m := range meta.Mounts {
			fmt.Printf("  %s -> %s (%s)\n", m.Host, m.Guest, m.Mode)
		}
	}
	if len(meta.Secrets) > 0 {
		fmt.Printf("secrets    %s\n", strings.Join(meta.Secrets, ", "))
	}
	if len(enabled) > 0 {
		fmt.Printf("mcp        %s\n", strings.Join(enabled, ", "))
	}
	return nil
}

func orNone(v string) string {
	if v == "" {
		return "(none)"
	}
	return v
}

func cmdLogs(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return fmt.Errorf("psbx logs NAME")
	}
	tail := a.IntOr("lines", 60)
	if a.Str("lines") == "" {
		tail = 60
	}
	out, err := sandbox.Logs(p, rest[0], tail)
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}

func cmdLogin(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return fmt.Errorf("psbx login NAME")
	}
	row, found := sandbox.Find(p, rest[0])
	if !found {
		return fmt.Errorf("no such sandbox: %s", rest[0])
	}
	meta := sandbox.ReadMeta(row.Name)
	agentName := a.Str("agent")
	if agentName == "" {
		agentName = row.Agent
	}
	agent, ok := agents.Get(agentName)
	if !ok {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	s, err := spec.Build(row.Name, agent.Name, meta.Workspace, nil, cfg, spec.Overrides{Name: row.Name, Agent: agent.Name})
	if err != nil {
		return err
	}
	seeded, err := spec.SeedAgentConfig(s, true)
	if err != nil {
		return err
	}
	for _, r := range seeded {
		fmt.Printf("  %s: %s\n", r.Path, r.How)
	}
	if row.Status == "running" {
		fmt.Fprintf(os.Stderr, "psbx: sandbox is running; restart it to pick up new credentials: psbx stop %s\n", row.Name)
	}
	return nil
}

func cmdDf() error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	rows, sizes, total, err := sandbox.DiskUsage(p)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Println("no sandboxes")
		return nil
	}
	for _, r := range rows {
		fmt.Printf("%-24s %s\n", r.Name, humanBytes(sizes[r.Name]))
	}
	fmt.Printf("%-24s %s\n", "total", humanBytes(total))
	return nil
}

func humanBytes(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	value := float64(n)
	for _, unit := range units {
		if value < 1024 || unit == "TiB" {
			if unit == "B" {
				return fmt.Sprintf("%dB", n)
			}
			return fmt.Sprintf("%.1f%s", value, unit)
		}
		value /= 1024
	}
	return fmt.Sprintf("%dB", n)
}

func cmdDoctor(a *Args) error {
	p := podman.New()
	if p.Version() == "" {
		p = nil
	}
	results := doctor.Run(p)
	if a.Bool("json") {
		data, _ := json.MarshalIndent(results, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	marks := map[string]string{doctor.OK: "ok", doctor.Warn: "WARN", doctor.Bad: "FAIL", doctor.Info: "info"}
	for _, r := range results {
		fmt.Printf("  %-5s %-16s %s\n", marks[r.Status], r.Check, r.Detail)
	}
	counts := doctor.Summarize(results)
	if counts[doctor.Bad] > 0 {
		fmt.Println("\npsbx will not run until the FAIL lines are fixed.")
		return fmt.Errorf("%d check(s) failed", counts[doctor.Bad])
	}
	if counts[doctor.Warn] > 0 {
		fmt.Println("\nRuns, but check the WARN lines.")
	}
	return nil
}

func cmdImages(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	sub := "ls"
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch sub {
	case "build":
		if len(rest) > 1 {
			agent, ok := agents.Get(rest[1])
			if !ok {
				return fmt.Errorf("unknown agent: %s", rest[1])
			}
			tag, err := images.EnsureAgent(p, agent, a.Bool("force"), false)
			if err != nil {
				return err
			}
			fmt.Printf("psbx: %s\n", tag)
			return nil
		}
		base, err := images.EnsureBase(p, a.Bool("force"), false)
		if err != nil {
			return err
		}
		fmt.Printf("psbx: %s\n", base)
		for _, agent := range agents.All {
			tag, err := images.EnsureAgent(p, agent, a.Bool("force"), false)
			if err != nil {
				return err
			}
			fmt.Printf("psbx: %s\n", tag)
		}
		return nil
	case "ls":
		names, err := p.Images()
		if err != nil {
			return err
		}
		for _, name := range names {
			fmt.Println(name)
		}
		return nil
	}
	return fmt.Errorf("psbx images build|ls")
}

func cmdKit(rest []string) error {
	sub := "ls"
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch sub {
	case "ls":
		found := kits.List()
		if len(found) == 0 {
			fmt.Println("no kits found")
			return nil
		}
		for _, name := range kits.SortedNames(found) {
			fmt.Printf("%-20s %s\n", name, found[name].Description)
		}
		return nil
	case "show":
		if len(rest) < 2 {
			return fmt.Errorf("psbx kit show NAME")
		}
		k, err := kits.Load(rest[1])
		if err != nil {
			return err
		}
		fmt.Printf("# resolved from %s\n", k.Source)
		if err := toml.NewEncoder(os.Stdout).Encode(k); err != nil {
			return err
		}
		return nil
	case "new":
		if len(rest) < 2 {
			return fmt.Errorf("psbx kit new NAME")
		}
		target := filepath.Join(".", ".psbx", "kits", rest[1]+".toml")
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("already exists: %s", target)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(kits.Scaffold(rest[1])), 0o644); err != nil {
			return err
		}
		fmt.Println(target)
		return nil
	case "path":
		for _, path := range kits.SearchPaths() {
			fmt.Println(path)
		}
		return nil
	}
	return fmt.Errorf("psbx kit ls|show|new|path")
}

func readSecret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	off := exec.Command("stty", "-echo")
	off.Stdin = os.Stdin
	_ = off.Run()
	defer func() {
		on := exec.Command("stty", "echo")
		on.Stdin = os.Stdin
		_ = on.Run()
		fmt.Fprintln(os.Stderr)
	}()
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line), err
}

func cmdSecret(a *Args, rest []string) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	sub := "ls"
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch sub {
	case "set":
		if len(rest) < 2 {
			return fmt.Errorf("psbx secret set NAME")
		}
		var value string
		if a.Bool("stdin") {
			data, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			value = strings.TrimRight(string(data), "\n")
		} else {
			value, err = readSecret("value for " + rest[1] + ": ")
			if err != nil {
				return err
			}
		}
		if value == "" {
			return fmt.Errorf("empty secret")
		}
		if err := p.SecretCreate(rest[1], value); err != nil {
			return err
		}
		fmt.Printf("psbx: stored secret %s\n", rest[1])
		return nil
	case "ls":
		names, err := p.SecretNames()
		if err != nil {
			return err
		}
		for _, name := range names {
			fmt.Println(name)
		}
		return nil
	case "rm":
		if len(rest) < 2 {
			return fmt.Errorf("psbx secret rm NAME")
		}
		if err := p.SecretRemove(rest[1]); err != nil {
			return err
		}
		fmt.Printf("psbx: removed secret %s\n", rest[1])
		return nil
	}
	return fmt.Errorf("psbx secret set|ls|rm")
}

func cmdMcp(a *Args, rest []string) error {
	sub := "ls"
	if len(rest) > 0 {
		sub = rest[0]
	}
	switch sub {
	case "init":
		path, err := mcp.WriteExampleConfig()
		if err != nil {
			return err
		}
		fmt.Println(path)
		return nil
	case "ls":
		defs := mcp.Servers()
		sandboxName := a.Str("sandbox")
		if sandboxName != "" {
			enabled := map[string]bool{}
			for _, n := range mcp.EnabledFor(sandboxName) {
				enabled[n] = true
			}
			for _, name := range mcp.Names(defs) {
				mark := " "
				if enabled[name] {
					mark = "*"
				}
				fmt.Printf(" %s %s\n", mark, name)
			}
			return nil
		}
		fmt.Printf("config %s\n", paths.MCPFile())
		fmt.Printf("servers: %s\n", strings.Join(mcp.Names(defs), ", "))
		p, err := openPodman()
		if err != nil {
			return nil
		}
		rows, err := sandbox.List(p)
		if err != nil {
			return nil
		}
		for _, r := range rows {
			if enabled := mcp.EnabledFor(r.Name); len(enabled) > 0 {
				fmt.Printf("  %-20s %s\n", r.Name, strings.Join(enabled, ", "))
			}
		}
		return nil
	case "enable", "disable":
		if len(rest) < 2 {
			return fmt.Errorf("psbx mcp %s SERVER... --sandbox NAME", sub)
		}
		sandboxName := a.Str("sandbox")
		if sandboxName == "" {
			return fmt.Errorf("--sandbox is required")
		}
		current := map[string]bool{}
		for _, n := range mcp.EnabledFor(sandboxName) {
			current[n] = true
		}
		for _, n := range rest[1:] {
			if sub == "enable" {
				current[n] = true
			} else {
				delete(current, n)
			}
		}
		var names []string
		for n := range current {
			names = append(names, n)
		}
		if err := mcp.SetEnabled(sandboxName, names); err != nil {
			return err
		}
		if err := mcp.ApplyClaude(sandboxName, names); err != nil {
			return err
		}
		fmt.Printf("psbx: %s mcp -> %s\n", sandboxName, orNone(strings.Join(names, ", ")))
		return nil
	case "serve":
		if len(rest) < 2 {
			return fmt.Errorf("psbx mcp serve SERVER")
		}
		p, err := openPodman()
		if err != nil {
			return err
		}
		return mcp.Serve(p, rest[1], a.IntOr("port", 0))
	case "snippet":
		if len(rest) < 2 {
			return fmt.Errorf("psbx mcp snippet SERVER")
		}
		fmt.Println(mcp.Snippet(rest[1]))
		return nil
	case "gateway":
		sandboxName := a.Str("sandbox")
		if sandboxName == "" {
			return fmt.Errorf("psbx mcp gateway --sandbox NAME")
		}
		p, err := openPodman()
		if err != nil {
			return err
		}
		enabled := mcp.EnabledFor(sandboxName)
		if len(enabled) == 0 {
			return fmt.Errorf("no mcp servers enabled for %s (psbx mcp enable ...)", sandboxName)
		}
		port := a.IntOr("port", 9100)
		gw := &mcp.Gateway{
			Podman:  p,
			Servers: mcp.Servers(),
			Enabled: enabled,
			Allow:   mcp.AllowTools(sandboxName),
		}
		return gw.Serve(fmt.Sprintf("127.0.0.1:%d", port))
	case "policy":
		sandboxName := a.Str("sandbox")
		if sandboxName == "" {
			return fmt.Errorf("--sandbox is required")
		}
		sub := "ls"
		if len(rest) > 1 {
			sub = rest[1]
		}
		switch sub {
		case "ls":
			tools := mcp.AllowTools(sandboxName)
			if len(tools) == 0 {
				fmt.Printf("psbx: %s allows every tool of its enabled servers\n", sandboxName)
				return nil
			}
			for _, tool := range tools {
				fmt.Println(tool)
			}
			return nil
		case "add", "rm":
			if len(rest) < 3 {
				return fmt.Errorf("psbx mcp policy %s TOOL --sandbox NAME", sub)
			}
			current := mcp.AllowTools(sandboxName)
			if sub == "add" {
				current = append(current, rest[2])
			} else {
				var keep []string
				for _, tool := range current {
					if tool != rest[2] {
						keep = append(keep, tool)
					}
				}
				current = keep
			}
			if err := mcp.SetAllowTools(sandboxName, current); err != nil {
				return err
			}
			fmt.Printf("psbx: %s policy -> %s\n", sandboxName, strings.Join(mcp.AllowTools(sandboxName), ", "))
			return nil
		}
		return fmt.Errorf("psbx mcp policy ls|add|rm --sandbox NAME")
	}
	_ = a
	{
	}
	return fmt.Errorf("psbx mcp ls|init|enable|disable|serve|snippet")
}

// HostProxyAddr is the address a sandbox uses to reach the host-side proxy.
// pasta maps the host loopback to this address inside the guest.
func HostProxyAddr(port int) string {
	return fmt.Sprintf("169.254.169.254:%d", port)
}

func resolveRules(p *podman.Podman, cfg config.Config) []proxy.InjectRule {
	var rules []proxy.InjectRule
	for _, inj := range cfg.Network.Inject {
		if inj.Host == "" || inj.Secret == "" {
			continue
		}
		value, err := p.SecretValue(inj.Secret)
		if err != nil || value == "" {
			fmt.Fprintf(os.Stderr, "psbx: inject rule for %s needs secret %s (run: psbx secret set %s)\n",
				inj.Host, inj.Secret, inj.Secret)
			continue
		}
		rules = append(rules, proxy.InjectRule{
			Host:     inj.Host,
			Header:   inj.Header,
			Secret:   inj.Secret,
			Prefix:   inj.Prefix,
			Sentinel: proxy.Sentinel(inj.Secret),
			Value:    value,
		})
	}
	return rules
}

func startProxy(p *podman.Podman, cfg config.Config, extra []string, transparent bool) (string, error) {
	allow := append([]string{}, cfg.Network.Allow...)
	allow = append(allow, extra...)
	port := cfg.Network.ProxyPort
	if port == 0 {
		port = 8899
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if conn, dialErr := net.DialTimeout("tcp", addr, time.Second); dialErr == nil {
			conn.Close()
			fmt.Fprintf(os.Stderr, "psbx: reusing the proxy already listening on %s\n", addr)
			return "http://" + HostProxyAddr(port), nil
		}
		return "", fmt.Errorf("cannot bind proxy on %s: %w", addr, err)
	}
	logger := log.New(os.Stderr, "psbx proxy: ", 0)
	if f, err := os.OpenFile(filepath.Join(paths.StateDir(), "proxy.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		logger = log.New(f, "", log.LstdFlags)
	}
	ca, err := proxy.LoadOrCreateCA(filepath.Join(paths.ConfigDir(), "ca"))
	if err != nil {
		return "", err
	}
	if err := proxy.SetUpstream(cfg.Network.UpstreamProxy); err != nil {
		return "", err
	}
	px := &proxy.Proxy{Allow: allow, Addr: addr, Log: logger, CA: ca, Rules: resolveRules(p, cfg)}
	go func() {
		if transparent {
			go func() {
				if err := px.ServeDNS(fmt.Sprintf("127.0.0.1:%d", port+1)); err != nil {
					fmt.Fprintf(os.Stderr, "psbx: dns filter unavailable: %v\n", err)
				}
			}()
			go func() { _ = px.ServeDNSTCP(fmt.Sprintf("127.0.0.1:%d", port+1)) }()
			_ = px.ServeTransparent(ln)
			return
		}
		_ = px.Serve(ln)
	}()
	return "http://" + HostProxyAddr(port), nil
}

func cmdProxy(a *Args) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	allow := append([]string{}, cfg.Network.Allow...)
	allow = append(allow, a.List("allow")...)
	if len(allow) == 0 {
		fmt.Fprintln(os.Stderr, "psbx: allowlist is empty — every request will be refused; pass --allow host")
	}
	port := a.IntOr("port", 0)
	if port == 0 {
		port = cfg.Network.ProxyPort
	}
	if port == 0 {
		port = 8899
	}
	p, err := openPodman()
	if err != nil {
		return err
	}
	ca, err := proxy.LoadOrCreateCA(filepath.Join(paths.ConfigDir(), "ca"))
	if err != nil {
		return err
	}
	rules := resolveRules(p, cfg)
	px := &proxy.Proxy{
		Allow: allow,
		Addr:  fmt.Sprintf("127.0.0.1:%d", port),
		Log:   log.New(os.Stderr, "", log.LstdFlags),
		CA:    ca,
		Rules: rules,
	}
	for _, rule := range rules {
		fmt.Printf("psbx: injecting %s on %s (sentinel %s)\n", rule.Secret, rule.Host, rule.Sentinel)
	}
	if a.Bool("transparent") {
		go func() {
			if err := px.ServeDNS(fmt.Sprintf("127.0.0.1:%d", port+1)); err != nil {
				fmt.Fprintf(os.Stderr, "psbx: dns filter unavailable: %v\n", err)
			}
		}()
		go func() { _ = px.ServeDNSTCP(fmt.Sprintf("127.0.0.1:%d", port+1)) }()
		fmt.Printf("psbx: transparent mode — DNATed egress is intercepted by SNI\n")
		return px.ListenTransparent()
	}
	return px.ListenAndServe()
}

func cmdCA() error {
	caDir := filepath.Join(paths.ConfigDir(), "ca")
	ca, err := proxy.LoadOrCreateCA(caDir)
	if err != nil {
		return err
	}
	fmt.Printf("ca         %s/ca.pem\n", caDir)
	fmt.Printf("key        %s/ca-key.pem (0600)\n", caDir)
	fmt.Printf("sandbox    mounted at /psbx/ca.pem, NODE_EXTRA_CA_CERTS set\n")
	fmt.Printf("valid      %d bytes of PEM\n", len(ca.PEM))
	return nil
}

func cmdConfig() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	state := "defaults"
	if _, err := os.Stat(paths.ConfigFile()); err == nil {
		state = "present"
	}
	fmt.Printf("config   %s (%s)\n", paths.ConfigFile(), state)
	fmt.Printf("mcp      %s\n", paths.MCPFile())
	fmt.Printf("state    %s\n", paths.StateDir())
	data, _ := json.MarshalIndent(cfg, "", "  ")
	fmt.Println(string(data))
	return nil
}
