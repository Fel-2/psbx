# Kits

A kit is one TOML file describing an environment: packages, budget, env, mounts,
files, network policy and MCP servers.

## Reference

```toml
name = "node"                    # required; defaults to the filename
description = "what this is for"

mixin = ["base"]                 # layer other kits underneath (string or list)

image = "docker.io/library/node:22-bookworm-slim"  # optional base image
agent = "claude"                 # optional: change the agent
command = ["claude", "--flag"]   # optional: override the agent command

packages = ["ripgrep", "jq"]     # installed with apk (Wolfi guest)

[resources]
cpus = 4
ram_mib = 3072

[workspace]
path = "same"                    # "same" keeps host paths; anything else remaps

[env]
NODE_ENV = "development"

[mounts]
"~/.gitconfig" = "/home/agent/.gitconfig:ro"   # :ro or :rw, default rw

[files]
"/etc/motd" = "hello"            # written into the image at build time

[network]
allow = ["registry.npmjs.org"]

[mcp]
enable = ["github"]
```

## Merge rules

- Mixins are applied first, then the kit itself. Later wins.
- `packages`, `network.allow`, `mcp.enable` **union**.
- `env`, `mounts`, `files` **merge by key**, later wins.
- Scalars (`image`, `agent`, `resources.*`, `workspace.path`) are overridden.

`psbx kit show NAME` prints the resolved TOML after mixins, which is the fastest
way to check what you actually get.

## Sources

Search order:

1. `./.psbx/kits` (project-local, checked in with the repo)
2. `~/.config/psbx/kits`
3. embedded in the binary

Remote kits:

```sh
psbx run claude -k https://example.com/kit.toml
psbx run claude -k github.com/owner/repo/kits/backend.toml   # HEAD of default branch
```

Fetched once and cached under `~/.local/share/psbx/kits-cache/`, keyed by URL
hash. Delete the cache to refresh.

## Shipped kits

| Kit | What it adds |
|---|---|
| `base` | sane network allowlist (anthropic, openai, github, npm, pypi) |
| `node` | 4 vCPU / 3 GiB, ripgrep, jq, npm registry reachable |
| `python` | python3 + pip, build toolchain, PyPI reachable |
| `readonly` | 1 vCPU / 1 GiB for exploratory runs |
| `build` | `build-base`, python3, unzip, xz, autoconf, automake (+~180 MB) |
| `debug` | strace, lsof, file, procps, netcat, dig (+~25 MB) |
| `docker` | a private podman engine over a unix socket (see below) |

The base guest is deliberately bare: no compilers, no python, no nested engine.
Kits are how you opt in, so the common case stays at 234 MB.

## The `docker` kit

Nested containers, the way it actually works inside a microVM:

```sh
psbx run claude -k docker
# inside:
podman --remote run --rm --network=host alpine echo hi
```

- A **root-owned** `podman system service` is started by the entrypoint and
  exposed at `/run/podman/podman.sock`; `CONTAINER_HOST` and `DOCKER_HOST` are
  exported for the agent and replayed into `psbx exec` sessions.
- Rootless podman cannot work here: `newuidmap` needs setuid, which virtiofs
  drops.
- Storage is `vfs` — correct, but slow and disk-hungry.
- Use `--network=host`: netavark's bridge ruleset fails inside the guest.

## Writing a kit

```sh
psbx kit new mykit      # .psbx/kits/mykit.toml
psbx kit show mykit     # resolved
psbx run shell -k mykit
```

Start from `base` almost always:

```toml
name = "rust"
mixin = ["base", "build"]

packages = ["rust", "cargo", "openssl-dev"]

[resources]
cpus = 4
ram_mib = 4096

[network]
allow = ["static.crates.io", "index.crates.io", "github.com"]
```

Note that `[files]` content is baked into the image at build time, so changing a
kit's files changes its image tag (the cache key includes them).
