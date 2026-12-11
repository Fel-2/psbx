// Package spec turns a config, an agent and a set of kits into the exact
// podman invocation for one sandbox.
package spec

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"psbx/internal/agents"
	"psbx/internal/assets"
	"psbx/internal/config"
	"psbx/internal/kits"
	"psbx/internal/paths"
	"psbx/internal/proxy"
)

const GuestHome = "/home/agent"

type PortBinding struct {
	Bind  string `json:"bind"`
	Host  int    `json:"host"`
	Guest int    `json:"guest"`
}

// ParsePort accepts PORT, HOST:GUEST or BIND:HOST:GUEST.
func ParsePort(text string) (PortBinding, error) {
	parts := strings.Split(text, ":")
	bind := "127.0.0.1"
	var hostText, guestText string
	switch len(parts) {
	case 1:
		hostText, guestText = parts[0], parts[0]
	case 2:
		hostText, guestText = parts[0], parts[1]
	case 3:
		bind = parts[0]
		if bind == "" || bind == "*" {
			bind = "0.0.0.0"
		}
		hostText, guestText = parts[1], parts[2]
	default:
		return PortBinding{}, fmt.Errorf("bad port spec %q", text)
	}
	host, err := strconv.Atoi(hostText)
	if err != nil {
		return PortBinding{}, fmt.Errorf("bad port %q", text)
	}
	guest := host
	if guestText != "" {
		guest, err = strconv.Atoi(guestText)
		if err != nil {
			return PortBinding{}, fmt.Errorf("bad guest port in %q", text)
		}
	}
	return PortBinding{Bind: bind, Host: host, Guest: guest}, nil
}

type Mount struct {
	Host  string `json:"host"`
	Guest string `json:"guest"`
	Mode  string `json:"mode"`
}

type Meta struct {
	Name           string            `json:"name"`
	Agent          string            `json:"agent"`
	Image          string            `json:"image"`
	Workspace      string            `json:"workspace"`
	GuestWorkspace string            `json:"guest_workspace"`
	Command        []string          `json:"command"`
	Env            map[string]string `json:"env"`
	Mounts         []Mount           `json:"mounts"`
	Secrets        []string          `json:"secrets"`
	CPUs           int               `json:"cpus"`
	RAMMiB         int               `json:"ram_mib"`
	Kits           []string          `json:"kits"`
	Ports          []PortBinding     `json:"ports,omitempty"`
	HooksDir       string            `json:"hooks_dir,omitempty"`
	SSHPort        int               `json:"ssh_port"`
	SSHKey         string            `json:"ssh_key"`
}

type Spec struct {
	Name           string
	Agent          agents.Agent
	Image          string
	Cfg            config.Config
	Workspace      string
	GuestWorkspace string
	Command        []string
	Env            map[string]string
	Mounts         []Mount
	Secrets        []string
	CPUs           int
	RAMMiB         int
	Kits           []kits.Kit
	Hostname       string
	Proxy          string
	Enforce        bool
	HooksDir       string
	GPU            bool
	Ports          []PortBinding
	SSHPort        int
	SSHKey         string
	SSHPub         string
}

func (s *Spec) Container() string { return "psbx-" + s.Name }

func (s *Spec) CPUAnnotation() int {
	c := s.CPUs
	if c < 1 {
		c = 1
	}
	if c > 16 {
		c = 16
	}
	return c
}

func (s *Spec) RAMAnnotation() int {
	r := s.RAMMiB
	if r < 128 {
		r = 128
	}
	return r
}

func (s *Spec) Meta() Meta {
	env := make(map[string]string, len(s.Env))
	for k, v := range s.Env {
		env[k] = v
	}
	kitNames := make([]string, 0, len(s.Kits))
	for _, k := range s.Kits {
		kitNames = append(kitNames, k.Name)
	}
	return Meta{
		Name:           s.Name,
		Agent:          s.Agent.Name,
		Image:          s.Image,
		Workspace:      s.Workspace,
		GuestWorkspace: s.GuestWorkspace,
		Command:        s.Command,
		Env:            env,
		Mounts:         s.Mounts,
		Secrets:        s.Secrets,
		CPUs:           s.CPUs,
		RAMMiB:         s.RAMMiB,
		Kits:           kitNames,
		Ports:          s.Ports,
		HooksDir:       s.HooksDir,
		SSHPort:        s.SSHPort,
		SSHKey:         s.SSHKey,
	}
}

type Overrides struct {
	Name       string
	Agent      string
	CPUs       int
	RAMMiB     int
	Env        map[string]string
	Command    []string
	Proxy      string
	Clone      bool
	Workspaces []string
	GPU        bool
}

// ExpandMount parses "host -> /guest:ro" style kit mount values.
func ExpandMount(host, guest string) Mount {
	hostPath := host
	if strings.HasPrefix(hostPath, "~") {
		hostPath = filepath.Join(paths.Home(), strings.TrimPrefix(hostPath, "~"))
	}
	guestPath := guest
	mode := "rw"
	if idx := strings.LastIndex(guestPath, ":"); idx >= 0 {
		tail := guestPath[idx+1:]
		if tail == "ro" || tail == "rw" {
			mode = tail
			guestPath = guestPath[:idx]
		}
	}
	if guestPath == "" {
		guestPath = hostPath
	}
	return Mount{Host: hostPath, Guest: guestPath, Mode: mode}
}

func kitWorkspace(kitList []kits.Kit) string {
	for _, k := range kitList {
		if p := k.Workspace.Path; p != "" && p != "same" {
			return p
		}
	}
	return ""
}

// Build assembles a Spec. Precedence: defaults, then kits, then CLI overrides.
func Build(name, agentName, workspace string, kitList []kits.Kit, cfg config.Config, o Overrides) (*Spec, error) {
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = cfg.Agent()
	}
	agent, ok := agents.Get(agentName)
	if !ok {
		return nil, fmt.Errorf("unknown agent %q (have: %s)", agentName, strings.Join(agents.Names(), ", "))
	}
	for _, k := range kitList {
		if k.Agent == "" {
			continue
		}
		alt, ok := agents.Get(k.Agent)
		if !ok {
			return nil, fmt.Errorf("kit %q names unknown agent %q", k.Name, k.Agent)
		}
		agent = alt
	}
	if o.Agent != "" {
		alt, ok := agents.Get(o.Agent)
		if !ok {
			return nil, fmt.Errorf("unknown agent %q", o.Agent)
		}
		agent = alt
	}

	resolvedName := o.Name
	if resolvedName == "" {
		resolvedName = name
	}
	s := &Spec{
		Name:      Sanitize(resolvedName),
		Agent:     agent,
		Cfg:       cfg,
		Command:   append([]string{}, agent.Command...),
		Env:       map[string]string{},
		CPUs:      cfg.CPUS(),
		RAMMiB:    cfg.DefaultRAMMiB(),
		Kits:      kitList,
		Hostname:  fmt.Sprintf("%s.%s", Sanitize(resolvedName), cfg.Sandbox.HostnameSuffix),
		Workspace: "",
	}
	if s.RAMMiB <= 0 {
		s.RAMMiB = cfg.DefaultRAMMiB()
	}

	guestWS := kitWorkspace(kitList)
	for _, k := range kitList {
		if len(k.Command) > 0 {
			s.Command = append([]string{}, k.Command...)
		}
		for key, val := range k.EnvOr() {
			s.Env[key] = val
		}
		if k.Resources.CPUs > 0 {
			s.CPUs = k.Resources.CPUs
		}
		if k.Resources.RAMMiB > 0 {
			s.RAMMiB = k.Resources.RAMMiB
		}
		if k.Image != "" {
			s.Image = k.Image
		}
		for host, guest := range k.MountsOr() {
			s.Mounts = append(s.Mounts, ExpandMount(host, guest))
		}
	}

	if workspace != "" {
		abs, err := filepath.Abs(workspace)
		if err != nil {
			return nil, err
		}
		abs = filepath.Clean(abs)
		st, err := os.Stat(abs)
		if err != nil || !st.IsDir() {
			return nil, fmt.Errorf("workspace is not a directory: %s", abs)
		}
		s.Workspace = abs
		if guestWS == "" {
			guestWS = abs
		}
	}
	if guestWS == "" {
		guestWS = GuestHome + "/workspace"
	}
	s.GuestWorkspace = guestWS
	if s.Workspace != "" {
		s.Mounts = append(s.Mounts, Mount{Host: s.Workspace, Guest: guestWS, Mode: "rw"})
	}

	if o.CPUs > 0 {
		s.CPUs = o.CPUs
	}
	if o.RAMMiB > 0 {
		s.RAMMiB = o.RAMMiB
	}
	for k, v := range o.Env {
		s.Env[k] = v
	}
	if len(o.Command) > 0 {
		s.Command = append([]string{}, o.Command...)
	}

	if o.Clone && s.Workspace != "" {
		// the host repo becomes a read-only source; the agent gets its own copy
		kept := s.Mounts[:0]
		for _, m := range s.Mounts {
			if m.Host == s.Workspace {
				continue
			}
			kept = append(kept, m)
		}
		s.Mounts = kept
		s.Mounts = append(s.Mounts, Mount{Host: s.Workspace, Guest: "/run/sandbox/source", Mode: "ro"})
		if kitWorkspace(kitList) == "" {
			s.GuestWorkspace = GuestHome + "/workspace"
		}
		s.Env["PSBX_CLONE"] = "1"
		s.Env["PSBX_WORKDIR"] = s.GuestWorkspace
	}
	for _, extra := range o.Workspaces {
		host, guest := extra, ""
		if idx := strings.Index(extra, ":"); idx > 0 && !strings.HasPrefix(extra, "/") {
			host, guest = extra[:idx], extra[idx+1:]
		} else if idx := strings.LastIndex(extra, ":"); idx > 0 && strings.HasPrefix(extra, "/") {
			host, guest = extra[:idx], extra[idx+1:]
		}
		abs, err := filepath.Abs(host)
		if err != nil {
			return nil, err
		}
		if st, err := os.Stat(abs); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("extra workspace is not a directory: %s", abs)
		}
		if guest == "" {
			guest = abs
		}
		s.Mounts = append(s.Mounts, Mount{Host: abs, Guest: guest, Mode: "rw"})
	}
	if cfg.Sandbox.Skills {
		if skills := filepath.Join(paths.Home(), ".agents", "skills"); dirExists(skills) {
			s.Mounts = append(s.Mounts, Mount{Host: skills, Guest: GuestHome + "/.agents/skills", Mode: "ro"})
		}
	}
	for host, guest := range cfg.Mounts {
		s.Mounts = append(s.Mounts, ExpandMount(host, guest))
	}
	for _, rel := range agent.ConfigPaths {
		s.Mounts = append(s.Mounts, Mount{
			Host:  filepath.Join(paths.SandboxDir(s.Name), "home", rel),
			Guest: GuestHome + "/" + rel,
			Mode:  "rw",
		})
	}
	for _, name := range cfg.Env.Passthrough {
		if v := os.Getenv(name); v != "" {
			s.Env[name] = v
		}
	}
	s.Proxy = o.Proxy
	s.GPU = o.GPU
	return s, nil
}

// CreateArgs renders the podman create argv for this sandbox.
func CreateArgs(s *Spec) []string {
	args := []string{
		"--name", s.Container(),
		"--label", "psbx.sandbox=" + s.Name,
		"--label", "psbx.agent=" + s.Agent.Name,
		"--label", "psbx.workspace=" + s.Workspace,
		"--label", fmt.Sprintf("psbx.created=%d", nowUnix()),
		"--label", "psbx.kits=" + strings.Join(kitNames(s.Kits), ","),
		"--label", fmt.Sprintf("psbx.cpus=%d", s.CPUs),
		"--label", fmt.Sprintf("psbx.ram=%d", s.RAMMiB),
		"--label", "psbx.image=" + s.Image,
		"--runtime", runtimeName(s.Cfg),
		"--annotation", fmt.Sprintf("krun.cpus=%d", s.CPUAnnotation()),
		"--annotation", fmt.Sprintf("krun.ram_mib=%d", s.RAMAnnotation()),
		"--hostname", s.Hostname,
		"--userns", s.Cfg.Runtime.UserNS,
		"--user", "0",
		"--workdir", s.GuestWorkspace,
		"--interactive",
		"--tty",
	}
	if s.Cfg.CgroupsDisabled() {
		args = append(args, "--cgroups=disabled")
	} else {
		args = append(args,
			"--memory", fmt.Sprintf("%dm", s.RAMAnnotation()),
			"--cpus", fmt.Sprint(s.CPUAnnotation()))
	}
	if kvm := s.Cfg.Runtime.KVMDevice; kvm != "" {
		if _, err := os.Stat(kvm); err == nil {
			args = append(args, "-v", kvm+":"+kvm)
		}
	}
	if s.GPU {
		args = append(args, "--annotation", "krun.gpu_flags=1")
		if dirExists("/dev/dri") {
			args = append(args, "--device", "/dev/dri")
		}
	}
	if s.Cfg.Runtime.DNSUseTCP {
		args = append(args, "--dns-option", "use-vc")
	}
	args = append(args, "--shm-size", "512m")
	if entrypoint, err := EnsureEntrypoint(); err == nil {
		args = append(args, "-v", entrypoint+":/usr/local/bin/psbx-entrypoint:ro")
	}
	if s.SSHPort > 0 && s.SSHPub != "" {
		args = append(args, "-p", fmt.Sprintf("127.0.0.1:%d:22", s.SSHPort))
		args = append(args, "-v", s.SSHPub+":"+GuestHome+"/.ssh/authorized_keys:ro")
		args = append(args, "-e", "PSBX_SSH=1")
	}
	for _, pb := range s.Ports {
		bind := pb.Bind
		if bind == "" {
			bind = "127.0.0.1"
		}
		args = append(args, "-p", fmt.Sprintf("%s:%d:%d", bind, pb.Host, pb.Guest))
	}
	for _, m := range s.Mounts {
		args = append(args, "-v", fmt.Sprintf("%s:%s:%s", m.Host, m.Guest, m.Mode))
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", k+"="+s.Env[k])
	}
	for _, secret := range s.Secrets {
		args = append(args, "--secret", secret)
	}
	if s.Proxy != "" {
		args = append(args, "-e", "PSBX_PROXY="+s.Proxy)
		if net := s.Cfg.Runtime.Network; net != "" {
			args = append(args, "--network", net)
		}
		if s.HooksDir != "" {
			args = append(args, "--cap-add", "NET_ADMIN")
		}
	}
	if len(s.Cfg.Network.Inject) > 0 || (s.Proxy != "" && s.Enforce) {
		caPath := filepath.Join(paths.ConfigDir(), "ca", "ca.pem")
		if _, err := os.Stat(caPath); err == nil {
			args = append(args, "-v", caPath+":/psbx/ca.pem:ro")
			args = append(args, "-e", "NODE_EXTRA_CA_CERTS=/psbx/ca.pem")
			args = append(args, "-e", "PSBX_CA=/psbx/ca.pem")
		}
	}
	args = append(args, s.Image)
	args = append(args, s.Command...)
	return args
}

func nowUnix() int64 { return time.Now().Unix() }

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// FromMeta rebuilds a Spec from stored metadata, so a sandbox can be recreated
// (for example to publish another port) without losing its configuration.
func FromMeta(m Meta) (*Spec, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	agent, ok := agents.Get(m.Agent)
	if !ok {
		return nil, fmt.Errorf("unknown agent %q", m.Agent)
	}
	s := &Spec{
		Name:           m.Name,
		Agent:          agent,
		Image:          m.Image,
		Cfg:            cfg,
		Workspace:      m.Workspace,
		GuestWorkspace: m.GuestWorkspace,
		Command:        m.Command,
		Env:            map[string]string{},
		Mounts:         m.Mounts,
		Secrets:        m.Secrets,
		CPUs:           m.CPUs,
		RAMMiB:         m.RAMMiB,
		Hostname:       fmt.Sprintf("%s.%s", m.Name, cfg.Sandbox.HostnameSuffix),
		SSHPort:        m.SSHPort,
		SSHKey:         m.SSHKey,
		SSHPub:         m.SSHKey + ".pub",
		HooksDir:       m.HooksDir,
		Ports:          m.Ports,
	}
	for k, v := range m.Env {
		s.Env[k] = v
	}
	return s, nil
}

// EnsureEntrypoint writes the embedded guest entrypoint to the data dir so it
// can be mounted read-only. That way changing it never needs an image rebuild.
func EnsureEntrypoint() (string, error) {
	data, err := fs.ReadFile(assets.FS, "entrypoint.sh")
	if err != nil {
		return "", err
	}
	path := filepath.Join(paths.DataDir(), "entrypoint.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o755); err != nil {
		return "", err
	}
	return path, nil
}

// PrepareEgress generates the OCI hook that redirects guest egress to the
// proxy. It must run before the sandbox metadata is written, because podman
// only reads hooks on start.
func PrepareEgress(s *Spec) error {
	if s.Proxy == "" || !s.Enforce {
		return nil
	}
	addr := strings.TrimPrefix(strings.TrimPrefix(s.Proxy, "http://"), "https://")
	dnsAddr := addr
	if host, port, err := net.SplitHostPort(addr); err == nil {
		if n, convErr := strconv.Atoi(port); convErr == nil {
			dnsAddr = net.JoinHostPort(host, strconv.Itoa(n+1))
		}
	}
	replyPorts := []int{22}
	for _, pb := range s.Ports {
		replyPorts = append(replyPorts, pb.Guest)
	}
	dir, err := proxy.EnsureEgressHook(addr, dnsAddr, replyPorts, s.Cfg.Network.AllowTCPPorts)
	if err != nil {
		return err
	}
	s.HooksDir = dir
	return nil
}

// GlobalArgs are podman flags that must precede the subcommand.
func GlobalArgs(s *Spec) []string {
	if s.HooksDir == "" {
		return nil
	}
	return []string{"--hooks-dir", s.HooksDir}
}

func runtimeName(cfg config.Config) string {
	if cfg.Runtime.Name == "" {
		return "krun"
	}
	return cfg.Runtime.Name
}

func kitNames(kitList []kits.Kit) []string {
	out := make([]string, 0, len(kitList))
	for _, k := range kitList {
		out = append(out, k.Name)
	}
	return out
}

// EnsureSSH creates the per-sandbox keypair and picks a host port for sshd.
func EnsureSSH(s *Spec) error {
	dir := filepath.Join(paths.SandboxDir(s.Name), "ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	priv := filepath.Join(dir, "id_ed25519")
	pub := priv + ".pub"
	if _, err := os.Stat(priv); err != nil {
		cmd := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-C", "psbx-"+s.Name, "-f", priv)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("ssh-keygen: %s", strings.TrimSpace(string(out)))
		}
	}
	_ = os.Chmod(priv, 0o600)
	_ = os.Chmod(pub, 0o600)
	s.SSHKey = priv
	s.SSHPub = pub
	if s.SSHPort == 0 {
		port, err := freePort(s.Name)
		if err != nil {
			return err
		}
		s.SSHPort = port
	}
	return nil
}

func freePort(seed string) (int, error) {
	sum := sha256.Sum256([]byte(seed))
	base := int(binary.BigEndian.Uint32(sum[:4]))
	for i := 0; i < 100; i++ {
		port := 2300 + (base+i)%100
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = ln.Close()
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free host port for the sandbox ssh endpoint (2300-2399)")
}

type SeedResult struct {
	Path string
	How  string
}

// SeedAgentConfig copies host agent config into the sandbox's own directory, so
// the sandbox can never rewrite host state.
func SeedAgentConfig(s *Spec, force bool) ([]SeedResult, error) {
	var out []SeedResult
	for _, rel := range s.Agent.ConfigPaths {
		src := filepath.Join(paths.Home(), rel)
		dst := filepath.Join(paths.SandboxDir(s.Name), "home", rel)
		srcInfo, err := os.Stat(src)
		if err != nil {
			// A stale file where a directory is expected would wedge the
			// sandbox forever, so clear anything that is not a directory.
			if dstInfo, statErr := os.Stat(dst); statErr == nil && !dstInfo.IsDir() {
				_ = os.RemoveAll(dst)
			}
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return out, err
			}
			out = append(out, SeedResult{rel, "empty"})
			continue
		}
		if dstInfo, statErr := os.Stat(dst); statErr == nil && !force {
			if dstInfo.IsDir() == srcInfo.IsDir() {
				out = append(out, SeedResult{rel, "kept"})
				continue
			}
			// Kind mismatch (e.g. an empty file where a directory belongs,
			// left by an older build): fall through and reseed.
		}
		if err := os.RemoveAll(dst); err != nil {
			return out, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return out, err
		}
		if err := copyTree(src, dst); err != nil {
			_ = os.RemoveAll(dst)
			out = append(out, SeedResult{rel, "failed: " + err.Error()})
			continue
		}
		out = append(out, SeedResult{rel, "copied"})
	}
	return out, nil
}

// copyTree copies src to dst following symlinks at every level. Agent config
// dirs are commonly symlinks (profile switchers, dotfiles), and filepath.WalkDir
// lstats its root, so a symlinked root was copied as an empty regular file.
func copyTree(src, dst string) error {
	resolved, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	st, err := os.Stat(resolved)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return copyFile(resolved, dst, st.Mode().Perm())
	}
	return copyDir(resolved, dst, map[string]bool{})
}

// copyDir recurses through src (already symlink-resolved at the root), following
// symlinked subdirectories. stack holds the canonical dirs on the current path
// so a symlink loop terminates instead of recursing forever.
func copyDir(src, dst string, stack map[string]bool) error {
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	if stack[real] {
		return nil
	}
	stack[real] = true
	defer delete(stack, real)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(src, name)
		target := filepath.Join(dst, name)
		info, err := os.Stat(full)
		if err != nil {
			continue // broken symlink or vanished entry: nothing to seed
		}
		if info.IsDir() {
			if skipSeedDir(name) {
				continue
			}
			if err := copyDir(full, target, stack); err != nil {
				return err
			}
			continue
		}
		if skipSeedFile(name) || !info.Mode().IsRegular() {
			continue
		}
		if err := copyFile(full, target, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

// Seeding carries credentials and config, never runtime state: a sandbox should
// not inherit logs, caches or a multi-hundred-megabyte session database.
func skipSeedDir(name string) bool {
	switch name {
	case "cache", "node_modules", ".git", "log", "logs", "repos", "bin", "tmp", "projects", "snapshot", "storage", "blob":
		return true
	}
	return false
}

func skipSeedFile(name string) bool {
	switch {
	case strings.HasSuffix(name, ".log"),
		strings.HasSuffix(name, ".db"),
		strings.HasSuffix(name, ".db-shm"),
		strings.HasSuffix(name, ".db-wal"),
		strings.HasSuffix(name, ".sqlite"):
		return true
	}
	return false
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// Sanitize keeps a sandbox name usable as a container name and hostname.
func Sanitize(text string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == '.':
			if !lastDash {
				b.WriteRune('-')
				lastDash = true
			}
		default:
			if !lastDash {
				b.WriteRune('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return "sandbox"
	}
	return out
}
