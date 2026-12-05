# psbx

MicroVM-isolated agent sandboxes on podman + krun. A podman-native take on
Docker Sandboxes: `psbx run claude` boots a KVM microVM with its own kernel,
shares your project directory, and gives the agent room to be autonomous
without trusting it with your machine.

No daemon, no account, no cloud. podman is the daemon.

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

Verified on this box: guest `Linux 6.12.115` vs host `7.3.6-artix1-1`, guest
RAM and vCPUs exactly as requested. A kernel exploit in the sandbox has to
break KVM, not your host.

## Requirements

- podman (rootless), crun, `/dev/kvm`, `newuidmap`
- `krun` — `sudo pacman -S --needed krun`
- `libkrunfw5` — see *Known host quirks*

## Install

```sh
./install.sh            # ~/.local/bin/psbx
./install.sh --link     # dev mode: symlink back to this checkout
```

Then `psbx doctor`. It never runs sudo and never touches your podman state.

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
psbx cp ./file.txt claude:/tmp/  # copy in; sandbox:/path -> host for out
psbx stop|start|rm claude
psbx prune                       # drop every stopped sandbox
psbx inspect claude              # how it is wired
psbx df                          # disk per sandbox
```

`psbx run` attaches to the agent on the sandbox console. `exec`, `shell` and
`cp` go over ssh into the guest, because `podman exec` cannot work with krun —
the process lives inside the VM, so the host crun has nothing to spawn.

Each sandbox gets its own sshd on `127.0.0.1:<port>` with a per-sandbox key at
`~/.local/share/psbx/sandboxes/<name>/ssh/`. That also means an editor can
attach over SSH: `psbx inspect <name>` prints the command.

## Agents

`claude`, `codex`, `gemini`, `copilot`, `opencode`, `shell`.

Each agent runs with its dangerous-autonomy flags on (`--dangerously-skip-permissions`
and friends) because the sandbox is the safety boundary, not the prompt. The
agent runs as uid 1000 inside the guest, not root, and its config directory is
copied into the sandbox rather than bind-mounted, so the sandbox cannot rewrite
your host state.

## Credentials

Two paths, in order of reliability:

1. **API key through the podman secret store** — keeps it out of the image,
   out of `podman inspect`, and out of the sandbox filesystem:

   ```sh
   psbx secret set ANTHROPIC_API_KEY
   psbx run claude
   ```

   Any variable listed for the agent in `lib/psbx/agents.py` that exists in
   your environment is picked up automatically at create time.

2. **Log in inside the sandbox** — `psbx run claude`, then `/login`. The token
   lands in the sandbox's own `~/.claude` and persists across stop/start.

`psbx login <sandbox>` re-copies your host agent config into a sandbox. Treat
it as best-effort: OAuth refresh tokens rotate, so a copied token can be
invalidated by a refresh on the host. Docker Sandboxes avoids this entirely by
keeping credentials on the host and injecting them in a proxy after the request
leaves the VM — that needs TLS interception and a CA in the guest, which is not
implemented here.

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
psbx kit show node        # resolved dict, after mixins
```

TOML, YAML or JSON. Kits are searched in `./.psbx/kits`, then
`~/.config/psbx/kits`, then the shipped `kits/`. Later kits win; lists merge.

## Network policy

MicroVMs normally get TSI networking, which hands the guest your host's routing
table — fast, but there is no network namespace to filter. `psbx proxy` runs an
allowlist forward proxy and `--proxy` points the sandbox at it:

```sh
psbx run claude --proxy --allow api.anthropic.com --allow github.com
psbx proxy --allow api.anthropic.com     # or run it yourself, foreground
```

Be clear about the threat model: this is an advisory proxy. A process that
ignores `HTTP_PROXY` gets out. Enforcing it needs transparent redirection
(TPROXY/nftables) or passt networking — not implemented yet.

## MCP

Servers run on the host; the sandbox only gets a socket bridge, so credentials
never enter the VM.

```sh
psbx mcp init                                   # example ~/.config/psbx/mcp.toml
psbx mcp enable github --sandbox myproj
psbx mcp serve github                           # host-side bridge
psbx mcp snippet github                         # config block for another agent
```

`enable` writes the bridge entry into the sandbox's Claude config
(`socat STDIO TCP:127.0.0.1:<port>`); under TSI the guest's `127.0.0.1` is the
host's, so it connects to the bridge without the server binary being in the VM.

## Known host quirks

These are Artix-specific and cost real debugging time:

- **libkrun/libkrunfw skew.** Artix's `libkrun` 1.19.8 dlopens
  `libkrunfw.so.5`, but `world/libkrunfw` 6.0.0 only provides `.so.6`, so every
  start dies with `Couldn't find or load libkrunfw.so.5`. Install the v5 payload:
  `sudo pacman -S --needed extra/libkrunfw5` (or align with
  `sudo pacman -S --needed extra/libkrun`). `psbx doctor` reports this.
- **No cgroup delegation on runit.** Rootless podman cannot create cgroups here,
  and crun's krun handler refuses to set limits without them, so psbx creates
  sandboxes with `--cgroups=disabled` and bounds the VM with the `krun.cpus` /
  `krun.ram_mib` annotations instead. The guest kernel can never exceed the RAM
  and vCPUs it was given, so the effective limit is the same.
- **virtiofs drops setuid.** `sudo` inside the sandbox cannot work. The
  container therefore starts as root, runs sshd, and drops to `agent` with
  `setpriv`.
- **`--userns=keep-id` overrides the image `USER`.** It forces the container to
  run as your uid, which is what makes workspace files come out owned by you,
  but it means anything needing root must ask for `--user 0` explicitly.
- **`podman exec` does not work with krun** — hence ssh.
- **RAM is the real constraint on this laptop.** A default sandbox wants 2 GiB
  against ~3.8 GiB available with the desktop up. Use `--ram` or the `readonly`
  kit for exploratory runs.

## What is missing versus Docker Sandboxes

- Cloud sandboxes and `sbx move` — local only.
- Credential injection through a host proxy (needs TLS interception).
- Enforcing network policy rather than advisory proxying.
- `sbx tui`, scheduled runs, and the template registry.
- Nested Docker parity: podman is installed in the guest with `vfs` storage, so
  image builds work but are slow and disk-hungry.

## Layout

```
bin/psbx              entrypoint
lib/psbx/cli.py       argument parsing and dispatch
lib/psbx/spec.py      sandbox spec -> podman create args
lib/psbx/sandbox.py   lifecycle, ssh transport, disk usage
lib/psbx/images.py    base and agent image builds
lib/psbx/agents.py    agent definitions
lib/psbx/kits.py      kit loading, mixins, merging
lib/psbx/net.py       allowlist forward proxy
lib/psbx/mcp.py       host-side MCP bridge
lib/psbx/doctor.py    host readiness checks
images/               Containerfile payload and guest entrypoint
kits/                 shipped kits
```

Not pushed to any remote.
