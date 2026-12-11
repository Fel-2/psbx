// Package sandbox owns the lifecycle: create, run, exec, stop, rm, prune, and
// the ssh transport used instead of podman exec (krun has no exec).
package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"psbx/internal/agents"
	"psbx/internal/images"
	"psbx/internal/paths"
	"psbx/internal/podman"
	"psbx/internal/proxy"
	"psbx/internal/spec"
)

const (
	sshUser = "agent"
	sshHost = "127.0.0.1"
)

var sshOpts = []string{
	"-o", "StrictHostKeyChecking=no",
	"-o", "UserKnownHostsFile=/dev/null",
	"-o", "LogLevel=ERROR",
	"-o", "IdentitiesOnly=yes",
	"-o", "ConnectTimeout=15",
}

type Row struct {
	Name      string `json:"name"`
	Container string `json:"container"`
	Agent     string `json:"agent"`
	Status    string `json:"status"`
	Workspace string `json:"workspace"`
	CPUs      string `json:"cpus"`
	RAM       string `json:"ram"`
	Kits      string `json:"kits"`
	Created   string `json:"created"`
}

func MetaPath(name string) string {
	return filepath.Join(paths.SandboxDir(name), "meta.json")
}

func WriteMeta(m spec.Meta) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(MetaPath(m.Name), data, 0o644)
}

func ReadMeta(name string) spec.Meta {
	var m spec.Meta
	data, err := os.ReadFile(MetaPath(name))
	if err != nil {
		return m
	}
	_ = json.Unmarshal(data, &m)
	return m
}

func List(p *podman.Podman) ([]Row, error) {
	list, err := p.Containers(true)
	if err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(list))
	for _, c := range list {
		name := ""
		if len(c.Names) > 0 {
			name = c.Names[0]
		}
		labelName := c.Labels["psbx.sandbox"]
		if labelName == "" {
			labelName = strings.TrimPrefix(name, "psbx-")
		}
		rows = append(rows, Row{
			Name:      labelName,
			Container: name,
			Agent:     orDefault(c.Labels["psbx.agent"], "?"),
			Status:    strings.ToLower(c.State),
			Workspace: c.Labels["psbx.workspace"],
			CPUs:      c.Labels["psbx.cpus"],
			RAM:       c.Labels["psbx.ram"],
			Kits:      c.Labels["psbx.kits"],
			Created:   c.Labels["psbx.created"],
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func Find(p *podman.Podman, name string) (Row, bool) {
	wanted := strings.TrimPrefix(name, "psbx-")
	rows, err := List(p)
	if err != nil {
		return Row{}, false
	}
	for _, r := range rows {
		if r.Name == wanted || r.Container == name {
			return r, true
		}
	}
	return Row{}, false
}

func prepareImage(p *podman.Podman, s *spec.Spec, force, quiet bool) (string, error) {
	if len(s.Kits) > 0 {
		last := s.Kits[len(s.Kits)-1]
		if len(last.Packages) > 0 || last.Image != "" {
			return images.EnsureKitImage(p, s.Agent, last, force, quiet)
		}
	}
	if s.Image != "" {
		if !p.ImageExists(s.Image) {
			if err := p.Pull(s.Image); err != nil {
				return "", err
			}
		}
		return s.Image, nil
	}
	return images.EnsureAgent(p, s.Agent, force, quiet)
}

func attachSecrets(p *podman.Podman, s *spec.Spec) {
	injected := map[string]bool{}
	for _, rule := range s.Cfg.Network.Inject {
		if rule.Secret != "" {
			injected[rule.Secret] = true
		}
	}
	for _, v := range s.Agent.Env {
		if _, ok := s.Env[v]; ok {
			continue
		}
		if injected[v] {
			s.Env[v] = proxy.Sentinel(v)
			continue
		}
		val := os.Getenv(v)
		if val == "" {
			continue
		}
		if err := p.SecretCreate(v, val); err != nil {
			continue
		}
		found := false
		for _, existing := range s.Secrets {
			if existing == v {
				found = true
			}
		}
		if !found {
			s.Secrets = append(s.Secrets, v)
		}
	}
}

func Create(p *podman.Podman, s *spec.Spec, force, quiet bool) error {
	if p.Exists(s.Container()) {
		if !force {
			return fmt.Errorf("sandbox %q already exists (use psbx rm %s)", s.Name, s.Name)
		}
		_ = p.Remove(s.Container())
	}
	image, err := prepareImage(p, s, false, quiet)
	if err != nil {
		return err
	}
	s.Image = image
	seeded, err := spec.SeedAgentConfig(s, force)
	if err != nil {
		return err
	}
	if !quiet {
		for _, r := range seeded {
			if r.How == "copied" {
				fmt.Printf("psbx: seeded %s from host\n", r.Path)
			}
		}
	}
	attachSecrets(p, s)
	if len(s.Cfg.Network.Inject) > 0 {
		if _, err := proxy.LoadOrCreateCA(filepath.Join(paths.ConfigDir(), "ca")); err != nil {
			return err
		}
	}
	if err := spec.PrepareEgress(s); err != nil {
		return err
	}
	if err := spec.EnsureSSH(s); err != nil {
		return err
	}
	if err := WriteMeta(s.Meta()); err != nil {
		return err
	}
	return p.CreateWithGlobal(spec.GlobalArgs(s), spec.CreateArgs(s))
}

// globalArgs returns podman-level flags a sandbox needs at start time. OCI
// hooks are read on start, not create, so the hooks dir has to be repeated.
func globalArgs(name string) []string {
	if dir := ReadMeta(name).HooksDir; dir != "" {
		return []string{"--hooks-dir", dir}
	}
	return nil
}

// isConmonNoise reports podman's placeholder failure for a runtime that died
// during init, before conmon got the console fd. The real krun/crun error is
// hidden behind it (fel/psbx#3).
func isConmonNoise(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "no logs from conmon") || strings.Contains(msg, "conmon bytes")
}

// parseRuntimeLog extracts the most useful line from crun's oci-log: prefer the
// last krun error, then the last error-ish line, then the last non-empty line.
func parseRuntimeLog(data []byte) string {
	lines := strings.Split(string(data), "\n")
	pick := ""
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.Contains(line, "krun:") {
			pick = line
		} else if pick == "" && strings.Contains(strings.ToLower(line), "error") {
			pick = line
		} else if pick == "" {
			pick = line
		}
	}
	if len(pick) > 400 {
		pick = pick[len(pick)-400:]
	}
	return pick
}

// ociLogDetail reads the runtime log recorded for a container, if present.
func ociLogDetail(p *podman.Podman, container string) string {
	info, err := p.Inspect(container, false)
	if err != nil || info.ID == "" {
		return ""
	}
	graphRoot := ""
	if podmanInfo, err := p.Info(); err == nil {
		if store, ok := podmanInfo["store"].(map[string]any); ok {
			graphRoot, _ = store["graphRoot"].(string)
		}
	}
	if graphRoot == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(graphRoot, "overlay-containers", info.ID, "userdata", "oci-log"))
	if err != nil {
		return ""
	}
	return parseRuntimeLog(data)
}

// startWithSurface starts a container and, when podman hides a runtime init
// failure behind "no logs from conmon", retries once (which surfaces the real
// krun error) and falls back to the recorded runtime log.
func startWithSurface(p *podman.Podman, global []string, container string, attached bool) error {
	var err error
	if attached {
		err = p.StartAttachedGlobal(global, container)
	} else {
		err = p.StartGlobal(global, container)
	}
	if err == nil || !isConmonNoise(err) {
		return err
	}
	if retryErr := p.StartGlobal(global, container); retryErr == nil {
		if attached {
			return p.Attach(container)
		}
		return nil
	} else if !isConmonNoise(retryErr) {
		return retryErr
	} else if detail := ociLogDetail(p, container); detail != "" {
		return fmt.Errorf("%v (runtime log: %s)", retryErr, detail)
	} else {
		return retryErr
	}
}

func Run(p *podman.Podman, s *spec.Spec, quiet bool) error {
	row, found := Find(p, s.Name)
	if !found {
		if err := Create(p, s, false, quiet); err != nil {
			return err
		}
		return startWithSurface(p, spec.GlobalArgs(s), s.Container(), true)
	}
	if row.Status == "running" {
		return p.Attach(row.Container)
	}
	return startWithSurface(p, globalArgs(row.Name), row.Container, true)
}

func sshTarget(p *podman.Podman, name string) (Row, int, string, error) {
	row, found := Find(p, name)
	if !found {
		return Row{}, 0, "", fmt.Errorf("no such sandbox: %s", name)
	}
	meta := ReadMeta(row.Name)
	if meta.SSHPort == 0 || meta.SSHKey == "" {
		return row, 0, "", fmt.Errorf("sandbox %q has no ssh endpoint — recreate it (psbx rm %s)", row.Name, row.Name)
	}
	return row, meta.SSHPort, meta.SSHKey, nil
}

// Exec runs a command inside the guest over ssh.
func Exec(p *podman.Podman, name string, command []string, forceTTY *bool) error {
	row, port, key, err := sshTarget(p, name)
	if err != nil {
		return err
	}
	if row.Status != "running" {
		return fmt.Errorf("sandbox %q is %s, start it with: psbx start %s", row.Name, row.Status, row.Name)
	}
	args := []string{"-p", strconv.Itoa(port), "-i", key}
	args = append(args, sshOpts...)
	tty := false
	if forceTTY != nil {
		tty = *forceTTY
	} else if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		tty = true
	}
	if tty {
		args = append(args, "-t")
	} else {
		args = append(args, "-o", "BatchMode=yes")
	}
	args = append(args, sshUser+"@"+sshHost)
	meta := ReadMeta(row.Name)
	remote := quoteAll(command)
	if ws := meta.GuestWorkspace; ws != "" {
		remote = "cd " + shellQuote(ws) + " 2>/dev/null; " + remote
	}
	// sshd does not forward the container environment, so replay it here.
	if len(meta.Env) > 0 {
		keys := make([]string, 0, len(meta.Env))
		for k := range meta.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var prefix strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&prefix, "export %s=%s; ", k, shellQuote(meta.Env[k]))
		}
		remote = prefix.String() + remote
	}
	args = append(args, remote)
	if err := stream("ssh", args...); err != nil {
		return fmt.Errorf("ssh into %s: %w", row.Name, err)
	}
	return nil
}

func Stop(p *podman.Podman, name string) error {
	row, found := Find(p, name)
	if !found {
		return fmt.Errorf("no such sandbox: %s", name)
	}
	return p.Stop(row.Container)
}

func Start(p *podman.Podman, name string) error {
	row, found := Find(p, name)
	if !found {
		return fmt.Errorf("no such sandbox: %s", name)
	}
	if row.Status == "running" {
		return nil
	}
	return startWithSurface(p, globalArgs(row.Name), row.Container, false)
}

func Remove(p *podman.Podman, name string) error {
	row, found := Find(p, name)
	if !found {
		return fmt.Errorf("no such sandbox: %s", name)
	}
	if err := p.Remove(row.Container); err != nil {
		return err
	}
	return os.RemoveAll(paths.SandboxDir(row.Name))
}

func Prune(p *podman.Podman) ([]string, error) {
	rows, err := List(p)
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, row := range rows {
		switch row.Status {
		case "running", "paused", "created", "initializing":
			continue
		}
		_ = p.Remove(row.Container)
		_ = os.RemoveAll(paths.SandboxDir(row.Name))
		removed = append(removed, row.Name)
	}
	return removed, nil
}

func splitRemote(s string) (string, string, bool) {
	idx := strings.Index(s, ":")
	if idx <= 0 {
		return "", "", false
	}
	name := s[:idx]
	path := s[idx+1:]
	if strings.Contains(name, "/") || strings.HasPrefix(name, ".") {
		return "", "", false
	}
	return name, path, true
}

func Copy(p *podman.Podman, src, dst string) error {
	srcName, srcPath, srcRemote := splitRemote(src)
	dstName, dstPath, dstRemote := splitRemote(dst)
	if srcRemote && dstRemote {
		return fmt.Errorf("cannot copy between two sandboxes; stage through the host")
	}
	if !srcRemote && !dstRemote {
		return fmt.Errorf("one side must be NAME:/path")
	}
	target := srcName
	if dstRemote {
		target = dstName
	}
	row, port, key, err := sshTarget(p, target)
	if err != nil {
		return err
	}
	if row.Status != "running" {
		return fmt.Errorf("sandbox %q is %s, start it with: psbx start %s", row.Name, row.Status, row.Name)
	}
	sshArgs := []string{"-p", strconv.Itoa(port), "-i", key}
	sshArgs = append(sshArgs, sshOpts...)
	sshArgs = append(sshArgs, "-o", "BatchMode=yes", sshUser+"@"+sshHost)

	// tar over the ssh channel: works for files and trees, and needs no
	// sftp-server inside the guest.
	if srcRemote {
		remote := fmt.Sprintf("tar -cf - -C %s %s", shellQuote(filepath.Dir(srcPath)), shellQuote(filepath.Base(srcPath)))
		sshCmd := exec.Command("ssh", append(sshArgs, remote)...)
		tarCmd := exec.Command("tar", "-xf", "-", "-C", filepath.Dir(dstPath))
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}
		return pipe(tarCmd, sshCmd)
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	remote := fmt.Sprintf("mkdir -p %s && tar -xf - -C %s", shellQuote(filepath.Dir(dstPath)), shellQuote(filepath.Dir(dstPath)))
	sshCmd := exec.Command("ssh", append(sshArgs, remote)...)
	tarCmd := exec.Command("tar", "-cf", "-", "-C", filepath.Dir(srcPath), filepath.Base(srcPath))
	return pipe(sshCmd, tarCmd)
}

// pipe runs `src | dst`.
func pipe(dst, src *exec.Cmd) error {
	stdout, err := src.StdoutPipe()
	if err != nil {
		return err
	}
	dst.Stdin = stdout
	dst.Stderr = os.Stderr
	src.Stderr = os.Stderr
	if err := src.Start(); err != nil {
		return err
	}
	if err := dst.Start(); err != nil {
		return err
	}
	if err := src.Wait(); err != nil {
		return fmt.Errorf("tar: %w", err)
	}
	if err := dst.Wait(); err != nil {
		return fmt.Errorf("remote: %w", err)
	}
	return nil
}

func DiskUsage(p *podman.Podman) ([]Row, map[string]int64, int64, error) {
	rows, err := List(p)
	if err != nil {
		return nil, nil, 0, err
	}
	sizes := map[string]int64{}
	var total int64
	for _, row := range rows {
		info, err := p.Inspect(row.Container, true)
		if err != nil {
			continue
		}
		sizes[row.Name] = info.SizeRw
		total += info.SizeRw
	}
	return rows, sizes, total, nil
}

func Logs(p *podman.Podman, name string, tail int) (string, error) {
	row, found := Find(p, name)
	if !found {
		return "", fmt.Errorf("no such sandbox: %s", name)
	}
	return p.Logs(row.Container, tail), nil
}

func AgentOf(name string) (agents.Agent, bool) {
	return agents.Get(name)
}

func quoteAll(items []string) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, shellQuote(item))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n'\"$`\\&|;<>()*?[]#~!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func stream(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
