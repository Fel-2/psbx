// Package config loads ~/.config/psbx/config.toml, falling back to built-in
// defaults so psbx works with no config file at all.
package config

import (
	"os"
	"runtime"

	"github.com/BurntSushi/toml"

	"psbx/internal/paths"
)

type Defaults struct {
	Agent  string `toml:"agent"`
	CPUs   int    `toml:"cpus"`
	RAMMiB int    `toml:"ram_mib"`
}

type Runtime struct {
	Name      string `toml:"name"`
	KVMDevice string `toml:"kvm_device"`
	DNSUseTCP bool   `toml:"dns_use_tcp"`
	UserNS    string `toml:"userns"`
	Cgroups   string `toml:"cgroups"`
	Network   string `toml:"network"`
}

type Sandbox struct {
	HostnameSuffix string `toml:"hostname_suffix"`
	GuestHome      string `toml:"guest_home"`
	Skills         bool   `toml:"skills"`
}

type Inject struct {
	Host   string `toml:"host"`
	Header string `toml:"header"`
	Secret string `toml:"secret"`
	Prefix string `toml:"prefix"`
}

type Network struct {
	Proxy         bool     `toml:"proxy"`
	Allow         []string `toml:"allow"`
	ProxyPort     int      `toml:"proxy_port"`
	Inject        []Inject `toml:"inject"`
	AllowTCPPorts []int    `toml:"allow_tcp_ports"`
	UpstreamProxy string   `toml:"upstream_proxy"`
}

type Env struct {
	Passthrough []string `toml:"passthrough"`
}

type Config struct {
	Defaults Defaults          `toml:"defaults"`
	Runtime  Runtime           `toml:"runtime"`
	Sandbox  Sandbox           `toml:"sandbox"`
	Mounts   map[string]string `toml:"mounts"`
	Network  Network           `toml:"network"`
	Env      Env               `toml:"env"`
}

func defaults() Config {
	return Config{
		Defaults: Defaults{Agent: "claude", CPUs: 0, RAMMiB: 2048},
		Runtime: Runtime{
			Name:      "krun",
			KVMDevice: "/dev/kvm",
			DNSUseTCP: true,
			UserNS:    "keep-id",
			Cgroups:   "disabled",
			Network:   "pasta:--map-host-loopback=169.254.169.254",
		},
		Sandbox: Sandbox{HostnameSuffix: "sbx", GuestHome: "/home/agent", Skills: true},
		Mounts:  map[string]string{},
		Network: Network{ProxyPort: 8899},
		Env:     Env{Passthrough: []string{"EDITOR", "TZ", "TERM", "LANG"}},
	}
}

// Load merges the config file over the defaults. A missing file is not an error.
func Load() (Config, error) {
	cfg := defaults()
	path := paths.ConfigFile()
	if _, err := os.Stat(path); err != nil {
		return cfg, nil
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return cfg, err
	}
	if cfg.Network.ProxyPort == 0 {
		cfg.Network.ProxyPort = 8899
	}
	if cfg.Sandbox.GuestHome == "" {
		cfg.Sandbox.GuestHome = "/home/agent"
	}
	return cfg, nil
}

func NumCPU() int { return runtime.NumCPU() }

func (c Config) Agent() string {
	if c.Defaults.Agent == "" {
		return "claude"
	}
	return c.Defaults.Agent
}

func (c Config) CPUS() int {
	if c.Defaults.CPUs > 0 {
		return c.Defaults.CPUs
	}
	n := NumCPU()
	if n <= 2 {
		return n
	}
	if n/2 > 4 {
		return 4
	}
	return n / 2
}

func (c Config) CgroupsDisabled() bool {
	return c.Runtime.Cgroups == "" || c.Runtime.Cgroups == "disabled"
}
