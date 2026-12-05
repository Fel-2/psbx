from pathlib import Path

from .util import HOME, CONFIG_HOME, die, read_structured, warn

KIT_SUFFIXES = (".toml", ".yaml", ".yml", ".json")


class Kit:
    def __init__(self, data, source=None):
        self.data = data or {}
        self.source = source
        self.name = self.data.get("name") or (Path(source).stem if source else "kit")

    def get(self, key, default=None):
        return self.data.get(key, default)

    @property
    def image(self):
        return self.data.get("image")

    @property
    def agent(self):
        return self.data.get("agent")

    @property
    def packages(self):
        return list(self.data.get("packages") or [])

    @property
    def env(self):
        return dict(self.data.get("env") or {})

    @property
    def mounts(self):
        return dict(self.data.get("mounts") or {})

    @property
    def resources(self):
        return dict(self.data.get("resources") or {})

    @property
    def workspace(self):
        return dict(self.data.get("workspace") or {})

    @property
    def network(self):
        return dict(self.data.get("network") or {})

    @property
    def mcp(self):
        return dict(self.data.get("mcp") or {})

    @property
    def mixins(self):
        raw = self.data.get("mixin") or self.data.get("mixins") or []
        if isinstance(raw, str):
            return [raw]
        return list(raw)

    def to_dict(self):
        return dict(self.data)


def search_paths():
    paths = [Path.cwd() / ".psbx" / "kits", CONFIG_HOME / "kits"]
    repo = Path(__file__).resolve().parents[2] / "kits"
    paths.append(repo)
    return paths


def resolve_kit_name(name):
    candidate = Path(name).expanduser()
    if candidate.is_file():
        return candidate
    if candidate.with_suffix(candidate.suffix).is_file():
        return candidate
    for base in search_paths():
        for suffix in KIT_SUFFIXES:
            probe = base / f"{name}{suffix}"
            if probe.is_file():
                return probe
        probe = base / name
        if probe.is_file():
            return probe
    return None


def list_kits():
    found = {}
    for base in search_paths():
        if not base.is_dir():
            continue
        for entry in sorted(base.iterdir()):
            if not entry.is_file() or entry.suffix.lower() not in KIT_SUFFIXES:
                continue
            try:
                data = read_structured(entry)
            except Exception:
                continue
            kit = Kit(data, entry)
            found.setdefault(kit.name, kit)
    return found


def load_kit(name, seen=None):
    seen = seen or set()
    path = resolve_kit_name(name)
    if path is None:
        die(f"unknown kit: {name} (searched {', '.join(str(p) for p in search_paths())})")
    if str(path) in seen:
        die(f"kit cycle detected at {path}")
    seen.add(str(path))
    kit = Kit(read_structured(path), path)
    merged = {}
    for mixin in kit.mixins:
        base = load_kit(mixin, seen)
        merged = merge(merged, base.to_dict())
    data = merge(merged, kit.to_dict())
    data.pop("mixin", None)
    data.pop("mixins", None)
    return Kit(data, path)


def merge(base, overlay):
    out = dict(base or {})
    for key, value in (overlay or {}).items():
        if key in ("packages", "mixin", "mixins"):
            existing = out.get(key) or []
            if isinstance(existing, str):
                existing = [existing]
            if isinstance(value, str):
                value = [value]
            out[key] = list(dict.fromkeys([*existing, *value]))
        elif key == "env" and isinstance(value, dict):
            merged = dict(out.get("env") or {})
            merged.update(value)
            out["env"] = merged
        elif key == "mounts" and isinstance(value, dict):
            merged = dict(out.get("mounts") or {})
            merged.update(value)
            out["mounts"] = merged
        elif key == "network" and isinstance(value, dict):
            merged = dict(out.get("network") or {})
            allow = [*(merged.get("allow") or [])]
            allow += [c for c in (value.get("allow") or []) if c not in allow]
            merged.update(value)
            if allow:
                merged["allow"] = allow
            out["network"] = merged
        elif key == "resources" and isinstance(value, dict):
            merged = dict(out.get("resources") or {})
            merged.update(value)
            out["resources"] = merged
        elif key == "workspace" and isinstance(value, dict):
            merged = dict(out.get("workspace") or {})
            merged.update(value)
            out["workspace"] = merged
        elif key == "mcp" and isinstance(value, dict):
            merged = dict(out.get("mcp") or {})
            names = [*(merged.get("enable") or [])]
            names += [n for n in (value.get("enable") or []) if n not in names]
            merged.update(value)
            if names:
                merged["enable"] = names
            out["mcp"] = merged
        else:
            out[key] = value
    return out


def scaffold(name):
    return f"""name = "{name}"
description = "describe what this kit gives the agent"

# image = "docker.io/library/node:22-bookworm-slim"
# agent = "claude"
# packages = ["postgresql-client", "redis-tools"]

[resources]
cpus = 2
ram_mib = 2048

[workspace]
path = "same"

[env]
# NODE_ENV = "development"

[mounts]
# "~/.gitconfig" = "/home/agent/.gitconfig:ro"

[network]
allow = ["github.com", "registry.npmjs.org", "api.anthropic.com"]

[mcp]
enable = []
"""
