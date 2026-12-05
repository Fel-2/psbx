import os
import shutil
import subprocess
from pathlib import Path

from . import config as cfgmod
from .util import cpu_count, human_bytes, mem_available_mib, mem_total_mib, which

OK = "ok"
WARN = "warn"
BAD = "bad"
INFO = "info"


def _check(results, status, name, detail=""):
    results.append((status, name, detail))


def _libkrunfw():
    lib_dirs = ["/usr/lib", "/usr/local/lib", "/usr/lib64", "/lib"]
    found = {}
    libkrun_path = None
    for base in lib_dirs:
        if not os.path.isdir(base):
            continue
        try:
            entries = os.listdir(base)
        except OSError:
            continue
        for entry in entries:
            if not entry.startswith("libkrunfw.so."):
                continue
            version = entry[len("libkrunfw.so."):]
            major = version.split(".")[0]
            found.setdefault(major, os.path.join(base, entry))
    for base in lib_dirs:
        candidate = os.path.join(base, "libkrun.so.1")
        if os.path.exists(candidate):
            libkrun_path = os.path.realpath(candidate)
            break
    if not found:
        return "missing"
    if libkrun_path:
        try:
            with open(libkrun_path, "rb") as fh:
                blob = fh.read()
            for major in list(found):
                if f"libkrunfw.so.{major}".encode() in blob:
                    return found[major]
        except OSError:
            pass
    if "5" in found:
        return found["5"]
    if "6" in found:
        return "wrong-major"
    return next(iter(found.values()))


def _subuid(user):
    for path in ("/etc/subuid", "/etc/subgid"):
        found = False
        try:
            with open(path) as fh:
                for line in fh:
                    if line.split(":", 1)[0] == user:
                        found = True
                        break
        except OSError:
            pass
        if not found:
            return path
    return None


def run_checks(podman=None):
    results = []
    cfg = cfgmod.load()

    podman_bin = which("podman")
    if podman_bin:
        res = subprocess.run([podman_bin, "--version"], capture_output=True, text=True)
        _check(results, OK, "podman", res.stdout.strip())
    else:
        _check(results, BAD, "podman", "not installed — pacman -S podman")

    krun_bin = which("krun")
    if krun_bin:
        real = os.path.realpath(krun_bin)
        _check(results, OK, "krun runtime", f"{krun_bin} -> {real}")
    else:
        _check(results, BAD, "krun runtime", "missing — sudo pacman -S krun")

    fw = _libkrunfw()
    if fw == "missing":
        _check(
            results,
            BAD,
            "libkrunfw",
            "no libkrunfw found — sudo pacman -S --needed libkrunfw5",
        )
    elif fw == "wrong-major":
        _check(
            results,
            BAD,
            "libkrunfw",
            "libkrun wants libkrunfw.so.5 but only .so.6 is installed "
            "(artix libkrun packaging skew) — sudo pacman -S --needed extra/libkrunfw5",
        )
    else:
        _check(results, OK, "libkrunfw", fw)

    for tool in ("crun", "passt", "newuidmap", "newgidmap"):
        path = which(tool)
        _check(results, OK if path else (BAD if tool == "crun" else WARN), tool, path or "not found")

    kvm = (cfg.get("runtime") or {}).get("kvm_device") or "/dev/kvm"
    kvm_path = Path(kvm)
    if not kvm_path.exists():
        _check(results, BAD, "KVM device", f"{kvm} missing — enable VT-x in BIOS")
    else:
        st = kvm_path.stat()
        mode = oct(st.st_mode & 0o777)
        readable = os.access(kvm, os.R_OK | os.W_OK)
        owner = f"uid {st.st_uid} gid {st.st_gid} mode {mode}"
        if readable:
            _check(results, OK, "KVM device", f"{kvm} {owner}")
        else:
            _check(results, BAD, "KVM device", f"{kvm} not writable by this user ({owner})")

    nested = Path("/sys/module/kvm_intel/parameters/nested")
    if not nested.exists():
        nested = Path("/sys/module/kvm_amd/parameters/nested")
    if nested.exists():
        try:
            value = nested.read_text().strip()
        except OSError:
            value = "?"
        _check(results, OK if value in ("Y", "1") else INFO, "nested virt", f"{nested.parent.parent.parent.name} nested={value}")

    user = os.environ.get("USER") or os.environ.get("LOGNAME") or ""
    missing = _subuid(user)
    if missing:
        _check(results, WARN, "subuid/subgid", f"no entry for {user} in {missing} — rootless podman limits may fail")
    else:
        _check(results, OK, "subuid/subgid", f"entry present for {user}")

    total = mem_total_mib()
    avail = mem_available_mib()
    default_ram = int((cfg.get("defaults") or {}).get("ram_mib") or 2048)
    detail = f"{avail} MiB free of {total} MiB, default sandbox wants {default_ram} MiB"
    status = OK if avail >= default_ram + 512 else WARN
    _check(results, status, "memory", detail)

    try:
        usage = shutil.disk_usage(str(Path.home()))
        free_gib = usage.free / (1024**3)
        _check(results, OK if free_gib >= 10 else WARN, "disk", f"{free_gib:.0f} GiB free on $HOME")
    except OSError:
        pass

    _check(results, INFO, "cpus", f"{cpu_count()} usable, default sandbox takes {cfgmod.resolve_cpus(cfg)}")

    if podman is not None:
        try:
            info = podman.info()
            store = info.get("store") or {}
            if store:
                _check(results, OK, "storage", f"{store.get('graphDriverName')} at {store.get('graphRoot')}")
            sec = info.get("host", {}).get("security", {})
            if sec:
                _check(results, OK, "rootless", str(sec.get("rootless")))
        except Exception as exc:
            _check(results, WARN, "podman info", str(exc).splitlines()[0] if str(exc) else "unavailable")

    return results


def summarize(results):
    counts = {}
    for status, _, _ in results:
        counts[status] = counts.get(status, 0) + 1
    return counts
