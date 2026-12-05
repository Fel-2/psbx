import json
import os
import shutil
import subprocess
import sys
from pathlib import Path


class PsbxError(Exception):
    pass


def die(msg):
    raise PsbxError(msg)


def warn(msg):
    print(f"psbx: {msg}", file=sys.stderr)


HOME = Path(os.environ.get("HOME") or Path.home())
XDG_CONFIG = Path(os.environ.get("XDG_CONFIG_HOME") or HOME / ".config")
XDG_DATA = Path(os.environ.get("XDG_DATA_HOME") or HOME / ".local/share")
XDG_STATE = Path(os.environ.get("XDG_STATE_HOME") or HOME / ".local/state")

CONFIG_HOME = XDG_CONFIG / "psbx"
DATA_HOME = XDG_DATA / "psbx"
STATE_HOME = XDG_STATE / "psbx"

CONFIG_FILE = CONFIG_HOME / "config.toml"
MCP_FILE = CONFIG_HOME / "mcp.toml"
SANDBOX_DIR = DATA_HOME / "sandboxes"
BUILD_DIR = DATA_HOME / "build"


def ensure_dirs():
    for d in (CONFIG_HOME, DATA_HOME, STATE_HOME, SANDBOX_DIR, BUILD_DIR):
        d.mkdir(parents=True, exist_ok=True)


def sandbox_dir(name):
    d = SANDBOX_DIR / name
    d.mkdir(parents=True, exist_ok=True)
    return d


class Result:
    def __init__(self, argv, proc):
        self.argv = argv
        self.stdout = proc.stdout
        self.stderr = proc.stderr
        self.returncode = proc.returncode

    @property
    def ok(self):
        return self.returncode == 0


def run(argv, capture=True, check=True, env=None, cwd=None, interactive=False):
    argv = [str(a) for a in argv]
    full_env = os.environ.copy()
    if env:
        full_env.update({k: str(v) for k, v in env.items()})
    if interactive:
        proc = subprocess.run(argv, env=full_env, cwd=cwd)
        result = Result(argv, proc)
        if check and proc.returncode != 0:
            die(f"command failed ({proc.returncode}): {' '.join(argv)}")
        return result
    proc = subprocess.run(
        argv,
        capture_output=capture,
        text=True,
        env=full_env,
        cwd=cwd,
    )
    result = Result(argv, proc)
    if check and proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").strip()
        die(f"command failed: {' '.join(argv)}" + (f"\n{detail}" if detail else ""))
    return result


def run_stream(argv, env=None, cwd=None):
    argv = [str(a) for a in argv]
    full_env = os.environ.copy()
    if env:
        full_env.update({k: str(v) for k, v in env.items()})
    proc = subprocess.Popen(argv, env=full_env, cwd=cwd)
    proc.wait()
    if proc.returncode != 0:
        die(f"command failed ({proc.returncode}): {' '.join(argv)}")


def run_json(argv, **kw):
    res = run(argv, **kw)
    text = (res.stdout or "").strip()
    if not text:
        return None
    try:
        return json.loads(text)
    except json.JSONDecodeError as exc:
        die(f"could not parse JSON from {' '.join(map(str, argv))}: {exc}")


def which(name):
    return shutil.which(name)


def read_toml(path):
    import tomllib

    path = Path(path)
    if not path.exists():
        return {}
    with path.open("rb") as fh:
        return tomllib.load(fh)


def read_yaml(path):
    path = Path(path)
    text = path.read_text()
    try:
        import yaml
    except ImportError:
        die("PyYAML is required for YAML kits: pacman -S python-yaml")
    return yaml.safe_load(text) or {}


def read_structured(path):
    path = Path(path)
    if not path.exists():
        die(f"no such file: {path}")
    suffix = path.suffix.lower()
    if suffix in (".toml",):
        return read_toml(path)
    if suffix in (".yaml", ".yml"):
        return read_yaml(path)
    if suffix in (".json",):
        return json.loads(path.read_text())
    die(f"unsupported kit format: {path.suffix} (use .toml, .yaml or .json)")


def human_bytes(n):
    for unit in ("B", "KiB", "MiB", "GiB", "TiB"):
        if abs(n) < 1024 or unit == "TiB":
            return f"{n:.1f}{unit}" if unit != "B" else f"{int(n)}B"
        n /= 1024


def mem_total_mib():
    try:
        with open("/proc/meminfo") as fh:
            for line in fh:
                if line.startswith("MemTotal:"):
                    return int(line.split()[1]) // 1024
    except OSError:
        pass
    return 0


def mem_available_mib():
    try:
        with open("/proc/meminfo") as fh:
            for line in fh:
                if line.startswith("MemAvailable:"):
                    return int(line.split()[1]) // 1024
    except OSError:
        pass
    return 0


def cpu_count():
    try:
        return len(os.sched_getaffinity(0))
    except AttributeError:
        return os.cpu_count() or 1


def sanitize_name(text):
    out = []
    for ch in str(text).strip().lower():
        if ch.isalnum():
            out.append(ch)
        elif ch in "-_.":
            out.append(ch)
        else:
            out.append("-")
    name = "".join(out).strip("-._")
    while "--" in name:
        name = name.replace("--", "-")
    return name or "sandbox"
