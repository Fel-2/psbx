# Compatibility with Docker Sandboxes

What `sbx` has, what psbx has, and what is deliberately out of scope.

## Same ground

| Capability | `sbx` | psbx |
|---|---|---|
| MicroVM per sandbox, own kernel | ✅ | ✅ krun / libkrun |
| Agent images | templates | `claude`, `codex`, `gemini`, `copilot`, `opencode`, `shell` |
| Workspace passthrough, same absolute paths | ✅ | ✅ |
| Clone mode (read-only source, private clone) | ✅ | ✅ `--clone` |
| Extra workspaces | ✅ | ✅ `--workspace` |
| Persistent sandbox state across stop/start | ✅ | ✅ |
| Kits (layered, YAML) | ✅ | ✅ TOML, mixins, `[files]` |
| Remote kits | `github.com/acme/kits/x.yaml` | ✅ same form |
| Secret store | ✅ | ✅ podman secrets |
| Credential injection (sentinel + host rewrite) | ✅ | ✅ local CA + MITM |
| Network allowlist | ✅ policy | ✅ proxy |
| Enforced egress | all TCP, transparent | TCP 80/443 + DNS 53 |
| MCP per sandbox | ✅ gateway | ✅ bridge + gateway with tool policy |
| Port publishing | `sbx port` | `psbx port`, `-p` |
| SSH into the sandbox for editors | ✅ | ✅ per-sandbox key, `inspect` prints it |
| Private container engine | Docker per VM | `-k docker` (podman service) |
| Disk usage | `sbx df` | `psbx df` |
| Diagnostics | `sbx diagnose` | `psbx diagnose` |
| Shell completion | `sbx completion` | ✅ |
| Dashboard | `sbx tui` | `psbx tui` |
| Declarative environments | `sbx env` + YAML | `psbx env` + TOML |
| Settings writes | `sbx settings` | `psbx settings set` |
| Reset | `sbx reset` | `psbx reset` |

## Different by design

| | `sbx` | psbx |
|---|---|---|
| Daemon | `sandboxd` | none — podman is the daemon |
| Account | `sbx login` required | none |
| Telemetry | yes | none |
| Privilege | rootful daemon | rootless podman end to end |
| Config format | YAML | TOML |
| Distribution | Docker Desktop / brew | one static binary |

## Out of scope

- **Cloud sandboxes, `sbx move`, `ttl`, `schedule`, `volume`** — these exist to
  sell cloud compute. psbx is local-only on purpose.
- **macOS / Windows** — needs Linux + KVM.
- **AI Governance, MCP Enterprise Gateway, hardened images** — org-wide controls
  and paid tiers; meaningless on a single-user machine.

## Where psbx is stricter

- **Egress is deny-by-default at DNS and SNI**, so a raw-IP connection is refused
  outright rather than forwarded.
- **The agent never runs as root**, even though the container starts as root.
- **Agent config is copied, not mounted**, so a sandbox cannot modify host state.

## Where `sbx` is stronger

- **All-TCP enforcement.** Docker forwards every TCP connection; psbx covers
  80/443 and DNS. This is the single biggest gap — see
  [security.md](security.md#only-tcp-80443-and-dns-53-are-redirected).
- **Nested engine.** Docker gives each VM a private engine with normal storage
  and networking; psbx's `vfs` + `--network=host` is workable, not equivalent.
- **Cross-platform.** Hypervisor.framework and WHP support.

## Verifying the claim

```sh
psbx run shell -- uname -r    # guest kernel, differs from host
psbx doctor                   # host readiness, exact package names
psbx ls                       # real state, from podman labels
```
