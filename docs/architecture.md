# Architecture

How a `psbx run` turns into a process inside a KVM guest, and why each hop is
built the way it is.

```
host                                    container netns        guest (KVM)
──────────────────────────────────────  ─────────────────────  ──────────────
psbx (Go, static)
 └─ podman create/start
     └─ conmon
         └─ crun (as `krun`)
             ├─ sets up userns/pid/mount/ipc/uts/cgroup
             ├─ mounts the rootfs
             └─ libkrun ── virtio ──▶  guest kernel 6.12 (libkrunfw)
                                          └─ /usr/local/bin/psbx-entrypoint
                                              ├─ sshd :22
                                              ├─ optional podman service
                                              └─ drop to uid 1000 ─▶ agent
```

## Why krun

`world/krun` is crun built with libkrun. Invoked as `krun`, crun prepares a
normal OCI container and then hands execution to libkrun, which boots a guest
kernel and runs the payload there. The process never touches the host kernel.

Compared with alternatives:

| | isolation | size |
|---|---|---|
| runc/crun namespaces | shared kernel | 0 |
| gVisor | user-space kernel, no hardware boundary | small |
| Kata | microVM per pod, heavier (qemu + agent) | large |
| **krun** | **microVM per container** | **libkrun 5.7 MB + 25 MB fw** |

## The pieces

### 1. Namespaces and the user mapping

`--userns=keep-id` maps the host uid to the same uid inside the container. That
is what makes files the agent writes in a bind-mounted workspace come out owned
by *you* on the host, not by a subuid.

`keep-id` also overrides the image `USER`, so the container starts as uid 1000.
sshd needs root, so the container is created with `--user 0` explicitly and the
entrypoint drops privileges itself.

### 2. Entrypoint and privilege drop

`psbx-entrypoint` (embedded in the binary, written to
`~/.local/share/psbx/entrypoint.sh` and bind-mounted read-only, so it can change
without rebuilding images) runs as root and:

1. installs the CA into the system store if one is mounted,
2. clones `/run/sandbox/source` when `PSBX_CLONE=1`,
3. starts a root-owned `podman system service` when `PSBX_ENGINE=1`,
4. starts sshd on 22,
5. `setpriv`s to uid 1000 and execs the agent.

`setpriv` comes from `util-linux-bins`. Wolfi's BusyBox `setpriv` is a stub with
no `--reuid`, which is why the package is pinned.

### 3. Control plane: ssh, not exec

`podman exec` **cannot work** with krun: the process lives inside the guest, so
the host crun has nothing to spawn. Every out-of-band operation therefore goes
over ssh into the guest:

- `psbx exec` → `ssh agent@127.0.0.1 -p <port> 'cd <ws>; <cmd>'`
- `psbx shell` → same with `-t`
- `psbx cp` → `tar -cf - | ssh 'tar -xf -'` (no sftp-server needed)

Each sandbox gets a keypair at `~/.local/share/psbx/sandboxes/<name>/ssh/` and a
host port in `2300-2399` published by podman. `psbx inspect` prints the exact ssh
command, which is also how an editor attaches.

sshd does **not** forward the container environment, so `psbx exec` replays the
sandbox env from `meta.json` as `export` statements before the command.

### 4. Networking: TSI + pasta

krun's default mode is TSI: the guest has no network interface and its socket
calls are executed by the VMM in the container netns. Consequences, all of them
surprising at first:

- The guest **cannot reach its own loopback** — `connect(127.0.0.1)` lands in
  the container netns, not the guest.
- Therefore an `ssh -L` tunnel into a guest service does not work; ports are
  published with podman `-p` instead.
- A guest listener is still reachable from the host, because TSI proxies
  `listen()` into the netns where podman forwards it.
- The guest's *replies* look like new outbound sockets on the host side, which
  is why an all-TCP DNAT breaks sshd (see [security.md](security.md)).

To let a sandbox reach the host-side proxy at all, sandboxes created with a proxy
use `--network=pasta:--map-host-loopback=169.254.169.254`, which maps the host
loopback to that address inside the guest.

### 5. Egress enforcement

When `--enforce` is set, an OCI hook is generated at
`~/.local/share/psbx/hooks/psbx-egress.json` with stage **`createContainer`**
(prestart maps to `createRuntime`, which runs before the container netns
exists, so nft fails there). Podman reads hooks on **start**, not create, so the
hooks dir is stored in metadata and replayed on every start.

The hook runs the host's `nft` inside the container netns:

```
accept            → the proxy address itself (avoid loops)
dnat :53          → the DNS filter
accept            → ports in allow_tcp_ports
dnat tcp 80/443   → the HTTPS proxy
```

### 6. Proxy and credential injection

The proxy listens on the host. For hosts with an `[[network.inject]]` rule it
terminates TLS with a certificate from a local CA (`~/.config/psbx/ca/`), so it
can rewrite headers; every other host is tunneled untouched.

Sequence for an injected request:

```
agent sends  x-api-key: psbx-sentinel-ANTHROPIC_API_KEY
   │
   ├─ CONNECT api.anthropic.com  (allowlist check)
   ├─ TLS terminated with a CA-signed cert for that host
   ├─ header rewritten: sentinel → real secret (host-side)
   └─ forwarded upstream with the real credential
```

The real secret never exists inside the VM.

### 7. Ports

Published with podman `-p` at create time. Adding one to a running sandbox means
committing its filesystem to an image and recreating the container
(`podman commit` → `rm` → `create` → `start`), so installed packages survive.

## State

| Where | What |
|---|---|
| podman labels | sandbox name, agent, workspace, cpus, ram, image, kits |
| `sandboxes/<name>/meta.json` | full config needed to recreate faithfully |
| `sandboxes/<name>/ports.json` | published ports |
| `sandboxes/<name>/mcp.json` | enabled servers + tool policy |
| `sandboxes/<name>/home/` | seeded agent config (credentials only, no runtime state) |

No daemon and no database: `podman ps --filter label=psbx.sandbox` is the truth.
