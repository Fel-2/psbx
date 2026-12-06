package sandbox

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"psbx/internal/podman"
	"psbx/internal/spec"
)

// Ports are published by podman, so they can only change by recreating the
// container. The writable layer is committed to an image first, so installed
// packages and files survive the swap.

// recreate swaps the container for one with the given port set, keeping the
// filesystem by committing it first.
func recreate(p *podman.Podman, meta spec.Meta, quiet bool) error {
	container := "psbx-" + meta.Name
	row, found := Find(p, meta.Name)
	if !found {
		return fmt.Errorf("no such sandbox: %s", meta.Name)
	}
	tag := fmt.Sprintf("localhost/psbx-state-%s:%s", meta.Name, time.Now().Format("20060102-150405"))
	if err := p.Commit(row.Container, tag); err != nil {
		return fmt.Errorf("could not snapshot the sandbox filesystem: %w", err)
	}
	p.Stop(row.Container)
	if err := p.Remove(row.Container); err != nil {
		return err
	}
	meta.Image = tag
	s, err := spec.FromMeta(meta)
	if err != nil {
		return err
	}
	if err := WriteMeta(s.Meta()); err != nil {
		return err
	}
	if err := p.CreateWithGlobal(spec.GlobalArgs(s), spec.CreateArgs(s)); err != nil {
		return err
	}
	if !quiet {
		fmt.Printf("psbx: recreated %s from %s\n", meta.Name, tag)
	}
	return p.StartGlobal(spec.GlobalArgs(s), container)
}

// AddPort publishes a guest port on the host, recreating the sandbox.
func AddPort(p *podman.Podman, name, specText string, quiet bool) (spec.PortBinding, error) {
	row, found := Find(p, name)
	if !found {
		return spec.PortBinding{}, fmt.Errorf("no such sandbox: %s", name)
	}
	pb, err := spec.ParsePort(specText)
	if err != nil {
		return spec.PortBinding{}, err
	}
	bind, host, guest := pb.Bind, pb.Host, pb.Guest
	meta := ReadMeta(row.Name)
	for _, existing := range meta.Ports {
		if existing.Host == host {
			return spec.PortBinding{}, fmt.Errorf("host port %d is already published to guest %d", host, existing.Guest)
		}
	}
	meta.Ports = append(meta.Ports, spec.PortBinding{Bind: bind, Host: host, Guest: guest})
	if err := recreate(p, meta, quiet); err != nil {
		return spec.PortBinding{}, err
	}
	return spec.PortBinding{Bind: bind, Host: host, Guest: guest}, nil
}

func RemovePort(p *podman.Podman, name string, hostPort int, quiet bool) error {
	row, found := Find(p, name)
	if !found {
		return fmt.Errorf("no such sandbox: %s", name)
	}
	meta := ReadMeta(row.Name)
	var keep []spec.PortBinding
	removed := false
	for _, binding := range meta.Ports {
		if binding.Host == hostPort {
			removed = true
			continue
		}
		keep = append(keep, binding)
	}
	if !removed {
		return fmt.Errorf("no port published on %d for %s", hostPort, row.Name)
	}
	meta.Ports = keep
	return recreate(p, meta, quiet)
}

// ListPorts reports published ports for one sandbox, or all of them.
func ListPorts(p *podman.Podman, name string) ([]spec.PortBinding, error) {
	rows, err := List(p)
	if err != nil {
		return nil, err
	}
	wanted := strings.TrimPrefix(name, "psbx-")
	var out []spec.PortBinding
	for _, row := range rows {
		if name != "" && row.Name != wanted {
			continue
		}
		out = append(out, ReadMeta(row.Name).Ports...)
	}
	if name != "" && len(out) == 0 {
		if _, found := Find(p, name); !found {
			return nil, fmt.Errorf("no such sandbox: %s", name)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}
