from pathlib import Path

from .util import CONFIG_FILE, die, read_toml, warn

DEFAULTS = {
    "defaults": {
        "agent": "claude",
        "cpus": 0,
        "ram_mib": 2048,
    },
    "runtime": {
        "name": "krun",
        "kvm_device": "/dev/kvm",
        "dns_use_tcp": True,
        "userns": "keep-id",
        "cgroups": "disabled",
    },
    "sandbox": {
        "hostname_suffix": "sbx",
        "guest_home": "/home/agent",
    },
    "mounts": {},
    "network": {
        "proxy": False,
        "allow": [],
        "proxy_port": 8899,
    },
    "env": {
        "passthrough": ["EDITOR", "TZ", "TERM", "LANG"],
    },
}


def _merge(base, overlay):
    out = dict(base)
    for key, value in (overlay or {}).items():
        if isinstance(value, dict) and isinstance(out.get(key), dict):
            out[key] = _merge(out[key], value)
        else:
            out[key] = value
    return out


def load():
    if not CONFIG_FILE.exists():
        return {k: dict(v) if isinstance(v, dict) else v for k, v in DEFAULTS.items()}
    try:
        data = read_toml(CONFIG_FILE)
    except Exception as exc:
        die(f"cannot parse {CONFIG_FILE}: {exc}")
    return _merge({k: dict(v) if isinstance(v, dict) else v for k, v in DEFAULTS.items()}, data)


def default_cpus():
    from .util import cpu_count

    return max(1, min(4, cpu_count() // 2))


def resolve_cpus(cfg, requested=None):
    if requested:
        return int(requested)
    configured = int((cfg.get("defaults") or {}).get("cpus") or 0)
    if configured > 0:
        return configured
    return default_cpus()
