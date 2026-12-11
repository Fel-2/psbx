---
name: psbx
description: Run coding agents in KVM microVM sandboxes on podman. Use for "sandbox this agent", "run claude in a vm", "psbx run", "isolate an agent", "give the agent a disposable machine", or when an agent needs to run unattended with dangerous-autonomy flags on this Artix laptop.
---

# psbx

`psbx` runs an agent inside a KVM microVM (podman + krun) that shares a project
directory with the host. The agent gets a real kernel of its own, so
`--dangerously-skip-permissions` is safe: the boundary is the hypervisor, not
the prompt.

## Basics

```sh
psbx doctor                    # host readiness; FAIL means nothing will run
psbx run claude                # sandbox named after $PWD
psbx run claude -k node        # with a kit
psbx ls                        # lifecycle state
psbx exec <name> -- cmd        # over ssh, not podman exec
psbx shell <name>
psbx cp host.txt <name>:/tmp/ x also copies back: psbx cp <name>:/tmp/x ./x
psbx stop|start|rm <name>
```

`psbx run` on an existing stopped sandbox restarts it with its state intact; on
a running one it attaches to the console.

## Rules that are easy to get wrong

- `podman exec` does **not** work inside a krun sandbox. Always use `psbx exec`.
- Workspace paths are the same inside and outside the VM (no `/workspace` remap)
  unless a kit sets `workspace.path`.
- Files written in the sandbox come out on the host owned by you (keep-id).
- The agent runs as uid 1000, not root, even though the container starts as root.
- RAM comes out of the host: the default is auto-sized (1024/1536/2048 MiB
  by host RAM) against ~3.8 GiB free with the
  desktop up. Use `-k readonly` or `--ram 1024` for exploratory runs.
- A sandbox is not disposable unless you `rm` it — stopped sandboxes keep their
  installed packages, images and agent history, and they keep consuming disk.

## Credentials

Prefer the secret store, it does not land in the VM filesystem or `podman inspect`:

```sh
psbx secret set ANTHROPIC_API_KEY   # prompts, no echo
```

Falling back to `psbx login <name>` copies the host agent config into a sandbox
and is best-effort: rotating OAuth refresh tokens can invalidate the copy.
Logging in from inside the sandbox (`/login`) is the durable path; it persists
in the sandbox's own home.

## Kits

```sh
psbx kit ls
psbx kit new mykit          # .psbx/kits/mykit.toml
psbx kit show mykit         # resolved after mixins
psbx run claude -k mykit
```

A kit sets `image`, `packages`, `agent`, `command`, `env`, `mounts`,
`resources.cpus`, `resources.ram_mib`, `network.allow` and `mcp.enable`.
`mixin = ["base"]` layers another kit underneath.

## Network policy and secrets

```sh
psbx proxy --transparent --allow api.anthropic.com   # host-side, one per port
psbx run claude --proxy --enforce --allow api.anthropic.com
```

`--proxy` sets HTTP(S)_PROXY (cooperative). `--enforce` adds an nftables DNAT in
the container netns so TCP 80/443 cannot bypass the proxy. Injection rules in
`~/.config/psbx/config.toml` swap a sentinel for the real secret host-side; the
sandbox never holds the credential.

## Ports, clones, kits

```sh
psbx run claude -p 8080         # publish guest 8080 on 127.0.0.1:8080
psbx port ls|add|rm             # add/rm recreate the container (fs is committed)
psbx run claude --clone         # host repo read-only, private clone in the VM
psbx run claude -k github.com/owner/repo/kit.toml
```

`-k docker` gives a private podman engine over `/run/podman/podman.sock`; use
`podman --remote` and `--network=host` (netavark bridge fails in the guest).

## Dashboard and gateway

```sh
psbx tui                                  # interactive list/attach/start/stop/rm
psbx mcp gateway --sandbox NAME --port 9100
psbx mcp policy add TOOL --sandbox NAME   # empty policy = all tools
```

The gateway aggregates enabled MCP servers behind one endpoint and refuses
`tools/call` for tools outside the sandbox's policy.

## Host gotchas on this machine

- `psbx doctor` FAIL on **libkrunfw** means only `.so.6` is installed while
  libkrun wants `.so.5`: `sudo pacman -S --needed extra/libkrunfw5`.
- cgroups are not delegated under runit, so sandboxes run with
  `--cgroups=disabled` and are bounded by the krun annotations instead. Do not
  "fix" this by adding `--memory`, it makes every start fail.
- `sudo` inside a sandbox cannot work (virtiofs drops setuid). Do not tell the
  user to install things with sudo in the guest; the agent already runs with what
  the image ships. The guest is Wolfi, so extra packages come from kits (apk).

## Cleanup

```sh
psbx rm <name>     # sandbox, its filesystem and its ssh key
psbx prune         # every stopped sandbox
psbx df            # what they cost
podman image prune # psbx images are localhost/psbx-*
```

## Docs

Full documentation lives in `~/Git/system/psbx/docs/`:
architecture, security, kits, troubleshooting, compatibility.
