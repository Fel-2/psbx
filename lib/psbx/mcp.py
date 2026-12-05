import json
import os
import shlex
import socket
import subprocess
import sys
import threading

from .util import MCP_FILE, die, read_toml, sandbox_dir, warn

DEFAULT_PORT = 9101


def server_defs():
    data = read_toml(MCP_FILE) if MCP_FILE.exists() else {}
    servers = data.get("servers") or {}
    out = {}
    if isinstance(servers, dict):
        for name, spec in servers.items():
            if isinstance(spec, dict):
                out[name] = spec
        return out
    for spec in servers:
        if isinstance(spec, dict) and spec.get("name"):
            out[spec["name"]] = spec
    return out


def server_command(spec):
    command = spec.get("command")
    if not command:
        die("mcp server has no command")
    args = spec.get("args") or []
    if isinstance(args, str):
        args = shlex.split(args)
    return [command, *args]


def base_port(server_name):
    total = 0
    for ch in server_name:
        total = (total * 31 + ord(ch)) % 1000
    return DEFAULT_PORT + total


def enabled_for(sandbox_name):
    path = sandbox_dir(sandbox_name) / "mcp.json"
    if not path.is_file():
        return []
    try:
        data = json.loads(path.read_text())
    except json.JSONDecodeError:
        return []
    return list(data.get("enabled") or [])


def set_enabled(sandbox_name, names):
    path = sandbox_dir(sandbox_name) / "mcp.json"
    path.write_text(json.dumps({"enabled": sorted(set(names))}, indent=2))


def claude_config_path(sandbox_name):
    return sandbox_dir(sandbox_name) / "home" / ".claude.json"


def apply_claude(sandbox_name, names):
    path = claude_config_path(sandbox_name)
    data = {}
    if path.is_file():
        try:
            data = json.loads(path.read_text())
        except json.JSONDecodeError:
            warn(f"{path} is not valid JSON, writing a fresh mcpServers block")
            data = {}
    servers = dict(data.get("mcpServers") or {})
    defs = server_defs()
    for name in names:
        if name not in defs:
            warn(f"mcp server '{name}' is not defined in {MCP_FILE}")
            continue
        port = base_port(name)
        servers[name] = {
            "type": "stdio",
            "command": "socat",
            "args": ["STDIO", f"TCP:127.0.0.1:{port}"],
        }
    for name in list(servers):
        if name in defs and name not in names:
            servers.pop(name, None)
    if servers:
        data["mcpServers"] = servers
    else:
        data.pop("mcpServers", None)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2))
    return path


def snippet(name):
    port = base_port(name)
    return (
        f'"{name}": {{\n'
        f'  "type": "stdio",\n'
        f'  "command": "socat",\n'
        f'  "args": ["STDIO", "TCP:127.0.0.1:{port}"]\n'
        f"}}"
    )


def _spawn(spec):
    env = os.environ.copy()
    for key, value in (spec.get("env") or {}).items():
        env[str(key)] = str(value)
    for secret in spec.get("secrets") or []:
        podman_secret = _secret_value(secret)
        if podman_secret is not None:
            env[secret] = podman_secret
    return subprocess.Popen(
        server_command(spec),
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        env=env,
        bufsize=0,
    )


def _secret_value(name):
    try:
        proc = subprocess.run(
            ["podman", "secret", "inspect", "--showsecret", name],
            capture_output=True,
            text=True,
        )
        if proc.returncode != 0:
            return None
        data = json.loads(proc.stdout)
        if isinstance(data, list) and data:
            return data[0].get("SecretData")
        return data.get("SecretData") if isinstance(data, dict) else None
    except (OSError, json.JSONDecodeError):
        return None


def bridge(name, host="127.0.0.1", port=None):
    defs = server_defs()
    if name not in defs:
        die(f"unknown mcp server: {name} (defined in {MCP_FILE})")
    spec = defs[name]
    port = int(port or base_port(name))
    server = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    try:
        server.bind((host, port))
    except OSError as exc:
        die(f"cannot bind mcp bridge on {host}:{port}: {exc}")
    server.listen(8)
    print(f"psbx mcp bridge '{name}' on {host}:{port} (credentials stay on the host)")
    while True:
        try:
            client, _ = server.accept()
        except KeyboardInterrupt:
            break
        threading.Thread(target=_session, args=(client, spec), daemon=True).start()


def _session(client, spec):
    proc = _spawn(spec)
    done = threading.Event()

    def to_server():
        try:
            while True:
                chunk = client.recv(65536)
                if not chunk:
                    break
                proc.stdin.write(chunk)
                proc.stdin.flush()
        except (OSError, ValueError):
            pass
        finally:
            try:
                proc.stdin.close()
            except (OSError, ValueError):
                pass
            done.set()

    def from_server():
        fd = proc.stdout.fileno()
        try:
            while True:
                chunk = os.read(fd, 65536)
                if not chunk:
                    break
                client.sendall(chunk)
        except (OSError, ValueError):
            pass
        finally:
            done.set()

    threading.Thread(target=to_server, daemon=True).start()
    threading.Thread(target=from_server, daemon=True).start()
    done.wait()
    try:
        client.close()
    except OSError:
        pass
    if proc.poll() is None:
        proc.terminate()


def write_example_config():
    MCP_FILE.parent.mkdir(parents=True, exist_ok=True)
    if MCP_FILE.exists():
        return MCP_FILE
    MCP_FILE.write_text(
        "# psbx mcp servers. Commands run on the HOST, credentials never enter the sandbox.\n"
        "# Enable per sandbox with: psbx mcp enable <server> --sandbox <name>\n"
        "# Then start the bridge:  psbx mcp serve <server>\n"
        "\n"
        "[servers.github]\n"
        "command = \"npx\"\n"
        "args = [\"-y\", \"@modelcontextprotocol/server-github\"]\n"
        "# env = { GITHUB_PERSONAL_ACCESS_TOKEN = \"...\" }\n"
        "# secrets = [\"GITHUB_PERSONAL_ACCESS_TOKEN\"]\n"
    )
    return MCP_FILE
