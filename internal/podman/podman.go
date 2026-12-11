// Package podman is a thin wrapper over the podman CLI. podman is the daemon:
// psbx keeps no state of its own beyond labels and a metadata file.
package podman

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type Podman struct {
	Bin string
}

func New() *Podman {
	bin := os.Getenv("PSBX_PODMAN")
	if bin == "" {
		bin = "podman"
	}
	return &Podman{Bin: bin}
}

func (p *Podman) output(args ...string) (string, error) {
	cmd := exec.Command(p.Bin, args...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		return out.String(), fmt.Errorf("%s %s failed: %s", p.Bin, strings.Join(args, " "), msg)
	}
	return out.String(), nil
}

// Stream runs podman attached to the current terminal.
func (p *Podman) Stream(args ...string) error {
	cmd := exec.Command(p.Bin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (p *Podman) Version() string {
	out, err := p.output("--version")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (p *Podman) Exists(name string) bool {
	_, err := p.output("container", "exists", name)
	return err == nil
}

type Container struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
	Image  string            `json:"Image"`
}

func (p *Podman) Containers(all bool) ([]Container, error) {
	args := []string{"ps", "--filter", "label=psbx.sandbox", "--format", "json"}
	if all {
		args = append(args, "-a")
	}
	out, err := p.output(args...)
	if err != nil {
		return nil, err
	}
	var list []Container
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, err
	}
	return list, nil
}

type InspectData struct {
	ID    string `json:"Id"`
	State struct {
		Status   string `json:"Status"`
		ExitCode int    `json:"ExitCode"`
	} `json:"State"`
	SizeRw     int64 `json:"SizeRw"`
	SizeRootFs int64 `json:"SizeRootFs"`
}

func (p *Podman) Inspect(name string, size bool) (InspectData, error) {
	args := []string{"inspect"}
	if size {
		args = append(args, "--size")
	}
	args = append(args, name)
	out, err := p.output(args...)
	if err != nil {
		return InspectData{}, err
	}
	var list []InspectData
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return InspectData{}, err
	}
	if len(list) == 0 {
		return InspectData{}, fmt.Errorf("no container %q", name)
	}
	return list[0], nil
}

func (p *Podman) Create(args []string) error {
	_, err := p.output(append([]string{"create"}, args...)...)
	return err
}

// CreateWithGlobal passes podman-level flags (such as --hooks-dir) that must
// come before the subcommand.
func (p *Podman) CreateWithGlobal(global, args []string) error {
	full := append([]string{}, global...)
	full = append(full, "create")
	full = append(full, args...)
	_, err := p.output(full...)
	return err
}

func (p *Podman) StartAttached(name string) error { return p.Stream("start", "-ai", name) }

func (p *Podman) StartAttachedGlobal(global []string, name string) error {
	return p.Stream(append(append(append([]string{}, global...), "start", "-ai"), name)...)
}

// StartGlobal starts detached and captures output, so the caller can inspect
// and translate podman's error instead of streaming a misleading one.
func (p *Podman) StartGlobal(global []string, name string) error {
	full := append(append(append([]string{}, global...), "start"), name)
	_, err := p.output(full...)
	return err
}
func (p *Podman) Attach(name string) error { return p.Stream("attach", name) }
func (p *Podman) Start(name string) error  { return p.Stream("start", name) }

func (p *Podman) Stop(name string) error {
	_, err := p.output("stop", "-t", "10", name)
	return err
}

func (p *Podman) Remove(name string) error {
	_, err := p.output("rm", "-f", name)
	return err
}

func (p *Podman) ImageExists(tag string) bool {
	_, err := p.output("image", "exists", tag)
	return err == nil
}

func (p *Podman) RemoveImage(tag string) error {
	_, err := p.output("rmi", "-f", tag)
	return err
}

// Commit snapshots a container's filesystem into an image.
func (p *Podman) Commit(container, tag string) error {
	_, err := p.output("commit", container, tag)
	return err
}

func (p *Podman) Build(tag, context, containerfile string) error {
	return p.Stream("build", "-t", tag, "-f", containerfile, context)
}

func (p *Podman) Pull(image string) error {
	return p.Stream("pull", image)
}

func (p *Podman) Images() ([]string, error) {
	out, err := p.output("images", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "localhost/psbx-") {
			names = append(names, line)
		}
	}
	return names, nil
}

func (p *Podman) SecretCreate(name, value string) error {
	cmd := exec.Command(p.Bin, "secret", "create", name, "-")
	cmd.Stdin = strings.NewReader(value)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("secret create %s: %s", name, strings.TrimSpace(errb.String()))
	}
	return nil
}

func (p *Podman) SecretNames() ([]string, error) {
	out, err := p.output("secret", "ls", "--format", "{{.Name}}")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

func (p *Podman) SecretRemove(name string) error {
	_, err := p.output("secret", "rm", name)
	return err
}

func (p *Podman) SecretValue(name string) (string, error) {
	out, err := p.output("secret", "inspect", "--showsecret", "--format", "{{.SecretData}}", name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (p *Podman) Logs(name string, tail int) string {
	out, err := p.output("logs", "--tail", fmt.Sprint(tail), name)
	return out + errString(err)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (p *Podman) Info() (map[string]any, error) {
	out, err := p.output("info", "--format", "json")
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return nil, err
	}
	return data, nil
}
