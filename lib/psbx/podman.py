import json
import os

from .util import die, run, run_json, run_stream, warn

LABEL_MARK = "psbx.sandbox"


class Podman:
    def __init__(self, binary=None):
        self.bin = binary or os.environ.get("PSBX_PODMAN") or "podman"

    def _argv(self, args):
        return [self.bin, *[str(a) for a in args]]

    def call(self, args, **kw):
        return run(self._argv(args), **kw)

    def call_json(self, args, **kw):
        return run_json(self._argv(args), **kw)

    def stream(self, args, **kw):
        return run_stream(self._argv(args), **kw)

    def version(self):
        try:
            return run(self._argv(["--version"]), check=False).stdout.strip()
        except FileNotFoundError:
            return ""

    def runtime_available(self, name):
        res = run(self._argv(["info", "--format", "{{json .Host.OCIRuntime}}"]), check=False)
        if not res.ok:
            res = run(self._argv(["info", "--format", "{{json .Host.OCIRuntimes}}"]), check=False)
        if not res.ok:
            return False
        return name in (res.stdout or "")

    def containers(self, running_only=False):
        args = ["ps", "--filter", f"label={LABEL_MARK}", "--format", "json"]
        if not running_only:
            args.insert(1, "-a")
        try:
            data = self.call_json(args)
        except Exception:
            return []
        return data or []

    def exists(self, name):
        res = self.call(["container", "exists", name], check=False)
        return res.ok

    def inspect(self, name, size=False):
        args = ["inspect"]
        if size:
            args.append("--size")
        args.append(name)
        data = self.call_json(args)
        if isinstance(data, list):
            return data[0] if data else {}
        return data or {}

    def state(self, name):
        try:
            info = self.inspect(name)
        except Exception:
            return "absent"
        return (info.get("State") or {}).get("Status", "unknown")
    def create(self, args):
        self.call(["create", *args])

    def start_attached(self, name):
        self.stream(["start", "-ai", name])

    def start(self, name):
        self.stream(["start", name])

    def stop(self, name, timeout=10):
        self.call(["stop", "-t", str(timeout), name], check=False)

    def rm(self, name, force=True):
        args = ["rm"]
        if force:
            args.append("-f")
        args.append(name)
        self.call(args, check=False)

    def exec_interactive(self, name, cmd, env=None, workdir=None):
        args = ["exec", "-it"]
        if workdir:
            args += ["-w", workdir]
        for k, v in (env or {}).items():
            args += ["-e", f"{k}={v}"]
        args += [name, *cmd]
        self.stream(args)

    def exec_capture(self, name, cmd, env=None, workdir=None):
        args = ["exec"]
        if workdir:
            args += ["-w", workdir]
        for k, v in (env or {}).items():
            args += ["-e", f"{k}={v}"]
        args += [name, *cmd]
        return self.call(args, check=False)

    def cp(self, src, dst):
        self.call(["cp", src, dst])

    def image_exists(self, tag):
        res = self.call(["image", "exists", tag], check=False)
        return res.ok

    def image_id(self, tag):
        res = self.call(["image", "inspect", "--format", "{{.Id}}", tag], check=False)
        return (res.stdout or "").strip() if res.ok else ""

    def build(self, tag, context, containerfile=None):
        args = ["build", "-t", tag]
        if containerfile:
            args += ["-f", containerfile]
        args.append(context)
        self.stream(args)

    def pull(self, image):
        self.stream(["pull", image])

    def images_with_prefix(self, prefix):
        data = self.call_json(["images", "--format", "json"]) or []
        return [i for i in data if str(i.get("Names") or "").find(prefix) >= 0]

    def secret_exists(self, name):
        res = self.call(["secret", "inspect", name], check=False)
        return res.ok

    def secret_list(self):
        res = self.call(["secret", "ls", "--format", "json"], check=False)
        if not res.ok:
            return []
        try:
            return json.loads(res.stdout or "[]")
        except json.JSONDecodeError:
            return []

    def secret_create(self, name, value):
        import subprocess

        proc = subprocess.run(
            self._argv(["secret", "create", name, "-"]),
            input=value,
            text=True,
            capture_output=True,
        )
        if proc.returncode != 0:
            die(f"secret create failed: {(proc.stderr or '').strip()}")

    def secret_rm(self, name):
        self.call(["secret", "rm", name], check=False)

    def info(self):
        return self.call_json(["info", "--format", "json"])


def label(name, value):
    return ["--label", f"{name}={value}"]
