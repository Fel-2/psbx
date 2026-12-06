# psbx

MicroVM-isolated agent sandboxes on podman + krun. A podman-native take on
Docker Sandboxes: `psbx run claude` boots a KVM microVM with its own kernel,
shares your project directory, and gives the agent room to be autonomous
without trusting it with your machine.

A single static Go binary. No daemon, no account, no cloud, no interpreter.
podman is the daemon.

## Why krun

`world/krun` is crun built with libkrun. Invoked as `krun`, it boots the
container payload inside a KVM virtual machine: crun sets up the namespaces and
rootfs on the host, then hands off to libkrun, which starts a guest kernel and
runs the workload there. The container process never touches your kernel.

```
psbx run claude
  -> podman run --runtime krun
       -> crun prepares namespaces, mounts the rootfs
       -> libkrun boots a guest kernel (libkrunfw)
       -> claude runs as uid 1000 inside that guest
```

Verified here: guest `Linux 6.12.115` vs host `7.3.6-artix1-1`, guest RAM and
vCPUs exactly as requested. A kernel exploit in the sandbox has to break KVM,
not your host.

## Guest OS: Wolfi

The sandbox guest is **Wolfi** (Chainguard): glibc 2.44, an 18.7 MB base, rebuilt
continuously, packaged for containers.

Why not the obvious choices:

- **Alpine** is 6 MB but musl. `codex` and `opencode` ship glibc-linked native
  binaries, so musl breaks the agents you would actually pick.
- **Debian** is glibc but feature-frozen at glibc 2.36 (bookworm), and stable
  images drag in perl via `git` and a build toolchain nobody needs at runtime.
- **Arch** is current but its base is ~150 MB before you add anything, and it
  is a full distro where we want an assembled set.
- **Artix** has no maintained official OCI image; **Void**'s is stale. Both
  would mean owning the base build outright.

Wolfi means we own the *assembly* (which packages go in), not the maintenance:
glibc, openssl and node are patched upstream.

Measured on this machine:

| image | before | after |
|---|---|---|
| base | 739 MB | **234 MB** |
| `shell` | 739 MB | 234 MB |
| `claude` | 2.0 GB | 1.09 GB |
| `opencode` | 842 MB (broken) | 1.1 GB (642 MB rootfs) |

The base is dominated by Node (~110 MB binary + npm), not the distro, so this is
close to the floor for a Node agent. Anything heavier belongs in a kit:

```sh
psbx run opencode -k build     # +compilers and python
psbx run opencode -k docker    # +nested podman
psbx run opencode -k debug     # +strace, lsof, file, dig
```

## Host dependencies

Everything below is a system package; the Go binary adds none.

| Package | Why |
|---|---|
| `podman` | engine and lifecycle |
| `crun` | `krun` *is* crun in krun mode |
| `krun` | the runtime entry point (symlink + man page) |
| `libkrun` | the VMM |
| `libkrunfw5` | guest kernel + initramfs payload — this is the microVM |
| `openssh` | `psbx exec/shell/cp` go over ssh |
| `shadow` | `newuidmap`/`newgidmap` for rootless |
| `passt` | `pasta`, rootless podman networking |

```sh
sudo pacman -S --needed krun libkrunfw5 passt openssh
```

qemu is **not** used — libkrun is its own VMM.

## Install

```sh
./install.sh            # builds static binary -> ~/.local/bin/psbx
./install.sh --link     # dev mode: symlink the checkout build
```

Then `psbx doctor`. It never runs sudo and never touches podman state.

## Use

```sh
psbx doctor                      # is this host ready
psbx images build                # one-off: base + agent images
psbx run claude                  # sandbox in $PWD, named after the directory
psbx run codex -k node           # agent + kit
psbx run                         # default agent from config

psbx ls                          # NAME AGENT STATUS CPU RAM WORKSPACE
psbx exec claude -- git status   # run a command inside the VM (over ssh)
psbx shell                       # interactive shell in the VM
psbx cp ./file.txt claude:/tmp/  # sandbox:/path works on either side
psbx stop|start|rm claude
psbx prune                       # drop every stopped sandbox
psbx inspect claude              # how it is wired
psbx df                          # disk per sandbox
```

`psbx run` attaches to the agent on the sandbox console. `exec`, `shell` and
`cp` go over ssh into the guest, because `podman exec` cannot work with krun —
the process lives inside the VM, so the host crun has nothing to spawn.

Each sandbox gets its own sshd on `127.0.0.1:<port>` with a per-sandbox key at
`~/.local/share/psbx/sandboxes/<name>/ssh/`. `psbx inspect <name>` prints the
command, so an editor can attach over SSH.

## Agents

`claude`, `codex`, `gemini`, `copilot`, `opencode`, `shell`.

Each runs with its dangerous-autonomy flags on (`--dangerously-skip-permissions`
and friends) because the sandbox is the safety boundary, not the prompt. The
agent runs as uid 1000 inside the guest, not root, and its config directory is
copied into the sandbox rather than bind-mounted, so a sandbox cannot rewrite
host state.

## Credentials

Two paths, in order of reliability:

1. **API key through the podman secret store** — keeps it out of the image, out
   of `podman inspect`, and out of the sandbox filesystem:

   ```sh
   psbx secret set ANTHROPIC_API_KEY
   psbx run claude
   ```

   Any variable listed for the agent in `internal/agents/agents.go` that exists
   in your environment is picked up automatically at create time.

2. **Log in inside the sandbox** — `psbx run claude`, then `/login`. The token
   lands in the sandbox's own `~/.claude` and persists across stop/start.

`psbx login <sandbox>` re-copies your host agent config into a sandbox. Treat it
as best-effort: OAuth refresh tokens rotate, so a copied token can be
invalidated by a refresh on the host. Docker Sandboxes avoids this by keeping
credentials on the host and injecting them in a proxy after the request leaves
the VM — that needs TLS interception and a CA in the guest, not implemented.

## Kits

One file describes tools, budget, env, mounts and network:

```toml
name = "node"
mixin = ["base"]

packages = ["ripgrep", "jq"]

[resources]
cpus = 4
ram_mib = 3072

[env]
NODE_ENV = "development"

[mounts]
"~/.gitconfig" = "/home/agent/.gitconfig:ro"

[network]
allow = ["registry.npmjs.org"]

[mcp]
enable = ["github"]
```

```sh
psbx run claude -k node -k readonly
psbx kit new mykit        # scaffold .psbx/kits/mykit.toml
psbx kit show node        # resolved TOML, after mixins
```

TOML only — no YAML dependency. Kit `packages` are installed with `apk` because
the guest is Wolfi. Kits are searched in `./.psbx/kits`, then
`~/.config/psbx/kits`, then the shipped kits embedded in the binary.
Later kits win; lists merge.

## Network policy and credentials

Two modes, both run the proxy on the host so secrets never enter the VM.

**Explicit.** `--proxy` sets `HTTP(S)_PROXY` in the sandbox and points it at the
host proxy. Cooperative clients are filtered; anything that ignores the env var
still gets out.

```sh
psbx proxy --allow api.anthropic.com --allow github.com
psbx run claude --proxy --allow api.anthropic.com
```

**Transparent.** `--enforce` additionally installs an nftables rule in the
container's network namespace (OCI `createContainer` hook) that DNATs every
outbound TCP 80/443 to the proxy. The client needs no proxy settings and cannot
opt out.

```sh
psbx proxy --transparent --allow api.anthropic.com
psbx run claude --proxy --enforce --allow api.anthropic.com
```

This works because the sandbox runs with
`--network=pasta:--map-host-loopback=169.254.169.254`, which makes the host's
loopback reachable from inside the guest at that address. The hook needs
`nft` on the host and `CAP_NET_ADMIN` in the container; if the hook fails, the
container refuses to start rather than running unfiltered.

### Credential injection

Hosts with an `[[network.inject]]` rule are TLS-intercepted with a local CA
(`psbx ca` shows it). The sandbox only ever sees a sentinel; the real secret is
substituted on the host after the request leaves the VM.

```toml
[[network.inject]]
host   = "api.anthropic.com"
header = "x-api-key"
secret = "ANTHROPIC_API_KEY"   # psbx secret set ANTHROPIC_API_KEY
```

The CA is mounted at `/psbx/ca.pem` and trusted via the system store and
`NODE_EXTRA_CA_CERTS`. Verified end to end: a request carrying
`psbx-sentinel-ANTHROPIC_API_KEY` arrives upstream with the real key, and a
non-allowlisted host is refused.

### Honest limits

- TCP 80/443 and DNS (UDP+TCP 53) are redirected; other ports are not. An
  all-TCP redirect was tried and does not work here: under TSI the guest's
  reply traffic looks like new outbound sockets in the container netns, so a
  blanket DNAT also captures sshd's own replies and kills the sandbox. The only
  exemption that restored it (allow dport 22) reopens outbound SSH, so
  port-scoped enforcement is the honest option. Use `[network] allow_tcp_ports`
  to pass other ports through unproxied.
- The transparent mode requires `nft` on the host.
- `psbx exec` sessions do not inherit the container environment (sshd does not
  forward it), so the sentinel is visible to the agent process, not to exec.

## Ports, clones, remote kits

```sh
psbx run claude -p 8080            # publish a guest port on 127.0.0.1:8080
psbx run claude -p 0.0.0.0:8080:80 # bind, host port, guest port
psbx port ls / psbx port add claude 9090 / psbx port rm claude 9090
```

Ports are published by podman, so `port add`/`rm` on a running sandbox commits
its filesystem to an image and recreates the container — installed packages and
files survive the swap.

```sh
psbx run claude --clone            # host repo read-only, agent gets a private clone
```

The host tree is mounted read-only at `/run/sandbox/source`; the agent works in
`/home/agent/workspace`. Your working tree is never touched, so you can review a
diff before merging it back.

```sh
psbx run claude -k github.com/owner/repo/kits/backend.toml
psbx run claude -k https://example.com/kit.toml
```

Remote kits are fetched once and cached in `~/.local/share/psbx/kits-cache`.
`psbx completion bash|zsh|fish` prints a completion script.

## Dashboard

```sh
psbx tui
```

Arrow keys to select, `enter` attaches, `s` start, `x` stop, `d` delete,
`r` refresh, `q` quit. No dependencies — ANSI and raw mode only.

## Declarative environments

```toml
# psbxenv.toml
[[sandbox]]
name = "api"
agent = "claude"
workspace = "~/code/api"
kits = ["node"]
cpus = 4
ram_mib = 3072
ports = ["8080"]
clone = true
```

```sh
psbx env ls / psbx env up / psbx env down [--file PATH]
psbx settings set defaults.ram_mib 3072
psbx diagnose            # tarball of doctor + logs + config
psbx reset --force       # every sandbox, image, hook and cached kit
```

Extra workspaces mount alongside the primary one (`--workspace PATH[:GUEST]`,
repeatable), `~/.agents/skills` is mounted read-only at the same path when it
exists, `--gpu` adds `krun.gpu_flags` and `/dev/dri`, and
`[network] upstream_proxy` chains the proxy's own traffic.

## MCP

Servers run on the host; the sandbox only gets a socket bridge, so credentials
never enter the VM.

```sh
psbx mcp init                                   # example ~/.config/psbx/mcp.toml
psbx mcp enable github --sandbox myproj
psbx mcp serve github                           # host-side bridge
psbx mcp snippet github                         # config block for another agent
```

The **gateway** is one endpoint that aggregates every enabled server and
enforces a tool allowlist:

```sh
psbx mcp gateway --sandbox myproj --port 9100
psbx mcp policy add echo --sandbox myproj     # empty policy = all tools
psbx mcp policy ls --sandbox myproj
```

It answers `initialize`, merges `tools/list` from every enabled server (filtered
by policy) and routes `tools/call` to the owning server, refusing anything the
policy does not allow. Point the agent at `127.0.0.1:9100` instead of the
per-server bridges when you want one endpoint.

`enable` writes the bridge entry into the sandbox's Claude config
(`socat STDIO TCP:127.0.0.1:<port>`); under TSI the guest's `127.0.0.1` is the
host's, so it connects to the bridge without the server binary being in the VM.

## Known host quirks

Artix-specific, each cost real debugging time:

- **libkrun/libkrunfw skew.** Artix's `world/libkrun` 1.19.8-2 declares a
  dependency on `libkrunfw` 6.0.0, but the binary dlopens `libkrunfw.so.5`, so
  every start dies with `Couldn't find or load libkrunfw.so.5`. Fix:
  `sudo pacman -S --needed extra/libkrun extra/libkrunfw5` (pacman replaces the
  v6 payload in the same transaction). `psbx doctor` reports this.
- **No cgroup delegation on runit.** Rootless podman cannot create cgroups here,
  and crun's krun handler refuses to set limits without them, so sandboxes are
  created with `--cgroups=disabled` and bounded by the `krun.cpus` /
  `krun.ram_mib` annotations instead. The guest kernel can never exceed the RAM
  and vCPUs it was given, so the effective limit is the same.
- **virtiofs drops setuid.** `sudo` inside a sandbox cannot work. The container
  therefore starts as root, runs sshd, and drops to `agent` with `setpriv`.
- **`--userns=keep-id` overrides the image `USER`.** It forces the container to
  run as your uid, which is what makes workspace files come out owned by you,
  but anything needing root must ask for `--user 0` explicitly.
- **`podman exec` does not work with krun** — hence ssh.
- **Wolfi's npm skips lifecycle scripts**, and its BusyBox `setpriv` is a stub.
  Agents whose binary is fetched by a postinstall (`claude`, `opencode`) declare
  a `PostInstall` in `internal/agents/agents.go`; privilege dropping uses
  BusyBox `su -c 'exec "$0" "$@"'` instead of `setpriv`.
- **Seeding copies credentials and config only.** Runtime state (logs, caches,
  `opencode.db`, snapshot packs) is filtered out — inheriting it meant a 2.4 GB
  copy per sandbox and root-owned state directories.
- **RAM is the real constraint on this laptop.** A default sandbox wants 2 GiB
  against ~4 GiB available with the desktop up. Use `--ram` or the `readonly`
  kit for exploratory runs.

## What is missing versus Docker Sandboxes

- Cloud sandboxes and `sbx move` — local only.
- `sbx tui`, scheduled runs, template registry.
- Nested Docker parity: `-k docker` runs a root-owned podman service inside the
  guest, reached over `/run/podman/podman.sock` (`CONTAINER_HOST` is exported).
  Rootless podman cannot work there — `newuidmap` needs setuid, which virtiofs
  drops. Storage is `vfs` (slow), and netavark's bridge ruleset fails in the
  guest, so use `--network=host` for nested containers.

## Layout

```
main.go                     entry point
internal/cli/               argument parsing and dispatch
internal/spec/              sandbox spec -> podman create args
internal/sandbox/           lifecycle, ssh transport, disk usage
internal/images/            base and agent image builds
internal/agents/            agent definitions
internal/kits/              kit loading, mixins, merging
internal/proxy/             allowlist forward proxy
internal/mcp/               host-side MCP bridge
internal/doctor/            host readiness checks
internal/assets/files/      embedded Containerfile, entrypoint, kits, config
```

Build: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o psbx .`

Not pushed to any remote.
