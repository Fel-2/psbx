// Package images builds the base and per-agent guest images from embedded
// recipes, so the binary carries its own Containerfile.
package images

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"psbx/internal/agents"
	"psbx/internal/assets"
	"psbx/internal/kits"
	"psbx/internal/paths"
	"psbx/internal/podman"
)

const (
	BaseTag   = "localhost/psbx-base:1"
	BaseImage = "docker.io/library/node:22-bookworm-slim"
)

func AgentTag(name string) string { return "localhost/psbx-agent-" + name + ":1" }

func KitTag(agentName string, k kits.Kit) string {
	payload, _ := json.Marshal(map[string]any{
		"agent":    agentName,
		"packages": k.Packages,
		"image":    k.Image,
		"env":      k.EnvOr(),
		"files":    k.Files,
	})
	sum := sha256.Sum256(payload)
	return fmt.Sprintf("localhost/psbx-kit-%s-%s:1", agentName, hex.EncodeToString(sum[:])[:12])
}

func writeFile(path, content string, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		return err
	}
	return os.Chmod(path, perm)
}

func entrypoint() (string, error) {
	data, err := fs.ReadFile(assets.FS, "entrypoint.sh")
	return string(data), err
}

func EnsureBase(p *podman.Podman, force, quiet bool) (string, error) {
	if !force && p.ImageExists(BaseTag) {
		return BaseTag, nil
	}
	tmpl, err := fs.ReadFile(assets.FS, "Containerfile.tmpl")
	if err != nil {
		return "", err
	}
	ep, err := entrypoint()
	if err != nil {
		return "", err
	}
	ctx := filepath.Join(paths.BuildDir(), "base")
	if err := writeFile(filepath.Join(ctx, "Containerfile"), strings.ReplaceAll(string(tmpl), "{{BASE}}", BaseImage), 0o644); err != nil {
		return "", err
	}
	if err := writeFile(filepath.Join(ctx, "entrypoint.sh"), ep, 0o755); err != nil {
		return "", err
	}
	if !quiet {
		fmt.Printf("psbx: building base image %s (one-off, a couple of minutes)\n", BaseTag)
	}
	if err := p.Build(BaseTag, ctx, filepath.Join(ctx, "Containerfile")); err != nil {
		return "", err
	}
	return BaseTag, nil
}

func EnsureAgent(p *podman.Podman, agent agents.Agent, force, quiet bool) (string, error) {
	tag := AgentTag(agent.Name)
	if !force && p.ImageExists(tag) {
		return tag, nil
	}
	if _, err := EnsureBase(p, force, quiet); err != nil {
		return "", err
	}
	ctx := filepath.Join(paths.BuildDir(), "agent-"+agent.Name)
	lines := []string{"FROM " + BaseTag, "USER root"}
	if len(agent.Install) > 0 {
		lines = append(lines, "RUN "+agentInstall(agent))
	}
	lines = append(lines, "USER root", "ENV HOME=/home/agent", "CMD "+jsonArray(agent.Command))
	cf := filepath.Join(ctx, "Containerfile")
	if err := writeFile(cf, strings.Join(lines, "\n")+"\n", 0o644); err != nil {
		return "", err
	}
	if !quiet {
		fmt.Printf("psbx: building agent image %s (one-off)\n", tag)
	}
	if err := p.Build(tag, ctx, cf); err != nil {
		return "", err
	}
	return tag, nil
}

func EnsureKitImage(p *podman.Podman, agent agents.Agent, k kits.Kit, force, quiet bool) (string, error) {
	if len(k.Packages) == 0 && k.Image == "" {
		return EnsureAgent(p, agent, force, quiet)
	}
	tag := KitTag(agent.Name, k)
	if !force && p.ImageExists(tag) {
		return tag, nil
	}
	parent := k.Image
	if parent == "" {
		var err error
		parent, err = EnsureAgent(p, agent, force, quiet)
		if err != nil {
			return "", err
		}
	} else if !p.ImageExists(parent) {
		if err := p.Pull(parent); err != nil {
			return "", err
		}
	}
	ctx := filepath.Join(paths.BuildDir(), "kit-"+strings.ReplaceAll(strings.TrimSuffix(tag, ":1"), "/", "-"))
	lines := []string{"FROM " + parent, "USER root"}
	if len(k.Packages) > 0 {
		lines = append(lines, "RUN apk add --no-cache "+strings.Join(k.Packages, " "))
	}
	if k.Image != "" && len(agent.Install) > 0 {
		lines = append(lines, "RUN "+agentInstall(agent))
	}
	for path, content := range k.Files {
		enc := base64.StdEncoding.EncodeToString([]byte(content))
		lines = append(lines, fmt.Sprintf(
			"RUN mkdir -p %s && printf %%s %s | base64 -d > %s && chmod 0644 %s && chown 1000:1000 %s",
			filepath.Dir(path), enc, path, path, path))
	}
	lines = append(lines, "USER root", "ENV HOME=/home/agent", "CMD "+jsonArray(agent.Command))
	cf := filepath.Join(ctx, "Containerfile")
	if err := writeFile(cf, strings.Join(lines, "\n")+"\n", 0o644); err != nil {
		return "", err
	}
	if !quiet {
		fmt.Printf("psbx: building kit image %s\n", tag)
	}
	if err := p.Build(tag, ctx, cf); err != nil {
		return "", err
	}
	return tag, nil
}

// agentInstall keeps the npm cache out of the layer and runs any postinstall
// step npm skips on Wolfi. The cache purge comes first so a postinstall that
// populates a cache directory is not deleted afterwards.
func agentInstall(agent agents.Agent) string {
	steps := append([]string{}, agent.Install...)
	steps = append(steps, "npm cache clean --force", "rm -rf /root/.npm /tmp/* /root/.cache")
	steps = append(steps, agent.PostInstall...)
	steps = append(steps, "chown -R 1000:1000 /home/agent")
	return strings.Join(steps, " && ")
}

func jsonArray(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	quoted := make([]string, 0, len(items))
	for _, item := range items {
		quoted = append(quoted, fmt.Sprintf("%q", item))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
