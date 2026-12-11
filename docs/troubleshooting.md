# Troubleshooting

Every failure below was hit for real while building this on Artix + runit, with
the actual cause. Start with `psbx doctor`; it detects most of these.

## `Couldn't find or load libkrunfw.so.5`

Artix's `world/libkrun` 1.19.8-2 declares a dependency on `libkrunfw` 6.0.0 but
the binary dlopens `libkrunfw.so.5`, which that package does not provide.

```sh
sudo pacman -S --needed --overwrite '/usr/lib/libkrunfw.so' extra/libkrun extra/libkrunfw5
```

Pacman replaces the v6 payload in the same transaction. `psbx doctor` reports
this as `libkrunfw` FAIL with the exact command.

## `krun: cannot set limits without cgroups`

Rootless podman cannot create cgroups on a runit system (no systemd delegation),
and crun's krun handler refuses to set limits without them. psbx therefore
creates sandboxes with `--cgroups=disabled` and bounds the VM with
`krun.cpus` / `krun.ram_mib` instead. The guest kernel can never exceed the RAM
and vCPUs it was given, so the effective limit is identical.

Do not "fix" this by adding `--memory` — it makes every start fail.

## `podman exec` → "the handler does not support exec"

Not a bug. With krun the process lives inside the VM, so the host crun has
nothing to spawn. Use `psbx exec`, which is an ssh session.

## `psbx exec` → `Permission denied (publickey)`

Two historical causes, both fixed, but worth knowing:

- `sshd` refuses accounts with no password (`User agent not allowed because
  account is locked`) — the image sets an unusable password for `agent`.
- The `agent` user's config must be owned by uid 1000 and not group-writable.

Check with `psbx inspect NAME` for the ssh command, then run it verbosely.

## `sudo` fails inside the sandbox

Expected. virtiofs does not honour setuid, so `sudo`, `newuidmap` and anything
else relying on it is dead inside the guest. The image is built so the agent
never needs root; `-k build` / `-k docker` provide what you would otherwise
install.

## Agent says "native binary not installed" / postinstall did not run

Wolfi's npm skips lifecycle scripts for some packages. Agents whose binary is
fetched by a postinstall (`claude`, `opencode`) declare a `PostInstall` step in
`internal/agents/agents.go`, run in the same layer as the install. If you add an
agent, check whether its package needs one.

## `psbx cp` → `scp: Connection closed`

Older builds used `scp`, which needs `sftp-server` in the guest (absent on
Wolfi). `cp` now streams tar over ssh, so this should not happen; if it does,
check that `tar` exists in the guest (`-k build` adds it if you replaced the
base image).

## Guest cannot reach `127.0.0.1`

Expected under TSI: the guest has no network interface, and its socket calls are
executed in the container netns. `connect(127.0.0.1)` from inside the guest
therefore does **not** reach a guest-local service.

Consequences: `ssh -L` into a guest service does not work, and a guest's own
`curl localhost:PORT` may fail even though the listener is fine. Publish ports
with `psbx port add` / `-p` instead.

## `--enforce` breaks `psbx exec`

An all-TCP DNAT also captures sshd's replies, because TSI makes them look like
new outbound sockets. Current builds only redirect 80/443 + DNS, which is safe.
If you extend the hook, remember `ct state new` and that any blanket rule will
hit the sandbox's own control channel.

## Nested `podman run` → `netavark: nftables error`

The guest's netns cannot apply netavark's bridge ruleset. Use
`--network=host`:

```sh
podman --remote run --rm --network=host alpine echo hi
```

## Nested podman → `newuidmap: Could not set caps`

Rootless podman is impossible in the guest (setuid is dropped by virtiofs). The
`docker` kit runs a root-owned service and points `CONTAINER_HOST` at it.

## OCI hook did not run

Podman reads hooks on **start**, not create, and `prestart` maps to
`createRuntime` (before the container netns exists, so `nft` gets EPERM). psbx
generates the hook with stage `createContainer` and replays `--hooks-dir` on
every start from `meta.json`.

## Sandbox is huge on disk

Check `psbx df`. The base image is shared; only the writable layer is per
sandbox. If a single sandbox is gigabytes, it is nested podman's `vfs` storage or
an agent's own cache. `psbx rm` reclaims it.

## First sandbox creation is slow

Expected: the first `psbx run` builds the base and agent images (one-off, ~2
min each). After that, creation is seconds.

## Everything is slow / the laptop freezes

Memory. The default sandbox is auto-sized from host RAM (1024/1536/2048 MiB
for ≤5/≤10/>10 GiB hosts; set `defaults.ram_mib` to pin it). Use `--ram` or
`-k readonly` to go lower. zram + earlyoom are assumed (see the
machine notes); `psbx doctor` warns when free RAM is below the requested size.

## Sandbox will not start: `no logs from conmon`

If `psbx start` fails with `container create failed (no logs from conmon)`, the
runtime died during init and podman hid its error — retrying the start surfaces
it, and psbx now does that retry for you (and reads crun's `oci-log` as a
fallback). The usual cause is a mount whose source is a file but whose
destination is a directory in the guest — check kit `[mounts]` — or a
`workspace.path` that does not exist inside the guest image.

## Seeded config is an empty file / sandbox will not start after a config change

Fixed in the symlink-seeding fix: a symlinked agent config root used to be
copied as a 0-byte file (WalkDir lstat vs Stat), and the stale destination was
then "kept" forever. Seeding now follows symlinks at every level and reseeds
when the destination kind mismatches the source. If you have a sandbox created
by an older build in that state, `psbx rm NAME` and recreate it.
