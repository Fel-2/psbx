# psbx

MicroVM-isolated agent sandboxes on podman + krun. A podman-native answer to
Docker Sandboxes: `psbx run claude` boots a KVM microVM with its own kernel,
shares your project, and lets an agent run unattended without trusting it with
your machine.

One static Go binary. No daemon, no account, no cloud, no interpreter. podman is
the daemon.

```
psbx run claude
  └─ podman --runtime krun
       ├─ crun sets up namespaces and the rootfs on the host
       ├─ libkrun boots a guest kernel (libkrunfw)
       └─ claude runs as uid 1000 inside that guest
```

Verified on this machine: guest `Linux 6.12.115` vs host `7.3.6-artix1-1`,
guest RAM/vCPUs exactly as requested, glibc 2.44 in the guest.

| | |
|---|---|
| Base guest image | **234 MB** (Wolfi, glibc 2.44) |
| `claude` sandbox | **682 MB** |
| Per-sandbox disk delta | KiB (images are shared) |
| Boot to agent | a few seconds |

---

## Quick start

```sh
# 1. host packages (Artix/Arch)
sudo pacman -S --needed podman krun libkrunfw5 passt openssh

# 2. build and install the single binary
./install.sh

# 3. check the host
psbx doctor

# 4. first sandbox (builds images once, ~2 min)
psbx run claude
```

`psbx doctor` is the first thing to run when anything misbehaves. It checks
`/dev/kvm`, the krun runtime, the libkrunfw payload, cgroup delegation, subuid
mappings, free RAM and disk, and prints the exact package to install for
anything broken.

---

## Commands

| Command | What it does |
|---|---|
| `psbx run [agent] [path]` | create if needed, then start the agent (default: cwd) |
| `psbx create [agent] [path]` | create without starting |
| `psbx ls` | sandboxes: name, agent, status, cpus, ram, workspace |
| `psbx exec NAME -- CMD` | run a command inside the VM (over ssh) |
| `psbx shell [NAME]` | interactive shell in the VM |
| `psbx cp SRC DST` | copy either way; `NAME:/path` on one side |
| `psbx port add NAME [B:]H[:G]` | publish a guest port on the host |
| `psbx port ls \| rm` | list and remove published ports |
| `psbx stop \| start \| rm NAME` | lifecycle |
| `psbx prune` | remove every stopped sandbox |
| `psbx inspect NAME` | how a sandbox is wired, including its ssh command |
| `psbx logs NAME` | agent console output |
| `psbx login NAME` | refresh agent credentials from the host |
| `psbx df` | disk used per sandbox |
| `psbx tui` | interactive dashboard |
| `psbx env ls \| up \| down` | declarative sandboxes from `psbxenv.toml` |
| `psbx doctor` | host readiness |
| `psbx diagnose` | tarball of doctor + logs + config |
| `psbx reset` | delete every sandbox, image, hook and cache |

Setup and plumbing: `psbx images build|ls`, `psbx kit ls|show|new|path`,
`psbx secret set|ls|rm`, `psbx mcp …`, `psbx proxy`, `psbx ca`,
`psbx settings set`, `psbx config`, `psbx completion bash|zsh|fish`.

### Run flags

```
-n/--name NAME        sandbox name (default: workspace basename)
-k/--kit NAME         kit, repeatable; local path, name, or remote URL
-e/--env K=V          extra environment
--agent NAME          override the agent
--cpus N --ram MiB    microVM resources
--no-workspace        no host directory mounted
--workspace P[:G]     extra workspace, repeatable
--clone               host repo read-only, agent gets a private clone
-p/--publish [B:]H[:G] publish a guest port, repeatable
--proxy               route egress through the host proxy
--enforce             also DNAT egress in the container netns (see security)
--allow HOST          extra proxy allowlist entry, repeatable
--gpu                 expose /dev/dri with krun.gpu_flags
-q/--quiet            less output
-- CMD...             override the agent command
```

---

## Agents

`claude`, `codex`, `gemini`, `copilot`, `opencode`, `shell`.

Each gets its dangerous-autonomy flags on (`--dangerously-skip-permissions` and
friends) because the sandbox is the safety boundary, not the prompt. The agent
runs as **uid 1000**, not root, and its config directory is copied into the
sandbox rather than bind-mounted, so a sandbox can never rewrite host state.

Credentials, best to worst:

```sh
psbx secret set ANTHROPIC_API_KEY     # never enters the VM filesystem
psbx run claude                       # any agent env var on the host is picked up
```

Or log in from inside the sandbox (`/login`); that persists in the sandbox's own
home. `psbx login NAME` re-copies host config and is best-effort — OAuth refresh
tokens rotate.

---

## Kits

One TOML file describes an environment:

```toml
name = "node"
mixin = ["base"]                # layer another kit underneath

packages = ["ripgrep", "jq"]    # installed with apk in the guest
[resources]
cpus = 4
ram_mib = 3072
[env]
NODE_ENV = "development"
[mounts]
"~/.gitconfig" = "/home/agent/.gitconfig:ro"
[files]
"/etc/motd" = "hello"
[network]
allow = ["registry.npmjs.org"]
[mcp]
enable = ["github"]
```

```sh
psbx run claude -k node -k readonly
psbx kit new mykit                                   # scaffold
psbx kit show node                                   # resolved TOML after mixins
psbx run claude -k github.com/owner/repo/kit.toml    # remote, cached
```

Searched in `./.psbx/kits`, `~/.config/psbx/kits`, then the embedded kits. Later
kits win; lists merge. Full reference: [docs/kits.md](docs/kits.md).

Shipped kits: `base`, `node`, `python`, `readonly`, `build`, `debug`, `docker`.

---

## Network and credentials

Two layers, both on the host so secrets never enter the VM.

**Explicit** (`--proxy`): sets `HTTP(S)_PROXY`. Cooperative clients are filtered;
anything ignoring the env var still gets out.

**Enforced** (`--proxy --enforce`): an OCI `createContainer` hook installs
nftables rules in the container's network namespace, DNATing outbound TCP 80/443
and DNS to the proxy. The client needs no proxy settings and cannot opt out.

```sh
psbx proxy --transparent --allow api.anthropic.com
psbx run claude --proxy --enforce --allow api.anthropic.com
```

Hosts with an `[[network.inject]]` rule are TLS-intercepted with a local CA
(`psbx ca`): the sandbox only ever sees a sentinel, and the real secret is
substituted on the host after the request leaves the VM.

```toml
[[network.inject]]
host   = "api.anthropic.com"
header = "x-api-key"
secret = "ANTHROPIC_API_KEY"
```

Verified end to end: a request carrying `psbx-sentinel-ANTHROPIC_API_KEY` arrives
upstream with the real key; a non-allowlisted host is refused at DNS *and* at
SNI; a direct-IP connection is refused for having no SNI.

---

## Isolation model

| Layer | What it gives you |
|---|---|
| KVM microVM (krun) | own kernel; a guest kernel exploit must break KVM |
| keep-id userns | workspace files land on the host owned by you |
| uid 1000 in guest | agent is not root even though the container starts as root |
| host-side proxy | credentials and network policy live outside the VM |
| ssh-only control | `podman exec` is impossible with krun; exec is a real ssh session |

### Honest limits

- **Only TCP 80/443 and DNS 53 are redirected.** Other ports are not. A blanket
  all-TCP redirect was tried and breaks: under TSI the guest's reply traffic
  looks like new outbound sockets, so DNAT also captures sshd's replies. Use
  `[network] allow_tcp_ports` to pass specific ports through.
- **Nested podman needs `--network=host`** — netavark's bridge ruleset fails in
  the guest — and uses `vfs` storage.
- **`sudo` does not work in the guest** (virtiofs drops setuid). The image is
  built so the agent never needs it.
- **RAM is the real constraint** on a 7.6 GB laptop: the default sandbox wants
  2 GiB. Use `--ram` or `-k readonly`.

Details and threat model: [docs/security.md](docs/security.md).

---

## Host requirements

| Package | Why |
|---|---|
| `podman` | engine and lifecycle |
| `crun` | `krun` *is* crun in krun mode |
| `krun` | runtime entry point (symlink + man page) |
| `libkrun` | the VMM |
| `libkrunfw5` | guest kernel + initramfs payload — this *is* the microVM |
| `openssh` | `psbx exec/shell/cp` go over ssh |
| `shadow` | `newuidmap`/`newgidmap` for rootless |
| `passt` | `pasta`, rootless podman networking |
| `nftables` | only for `--enforce` |

qemu is **not** used. The Go binary adds no runtime dependencies
(`CGO_ENABLED=0` static build).

---

## Files

```
~/.config/psbx/config.toml      settings
~/.config/psbx/mcp.toml         MCP server definitions (host-side)
~/.config/psbx/ca/              local CA for credential injection
~/.config/psbx/psbxenv.toml     default declarative environment
~/.local/share/psbx/sandboxes/  per-sandbox metadata, ssh key, seeded config
~/.local/share/psbx/hooks/      generated OCI egress hook
~/.local/share/psbx/entrypoint.sh  guest entrypoint, mounted at run time
~/.local/share/psbx/kits-cache/ remote kits
~/.local/state/psbx/proxy.log   proxy log
```

A sandbox is a podman container named `psbx-<name>`, labelled `psbx.sandbox` and
friends. `podman ps -a --filter label=psbx.sandbox` is the source of truth.

---

## Development

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o psbx .
./install.sh --link      # symlink the build into ~/.local/bin
gofmt -l . && go vet ./...
```

Guest images are rebuilt with `psbx images build --force [agent]`. The guest
entrypoint is mounted from `~/.local/share/psbx/entrypoint.sh`, so changing it
does **not** need an image rebuild.

```
main.go                  entry point
internal/cli/            parsing, dispatch, TUI, env/settings/diagnose
internal/spec/           sandbox spec -> podman create args
internal/sandbox/        lifecycle, ssh transport, ports, disk usage
internal/images/         base and agent image builds
internal/agents/         agent definitions
internal/kits/           kit loading, mixins, merging, remote fetch
internal/proxy/          allowlist proxy, CA/MITM, DNS filter, egress hook
internal/mcp/            per-server bridge and gateway with policy
internal/doctor/         host readiness
internal/assets/files/   embedded Containerfile, entrypoint, kits
```

---

## More

- [docs/architecture.md](docs/architecture.md) — how the pieces fit
- [docs/security.md](docs/security.md) — threat model and gaps
- [docs/kits.md](docs/kits.md) — kit reference
- [docs/troubleshooting.md](docs/troubleshooting.md) — every quirk found so far
- [docs/compatibility.md](docs/compatibility.md) — parity with Docker Sandboxes

## License

GPL-3.0-or-later — see [LICENSE](LICENSE).

psbx is free software: you can redistribute and modify it under the terms of the
GNU General Public License as published by the Free Software Foundation, either
version 3 or (at your option) any later version. It is distributed in the hope
that it will be useful, but **without any warranty**; see the licence for
details.

Mirrored at `ssh://git@10.66.66.1:2223/fel/psbx.git` and
`git@github.com:Fel-2/psbx.git`.
