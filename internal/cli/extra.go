package cli

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"psbx/internal/agents"
	"psbx/internal/config"
	"psbx/internal/doctor"
	"psbx/internal/kits"
	"psbx/internal/paths"
	"psbx/internal/podman"
	"psbx/internal/sandbox"
	"psbx/internal/spec"
)

// ---- declarative environments -------------------------------------------------

type envSandbox struct {
	Name      string            `toml:"name"`
	Agent     string            `toml:"agent"`
	Workspace string            `toml:"workspace"`
	Kits      []string          `toml:"kits"`
	CPUs      int               `toml:"cpus"`
	RAMMiB    int               `toml:"ram_mib"`
	Ports     []string          `toml:"ports"`
	Env       map[string]string `toml:"env"`
	Clone     bool              `toml:"clone"`
	Proxy     bool              `toml:"proxy"`
	Enforce   bool              `toml:"enforce"`
}

type envFile struct {
	Sandboxes []envSandbox `toml:"sandbox"`
}

func envPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if _, err := os.Stat("psbxenv.toml"); err == nil {
		return "psbxenv.toml"
	}
	return filepath.Join(paths.ConfigDir(), "psbxenv.toml")
}

func cmdEnv(a *Args, rest []string) error {
	sub := "ls"
	if len(rest) > 0 {
		sub = rest[0]
	}
	path := envPath(a.Str("file"))
	var file envFile
	if data, err := os.ReadFile(path); err == nil {
		if _, err := toml.Decode(string(data), &file); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	} else if sub != "ls" {
		return fmt.Errorf("no environment file at %s", path)
	}

	p, err := openPodman()
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	switch sub {
	case "ls":
		if len(file.Sandboxes) == 0 {
			fmt.Printf("no sandboxes in %s\n", path)
			return nil
		}
		table := [][]string{{"NAME", "AGENT", "WORKSPACE", "KITS", "STATE"}}
		for _, item := range file.Sandboxes {
			state := "absent"
			if row, found := sandbox.Find(p, item.Name); found {
				state = row.Status
			}
			table = append(table, []string{item.Name, item.Agent, item.Workspace, strings.Join(item.Kits, ","), state})
		}
		printTable(table)
		return nil
	case "up", "down":
		for _, item := range file.Sandboxes {
			if sub == "down" {
				if _, found := sandbox.Find(p, item.Name); !found {
					continue
				}
				if err := sandbox.Stop(p, item.Name); err != nil {
					return err
				}
				fmt.Printf("psbx: stopped %s\n", item.Name)
				continue
			}
			var kitList []kits.Kit
			for _, name := range item.Kits {
				k, err := kits.Load(name)
				if err != nil {
					return err
				}
				kitList = append(kitList, k)
			}
			o := spec.Overrides{
				Name:   item.Name,
				Agent:  item.Agent,
				CPUs:   item.CPUs,
				RAMMiB: item.RAMMiB,
				Env:    item.Env,
				Clone:  item.Clone,
			}
			s, err := spec.Build(item.Name, item.Agent, item.Workspace, kitList, cfg, o)
			if err != nil {
				return err
			}
			for _, port := range item.Ports {
				pb, err := spec.ParsePort(port)
				if err != nil {
					return err
				}
				s.Ports = append(s.Ports, pb)
			}
			if item.Proxy || item.Enforce {
				url, err := startProxy(p, cfg, nil, item.Enforce)
				if err != nil {
					return err
				}
				s.Proxy = url
			}
			s.Enforce = item.Enforce
			if _, found := sandbox.Find(p, s.Name); found {
				if err := sandbox.Start(p, s.Name); err != nil {
					return err
				}
				fmt.Printf("psbx: started %s\n", s.Name)
				continue
			}
			if err := sandbox.Create(p, s, false, true); err != nil {
				return err
			}
			if err := sandbox.Start(p, s.Name); err != nil {
				return err
			}
			fmt.Printf("psbx: created and started %s\n", s.Name)
		}
		return nil
	}
	return fmt.Errorf("psbx env ls|up|down [--file PATH]")
}

// ---- reset --------------------------------------------------------------------

func cmdReset(a *Args) error {
	p, err := openPodman()
	if err != nil {
		return err
	}
	if !a.Bool("force") {
		fmt.Fprint(os.Stderr, "psbx: this deletes every sandbox, psbx image, hook and cached kit. continue? [y/N] ")
		var reply string
		fmt.Fscan(os.Stdin, &reply)
		if strings.ToLower(reply) != "y" {
			return fmt.Errorf("aborted")
		}
	}
	rows, err := sandbox.List(p)
	if err != nil {
		return err
	}
	for _, row := range rows {
		_ = sandbox.Remove(p, row.Name)
		fmt.Printf("psbx: removed %s\n", row.Name)
	}
	images, _ := p.Images()
	for _, tag := range images {
		if err := p.RemoveImage(tag); err == nil {
			fmt.Printf("psbx: removed image %s\n", tag)
		}
	}
	for _, dir := range []string{
		filepath.Join(paths.DataDir(), "hooks"),
		filepath.Join(paths.DataDir(), "kits-cache"),
		filepath.Join(paths.DataDir(), "build"),
	} {
		_ = os.RemoveAll(dir)
	}
	fmt.Println("psbx: reset complete (config and CA kept)")
	return nil
}

// ---- settings -----------------------------------------------------------------

func cmdSettings(a *Args, rest []string) error {
	sub := "show"
	if len(rest) > 0 {
		sub = rest[0]
	}
	if sub != "set" {
		return cmdConfig()
	}
	if len(rest) < 2 {
		return fmt.Errorf("psbx settings set section.key=value")
	}
	pair := strings.Join(rest[1:], " ")
	if !strings.Contains(pair, "=") && len(rest) >= 3 {
		pair = rest[1] + "=" + strings.Join(rest[2:], " ")
	}
	idx := strings.Index(pair, "=")
	if idx <= 0 {
		return fmt.Errorf("expected key=value, got %q", pair)
	}
	key := strings.TrimSpace(pair[:idx])
	value := strings.TrimSpace(pair[idx+1:])

	data := map[string]any{}
	if raw, err := os.ReadFile(paths.ConfigFile()); err == nil {
		if _, err := toml.Decode(string(raw), &data); err != nil {
			return fmt.Errorf("%s: %w", paths.ConfigFile(), err)
		}
	}
	parts := strings.Split(key, ".")
	cursor := data
	for _, part := range parts[:len(parts)-1] {
		next, ok := cursor[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			cursor[part] = next
		}
		cursor = next
	}
	cursor[parts[len(parts)-1]] = coerce(value)

	if err := os.MkdirAll(filepath.Dir(paths.ConfigFile()), 0o755); err != nil {
		return err
	}
	f, err := os.Create(paths.ConfigFile())
	if err != nil {
		return err
	}
	defer f.Close()
	if err := toml.NewEncoder(f).Encode(data); err != nil {
		return err
	}
	fmt.Printf("psbx: %s = %v\n", key, cursor[parts[len(parts)-1]])
	return nil
}

func coerce(value string) any {
	if n, err := strconv.Atoi(value); err == nil {
		return n
	}
	switch strings.ToLower(value) {
	case "true":
		return true
	case "false":
		return false
	}
	return value
}

// ---- diagnose -----------------------------------------------------------------

func cmdDiagnose(a *Args) error {
	p := podman.New()
	if p.Version() == "" {
		p = nil
	}
	out := filepath.Join(os.TempDir(), fmt.Sprintf("psbx-diagnose-%s.tar.gz", time.Now().Format("20060102-150405")))
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	add := func(name string, data []byte) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Now()})
		_, _ = tw.Write(data)
	}

	results := doctor.Run(p)
	var report strings.Builder
	for _, r := range results {
		fmt.Fprintf(&report, "%-5s %-16s %s\n", r.Status, r.Check, r.Detail)
	}
	add("doctor.txt", []byte(report.String()))

	if p != nil {
		add("podman-version.txt", []byte(p.Version()))
		if rows, err := sandbox.List(p); err == nil {
			var b strings.Builder
			for _, row := range rows {
				fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", row.Name, row.Agent, row.Status, row.Workspace)
			}
			add("sandboxes.tsv", []byte(b.String()))
		}
		for _, row := range mustList(p) {
			if logs, err := sandbox.Logs(p, row.Name, 200); err == nil {
				add("logs/"+row.Name+".log", []byte(logs))
			}
		}
	}
	if raw, err := os.ReadFile(paths.ConfigFile()); err == nil {
		add("config.toml", raw)
	}
	if proxyLog, err := os.ReadFile(filepath.Join(paths.StateDir(), "proxy.log")); err == nil {
		add("proxy.log", proxyLog)
	}
	_ = tw.Close()
	_ = gz.Close()
	fmt.Printf("psbx: wrote %s\n", out)
	_ = a
	return nil
}

func mustList(p *podman.Podman) []sandbox.Row {
	rows, _ := sandbox.List(p)
	return rows
}

var _ = sort.Strings
var _ = agents.Names
