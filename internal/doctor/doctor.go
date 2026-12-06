// Package doctor reports whether this host can actually run a microVM sandbox.
package doctor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"psbx/internal/config"
	"psbx/internal/podman"
)

const (
	OK   = "ok"
	Warn = "warn"
	Bad  = "bad"
	Info = "info"
)

type Result struct {
	Status string `json:"status"`
	Check  string `json:"check"`
	Detail string `json:"detail"`
}

func which(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func memInfo(key string) int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, key+":") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.Atoi(fields[1])
				return kb / 1024
			}
		}
	}
	return 0
}

func hasSubid(user, path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, user+":") {
			return true
		}
	}
	return false
}

// libkrunfw reports which payload libkrun will try to load and whether it exists.
func libkrunfw() (string, string) {
	link := "/usr/lib/libkrun.so.1"
	real, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "missing", "cannot resolve " + link
	}
	blob, err := os.ReadFile(real)
	if err != nil {
		return "missing", "cannot read " + real
	}
	want := ""
	for _, major := range []string{"5", "6", "7"} {
		if strings.Contains(string(blob), "libkrunfw.so."+major) {
			want = major
			break
		}
	}
	if want == "" {
		return "missing", "libkrun names no libkrunfw payload"
	}
	for _, dir := range []string{"/usr/lib", "/usr/local/lib", "/lib", "/usr/lib64"} {
		candidate := filepath.Join(dir, "libkrunfw.so."+want)
		if _, err := os.Stat(candidate); err == nil {
			return "ok", candidate
		}
	}
	return "wrong-major", fmt.Sprintf("libkrun wants libkrunfw.so.%s but it is not installed (have .so.6?) — sudo pacman -S --needed extra/libkrunfw5", want)
}

func diskFreeGB(path string) float64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return float64(st.Bavail) * float64(st.Bsize) / (1024 * 1024 * 1024)
}

func Run(p *podman.Podman) []Result {
	var out []Result
	add := func(status, check, detail string) {
		out = append(out, Result{status, check, detail})
	}
	cfg, _ := config.Load()

	if p != nil {
		if v := p.Version(); v != "" {
			add(OK, "podman", v)
		} else {
			add(Bad, "podman", "not installed — pacman -S podman")
		}
	} else {
		add(Bad, "podman", "not installed — pacman -S podman")
	}

	if krun := which("krun"); krun != "" {
		real, _ := filepath.EvalSymlinks(krun)
		add(OK, "krun runtime", krun+" -> "+real)
	} else {
		add(Bad, "krun runtime", "missing — sudo pacman -S krun")
	}

	status, detail := libkrunfw()
	add(status, "libkrunfw", detail)

	for _, tool := range []string{"crun", "passt", "newuidmap", "newgidmap"} {
		if path := which(tool); path != "" {
			add(OK, tool, path)
		} else if tool == "crun" {
			add(Bad, tool, "not found")
		} else {
			add(Warn, tool, "not found")
		}
	}

	kvm := cfg.Runtime.KVMDevice
	if kvm == "" {
		kvm = "/dev/kvm"
	}
	if st, err := os.Stat(kvm); err != nil {
		add(Bad, "KVM device", kvm+" missing — enable VT-x in BIOS")
	} else {
		detail := fmt.Sprintf("%s mode %o", kvm, st.Mode().Perm())
		f, err := os.OpenFile(kvm, os.O_RDWR, 0)
		if err != nil {
			add(Bad, "KVM device", detail+" — not writable by this user")
		} else {
			f.Close()
			add(OK, "KVM device", detail)
		}
	}

	for _, nested := range []string{"/sys/module/kvm_intel/parameters/nested", "/sys/module/kvm_amd/parameters/nested"} {
		if data, err := os.ReadFile(nested); err == nil {
			value := strings.TrimSpace(string(data))
			status := Info
			if value == "Y" || value == "1" {
				status = OK
			}
			add(status, "nested virt", "nested="+value)
			break
		}
	}

	user := os.Getenv("USER")
	if user == "" {
		user = os.Getenv("LOGNAME")
	}
	if hasSubid(user, "/etc/subuid") && hasSubid(user, "/etc/subgid") {
		add(OK, "subuid/subgid", "entry present for "+user)
	} else {
		add(Warn, "subuid/subgid", "no entry for "+user+" — rootless limits may fail")
	}

	total := memInfo("MemTotal")
	avail := memInfo("MemAvailable")
	want := cfg.Defaults.RAMMiB
	if want <= 0 {
		want = 2048
	}
	status = OK
	if avail < want+512 {
		status = Warn
	}
	add(status, "memory", fmt.Sprintf("%d MiB free of %d MiB, default sandbox wants %d MiB", avail, total, want))

	if free := diskFreeGB(os.Getenv("HOME")); free > 0 {
		status := OK
		if free < 10 {
			status = Warn
		}
		add(status, "disk", fmt.Sprintf("%.0f GiB free on $HOME", free))
	}

	add(Info, "cpus", fmt.Sprintf("%d usable, default sandbox takes %d", runtime.NumCPU(), cfg.CPUS()))
	add(Info, "cgroups", "podman cgroup delegation: "+map[bool]string{true: "disabled (runit), VM bounds RAM/CPU", false: "enabled"}[cfg.CgroupsDisabled()])

	if p != nil {
		if info, err := p.Info(); err == nil {
			if store, ok := info["store"].(map[string]any); ok {
				add(OK, "storage", fmt.Sprintf("%v at %v", store["graphDriverName"], store["graphRoot"]))
			}
		}
	}
	return out
}

func Summarize(results []Result) map[string]int {
	counts := map[string]int{}
	for _, r := range results {
		counts[r.Status]++
	}
	return counts
}
