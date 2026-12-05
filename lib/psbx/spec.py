import os
import time
from pathlib import Path

from . import config as cfgmod
from .agents import get_agent
from .util import HOME, die, sanitize_name

CONTAINER_PREFIX = "psbx-"
GUEST_HOME = "/home/agent"


class RunSpec:
    def __init__(self, name, agent, cfg):
        self.name = name
        self.agent = agent
        self.image = None
        self.cfg = cfg
        self.workspace = None
        self.guest_workspace = GUEST_HOME
        self.command = list(agent.command)
        self.env = {}
        self.mounts = []
        self.secrets = []
        self.cpus = cfgmod.resolve_cpus(cfg)
        self.ram_mib = int((cfg.get("defaults") or {}).get("ram_mib") or 2048)
        self.kits = []
        suffix = (cfg.get("sandbox") or {}).get("hostname_suffix", "sbx")
        self.hostname = f"{name}.{suffix}"
        self.proxy = None
        self.ssh_port = None
        self.ssh_key = None
        self.ssh_pub = None

    @property
    def container(self):
        return CONTAINER_PREFIX + self.name

    def cpu_annotation(self):
        return max(1, min(16, int(self.cpus)))

    def ram_annotation(self):
        return max(128, int(self.ram_mib))

    def to_dict(self):
        return {
            "name": self.name,
            "agent": self.agent.name,
            "image": self.image,
            "workspace": self.workspace,
            "guest_workspace": self.guest_workspace,
            "command": self.command,
            "env": sorted(self.env),
            "mounts": [{"host": h, "guest": g, "mode": m} for h, g, m in self.mounts],
            "secrets": self.secrets,
            "cpus": self.cpus,
            "ram_mib": self.ram_mib,
            "kits": [k.name for k in self.kits],
            "ssh_port": self.ssh_port,
            "ssh_key": self.ssh_key,
        }


def expand_mount(host, guest):
    host_path = str(Path(str(host)).expanduser())
    guest_spec = str(guest)
    mode = "rw"
    if ":" in guest_spec:
        head, _, tail = guest_spec.rpartition(":")
        if tail in ("ro", "rw"):
            guest_spec, mode = head, tail
    guest_path = guest_spec or host_path
    return (host_path, guest_path, mode)


def _kit_workspace_path(kits):
    for kit in kits:
        path = (kit.workspace or {}).get("path")
        if path and path != "same":
            return str(path)
    return None


def build_spec(name, agent_name, workspace, kits=None, cfg=None, overrides=None):
    cfg = cfg or cfgmod.load()
    overrides = overrides or {}
    kits = list(kits or [])

    agent = get_agent(agent_name or (cfg.get("defaults") or {}).get("agent"))
    if agent is None:
        die(f"unknown agent: {agent_name}")

    for kit in kits:
        declared = kit.agent
        if not declared:
            continue
        alt = get_agent(declared)
        if alt is None:
            die(f"kit '{kit.name}' names unknown agent: {declared}")
        if alt.name != agent.name:
            agent = alt

    if overrides.get("agent"):
        alt = get_agent(overrides["agent"])
        if alt is None:
            die(f"unknown agent: {overrides['agent']}")
        agent = alt

    resolved = sanitize_name(overrides.get("name") or name)
    spec = RunSpec(resolved, agent, cfg)
    spec.command = list(agent.command)
    spec.kits = kits

    image = None
    guest_ws = _kit_workspace_path(kits)
    for kit in kits:
        declared_command = kit.get("command")
        if declared_command:
            spec.command = list(declared_command)
        for key, value in (kit.env or {}).items():
            spec.env[str(key)] = str(value)
        res = kit.resources
        if res.get("cpus"):
            spec.cpus = int(res["cpus"])
        if res.get("ram_mib"):
            spec.ram_mib = int(res["ram_mib"])
        if kit.image:
            image = kit.image
        for host, guest in (kit.mounts or {}).items():
            spec.mounts.append(expand_mount(host, guest))

    if workspace:
        ws_path = Path(workspace).expanduser().resolve()
        if not ws_path.is_dir():
            die(f"workspace is not a directory: {ws_path}")
        spec.workspace = str(ws_path)
        guest_path = guest_ws or str(ws_path)
    else:
        guest_path = guest_ws or (GUEST_HOME + "/workspace")
    spec.guest_workspace = guest_path
    if spec.workspace:
        spec.mounts.append((spec.workspace, guest_path, "rw"))

    if overrides.get("cpus"):
        spec.cpus = int(overrides["cpus"])
    if overrides.get("ram_mib"):
        spec.ram_mib = int(overrides["ram_mib"])
    for key, value in (overrides.get("env") or {}).items():
        spec.env[str(key)] = str(value)
    if overrides.get("command"):
        spec.command = list(overrides["command"])

    spec.image = image
    for host, guest in (cfg.get("mounts") or {}).items():
        spec.mounts.append(expand_mount(host, guest))
    for name_var in ((cfg.get("env") or {}).get("passthrough") or []):
        value = os.environ.get(name_var)
        if value:
            spec.env[name_var] = value
    spec.proxy = overrides.get("proxy")
    return spec


def config_sandbox_dir(spec, rel):
    from .util import sandbox_dir

    return sandbox_dir(spec.name) / "home" / rel


def agent_config_mounts(spec):
    mounts = []
    for rel in spec.agent.config_paths:
        src = HOME / rel
        dst = config_sandbox_dir(spec, rel)
        mounts.append((str(dst), f"{GUEST_HOME}/{rel}", "rw"))
        _ = src
    return mounts


def seed_agent_config(spec, force=False):
    import shutil

    seeded = []
    for rel in spec.agent.config_paths:
        src = HOME / rel
        dst = config_sandbox_dir(spec, rel)
        if not src.exists():
            dst.parent.mkdir(parents=True, exist_ok=True)
            if not dst.exists():
                dst.mkdir(parents=True, exist_ok=True)
            seeded.append((rel, "empty"))
            continue
        if dst.exists() and not force:
            seeded.append((rel, "kept"))
            continue
        try:
            if dst.exists() or dst.is_symlink():
                if dst.is_dir() and not dst.is_symlink():
                    shutil.rmtree(dst)
                else:
                    dst.unlink()
            dst.parent.mkdir(parents=True, exist_ok=True)
            if src.is_dir():
                shutil.copytree(src, dst, symlinks=True, ignore=shutil.ignore_patterns("*.log", "cache", "node_modules"))
            else:
                shutil.copy2(src, dst)
            seeded.append((rel, "copied"))
        except OSError as exc:
            from .util import warn

            warn(f"could not seed {rel}: {exc}")
            seeded.append((rel, "failed"))
    return seeded


def ensure_ssh(spec):
    import hashlib
    import socket

    from .util import run, sandbox_dir

    d = sandbox_dir(spec.name) / "ssh"
    d.mkdir(parents=True, exist_ok=True)
    d.chmod(0o700)
    priv = d / "id_ed25519"
    pub = d / "id_ed25519.pub"
    if not priv.exists() or not pub.exists():
        run(["ssh-keygen", "-t", "ed25519", "-N", "", "-C", f"psbx-{spec.name}", "-f", str(priv)])
    priv.chmod(0o600)
    pub.chmod(0o600)
    spec.ssh_key = str(priv)
    spec.ssh_pub = str(pub)
    if not spec.ssh_port:
        base = 2300
        seed = int(hashlib.sha256(spec.name.encode()).hexdigest()[:8], 16)
        for offset in range(100):
            port = base + (seed + offset) % 100
            probe = socket.socket()
            try:
                probe.bind(("127.0.0.1", port))
                spec.ssh_port = port
                break
            except OSError:
                continue
            finally:
                probe.close()
        if not spec.ssh_port:
            die("no free host port for the sandbox ssh endpoint (range 2300-2399)")
    return spec


def create_args(spec, runtime_name="krun"):
    args = [
        "--name", spec.container,
        "--label", f"psbx.sandbox={spec.name}",
        "--label", f"psbx.agent={spec.agent.name}",
        "--label", f"psbx.workspace={spec.workspace or ''}",
        "--label", f"psbx.created={int(time.time())}",
        "--label", f"psbx.kits={','.join(k.name for k in spec.kits)}",
        "--label", f"psbx.cpus={spec.cpus}",
        "--label", f"psbx.ram={spec.ram_mib}",
        "--label", f"psbx.image={spec.image}",
        "--runtime", runtime_name,
        "--annotation", f"krun.cpus={spec.cpu_annotation()}",
        "--annotation", f"krun.ram_mib={spec.ram_annotation()}",
        "--hostname", spec.hostname,
        "--userns", "keep-id",
        "--user", "0",
        "--workdir", spec.guest_workspace,
        "--interactive",
        "--tty",
    ]
    runtime_cfg = spec.cfg.get("runtime") or {}
    if (runtime_cfg.get("cgroups") or "disabled") == "disabled":
        args += ["--cgroups=disabled"]
    else:
        args += ["--memory", f"{spec.ram_annotation()}m", "--cpus", str(spec.cpu_annotation())]
    kvm = runtime_cfg.get("kvm_device") or "/dev/kvm"
    if os.path.exists(kvm):
        args += ["-v", f"{kvm}:{kvm}"]
    if runtime_cfg.get("dns_use_tcp", True):
        args += ["--dns-option", "use-vc"]
    args += ["--shm-size", "512m"]
    if spec.ssh_port and spec.ssh_pub:
        args += ["-p", f"127.0.0.1:{spec.ssh_port}:22"]
        args += ["-v", f"{spec.ssh_pub}:{GUEST_HOME}/.ssh/authorized_keys:ro"]
        args += ["-e", "PSBX_SSH=1"]
    for host, guest, mode in spec.mounts:
        args += ["-v", f"{host}:{guest}:{mode}"]
    for key, value in spec.env.items():
        args += ["-e", f"{key}={value}"]
    for name in spec.secrets:
        args += ["--secret", name]
    if spec.proxy:
        args += ["-e", f"PSBX_PROXY={spec.proxy}"]
    args += [spec.image, *spec.command]
    return args


def workspace_default_name(workspace, agent_name):
    if workspace:
        return sanitize_name(Path(workspace).expanduser().resolve().name)
    return sanitize_name(agent_name)
