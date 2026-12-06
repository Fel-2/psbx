# Security model

What psbx actually protects against, what it does not, and how each claim was
verified.

## Threat model

You are running an agent with `--dangerously-skip-permissions` and no human in
the loop. Assume it will do something wrong: delete files, run a fork bomb,
follow instructions injected into a README, `curl | sh` from a random host, or
build a malicious dependency.

The goal is that none of that reaches your kernel, your home directory beyond
the mounted workspace, or your credentials.

## Layers

### 1. Hardware boundary

Each sandbox is a KVM microVM with its own kernel (`6.12.115` guest vs
`7.3.6-artix1-1` host, verified). A guest kernel exploit has to break KVM to
escape. This is the layer that makes autonomous agents defensible at all; a
shared-kernel container does not have it.

### 2. Not root

The container starts as uid 0 (sshd needs it) and immediately drops to uid 1000
before running the agent. Root inside the guest is still available to the
entrypoint, not to the agent.

### 3. Filesystem

- The workspace is a bind mount (virtiofs). Everything else in `$HOME` is
  untouched.
- `--clone` mounts the repo **read-only** at `/run/sandbox/source` and gives the
  agent a private clone, so it cannot modify your working tree at all.
- Agent config (`~/.claude`, `~/.config/opencode`, …) is **copied** into the
  sandbox, never bind-mounted, so a sandbox cannot rewrite host state.
- Seeding filters runtime state: no logs, caches, `opencode.db`, or snapshot
  packs. (Before this filter, one sandbox seeded 2.4 GB and inherited
  root-owned state directories.)

### 4. Network

Two modes. `--proxy` is advisory (`HTTP(S)_PROXY`). `--enforce` is real: nftables
in the container netns redirects egress, so ignoring the env var does not help.

What is enforced today:

| Vector | Result |
|---|---|
| HTTP/HTTPS to a non-allowlisted host | refused (CONNECT/DNS) |
| DNS lookup of a non-allowlisted name | NXDOMAIN from the filter |
| Connect to a raw IP (no SNI) | refused — the proxy cannot verify a name |
| Certificate pinning / wrong host | TLS terminated with a CA cert for that host |
| Credential in the guest | never present; only a sentinel |

Verified:

```
curl https://httpbin.org/headers   (allowlisted)      → 200
curl https://example.com/          (not allowlisted)  → rc=6  (DNS denied)
curl https://93.184.215.14/        (raw IP)           → rc=35 (no SNI, refused)
header sent as psbx-sentinel-…                        → real key upstream
```

### 5. Credentials

`psbx secret set NAME` puts the value in the podman secret store. The guest gets
the secret as a file under `/run/secrets` only when there is no injection rule;
with a rule it gets a sentinel instead and the host proxy substitutes the real
value after the request leaves the VM.

## Known gaps

These are real. They are documented rather than papered over.

### Only TCP 80/443 and DNS 53 are redirected

Other ports are not proxied. `[network] allow_tcp_ports` explicitly passes ports
through unproxied, so the default is "no coverage" rather than "allowed".

An all-TCP redirect was implemented and reverted. Under TSI the guest's reply
traffic appears as **new outbound sockets** in the container netns, so
`ct state new … dnat` also captured sshd's replies and every `psbx exec` died
with exit 255. The only exemption that restored it (allowing dport 22) reopened
outbound SSH — trading a real hole for a fake one. Closing this properly needs
`REDIRECT` + `SO_ORIGINAL_DST` with the proxy inside the container netns, which
rootless `nsenter` does not permit.

**Impact:** an agent can still reach services on ports other than 80/443 (e.g.
SMTP on 25, an internal service on 5432) if it knows the address.

### DNS filtering is only as good as the redirect

If a process caches a resolved IP, or an IP is hardcoded, the DNS filter is
irrelevant — but the SNI check still refuses the TLS connection.

### Nested podman

`-k docker` runs a root-owned podman service in the guest. Rootless podman is
impossible there: `newuidmap` needs setuid, which virtiofs does not honour.
Nested containers also need `--network=host`, because netavark's bridge ruleset
fails in the guest. A container inside the sandbox therefore shares the
sandbox's network namespace — still inside the VM, but without an extra
namespace boundary.

### The proxy is a single point of trust

It runs as your user on the host, holds the real credentials, and terminates
TLS for injected hosts. Compromise of the proxy process is compromise of those
credentials. Keep `~/.config/psbx/ca/ca-key.pem` (0600) private.

### Not defended against

- A malicious *kit* or *image*: kits run package installs and can drop arbitrary
  files into the guest; agent images install npm packages. Review kits you did
  not write.
- Host kernel or KVM bugs (the boundary is only as good as KVM).
- Side channels (Spectre-class) between guest and host.

## Verifying the boundary yourself

```sh
psbx run shell -- uname -r        # must differ from `uname -r` on the host
psbx run shell -- id -u           # 1000
psbx run shell -- sh -c 'ls /dev/kvm'   # present, but you are inside a guest
psbx exec <name> -- sh -c 'sudo -n true; echo $?'   # fails: virtiofs drops setuid
```
