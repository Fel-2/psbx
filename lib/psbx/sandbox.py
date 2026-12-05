import json
import shlex
import shutil
import sys

from . import images
from .spec import create_args, ensure_ssh, seed_agent_config
from .util import SANDBOX_DIR, die, human_bytes, run_stream, sandbox_dir, warn
from .util import run as util_run

SSH_OPTS = [
    "-o", "StrictHostKeyChecking=no",
    "-o", "UserKnownHostsFile=/dev/null",
    "-o", "LogLevel=ERROR",
    "-o", "IdentitiesOnly=yes",
    "-o", "ConnectTimeout=15",
]

SSH_USER = "agent"
SSH_HOST = "127.0.0.1"


def meta_path(name):
    return sandbox_dir(name) / "meta.json"


def write_meta(spec):
    path = meta_path(spec.name)
    path.write_text(json.dumps(spec.to_dict(), indent=2))


def read_meta(name):
    path = SANDBOX_DIR / name / "meta.json"
    if not path.is_file():
        return {}
    try:
        return json.loads(path.read_text())
    except json.JSONDecodeError:
        return {}


def list_sandboxes(podman):
    rows = []
    for item in podman.containers():
        labels = item.get("Labels") or {}
        if isinstance(labels, str):
            labels = {}
        names = item.get("Names") or []
        if isinstance(names, str):
            names = [names]
        name = names[0] if names else ""
        rows.append(
            {
                "name": labels.get("psbx.sandbox") or name.replace("psbx-", ""),
                "container": name,
                "agent": labels.get("psbx.agent", "?"),
                "status": (item.get("State") or item.get("Status") or "?").lower(),
                "workspace": labels.get("psbx.workspace", ""),
                "cpus": labels.get("psbx.cpus", ""),
                "ram": labels.get("psbx.ram", ""),
                "kits": labels.get("psbx.kits", ""),
                "created": labels.get("psbx.created", ""),
            }
        )
    rows.sort(key=lambda r: r["name"])
    return rows


def find(podman, name):
    wanted = name[5:] if name.startswith("psbx-") else name
    for row in list_sandboxes(podman):
        if row["name"] == wanted or row["container"] == name:
            return row
    return None


def prepare_image(podman, spec, force=False, quiet=False):
    if spec.kits and (spec.kits[-1].packages or spec.kits[-1].image):
        return images.ensure_kit_image(podman, spec.agent, spec.kits[-1], force=force, quiet=quiet)
    if spec.image:
        if not podman.image_exists(spec.image):
            podman.pull(spec.image)
        return spec.image
    return images.ensure_agent(podman, spec.agent, force=force, quiet=quiet)


def attach_secrets(podman, spec):
    import os

    for var in spec.agent.env:
        if var in spec.env:
            continue
        value = os.environ.get(var)
        if not value:
            continue
        podman.secret_create(var, value)
        if var not in spec.secrets:
            spec.secrets.append(var)
    return spec.secrets


def create(podman, spec, force=False, quiet=False):
    if podman.exists(spec.container):
        if not force:
            die(f"sandbox '{spec.name}' already exists (use psbx rm {spec.name})")
        podman.rm(spec.container)
    spec.image = prepare_image(podman, spec, quiet=quiet)
    seeded = seed_agent_config(spec, force=force)
    if not quiet:
        for rel, how in seeded:
            if how == "copied":
                print(f"psbx: seeded {rel} from host")
    attach_secrets(podman, spec)
    ensure_ssh(spec)
    write_meta(spec)
    podman.create(create_args(spec))
    return spec


def run(podman, spec, quiet=False):
    row = find(podman, spec.name)
    if row is None:
        create(podman, spec, quiet=quiet)
        podman.start_attached(spec.container)
        return
    if row["status"] == "running":
        run_stream([podman.bin, "attach", row["container"]])
        return
    podman.start_attached(spec.container)


def ssh_target(podman, name):
    row = find(podman, name)
    if row is None:
        die(f"no such sandbox: {name}")
    meta = read_meta(row["name"])
    port = meta.get("ssh_port")
    key = meta.get("ssh_key")
    if not port or not key:
        die(f"sandbox '{row['name']}' has no ssh endpoint — recreate it (psbx rm {row['name']} && psbx run ...)")
    return row, int(port), key


def exec_in(podman, name, command, force_tty=None):
    row, port, key = ssh_target(podman, name)
    if row["status"] != "running":
        die(f"sandbox '{row['name']}' is {row['status']}, start it with: psbx start {row['name']}")
    argv = ["ssh", "-p", str(port), "-i", key, *SSH_OPTS]
    if force_tty is None:
        force_tty = sys.stdin.isatty()
    if force_tty:
        argv.append("-t")
    else:
        argv += ["-o", "BatchMode=yes"]
    argv.append(f"{SSH_USER}@{SSH_HOST}")
    remote_cmd = " ".join(shlex.quote(str(c)) for c in command)
    workdir = read_meta(row["name"]).get("guest_workspace")
    if workdir:
        remote_cmd = f"cd {shlex.quote(workdir)} 2>/dev/null; {remote_cmd}"
    argv.append(remote_cmd)
    return run_stream(argv)


def stop(podman, name):
    row = find(podman, name)
    if row is None:
        die(f"no such sandbox: {name}")
    podman.stop(row["container"])


def start(podman, name, quiet=False):
    row = find(podman, name)
    if row is None:
        die(f"no such sandbox: {name}")
    if row["status"] == "running":
        return
    podman.stream(["start", row["container"]])
    _ = quiet


def remove(podman, name):
    row = find(podman, name)
    if row is None:
        die(f"no such sandbox: {name}")
    podman.rm(row["container"])
    shutil.rmtree(SANDBOX_DIR / row["name"], ignore_errors=True)


def prune(podman):
    removed = []
    for row in list_sandboxes(podman):
        if row["status"] in ("running", "paused", "created", "initializing"):
            continue
        podman.rm(row["container"])
        shutil.rmtree(SANDBOX_DIR / row["name"], ignore_errors=True)
        removed.append(row["name"])
    return removed


def _remote_parts(spec):
    if ":" not in spec:
        return None
    name, _, path = spec.partition(":")
    if "/" in name or name.startswith("."):
        return None
    return name, path


def copy(podman, src, dst):
    src_remote = _remote_parts(src)
    dst_remote = _remote_parts(dst)
    if src_remote and dst_remote:
        die("cannot copy between two sandboxes directly; stage through the host")
    if not src_remote and not dst_remote:
        die("one side must be NAME:/path")
    name = (src_remote or dst_remote)[0]
    _row, port, key = ssh_target(podman, name)
    argv = ["scp", "-P", str(port), "-i", key, *SSH_OPTS, "-r"]

    def rewrite(spec, remote):
        if remote is None:
            return spec
        return f"{SSH_USER}@{SSH_HOST}:{remote[1]}"

    argv.append(rewrite(src, src_remote))
    argv.append(rewrite(dst, dst_remote))
    run_stream(argv)


def disk_usage(podman):
    rows = list_sandboxes(podman)
    total = 0
    out = []
    for row in rows:
        entry = {"name": row["name"], "size": 0}
        try:
            data = podman.inspect(row["container"], size=True)
            entry["size"] = int((data.get("SizeRw") or 0) or 0)
        except Exception:
            pass
        total += entry["size"]
        out.append(entry)
    return out, total


def tail_log(podman, name, lines=40):
    row = find(podman, name)
    if row is None:
        die(f"no such sandbox: {name}")
    res = util_run([podman.bin, "logs", "--tail", str(lines), row["container"]], check=False)
    return (res.stdout or "") + (res.stderr or "")
