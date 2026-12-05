import socket
import threading
import time
from urllib.parse import urlsplit

from .util import die, STATE_HOME, warn

MAX_HEAD = 64 * 1024


def host_allowed(host, allow):
    host = (host or "").strip("[]").lower()
    for entry in allow:
        rule = str(entry).strip().lower()
        if not rule:
            continue
        if rule.startswith("*."):
            suffix = rule[1:]
            if host.endswith(suffix) or host == rule[2:]:
                return True
        elif rule.startswith("."):
            if host.endswith(rule) or host == rule[1:]:
                return True
        elif host == rule:
            return True
    return False


class Proxy:
    def __init__(self, allow, port=8899, host="127.0.0.1"):
        self.allow = list(allow)
        self.port = port
        self.host = host
        self.sock = None
        self.thread = None
        self.running = False
        self.log = STATE_HOME / "proxy.log"

    def log_line(self, text):
        try:
            self.log.parent.mkdir(parents=True, exist_ok=True)
            with self.log.open("a") as fh:
                fh.write(f"{time.strftime('%H:%M:%S')} {text}\n")
        except OSError:
            pass

    def bind(self):
        sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        try:
            sock.bind((self.host, self.port))
        except OSError as exc:
            die(f"cannot bind proxy on {self.host}:{self.port}: {exc}")
        sock.listen(64)
        self.sock = sock
        return sock

    def start_background(self):
        self.bind()
        self.running = True
        self.thread = threading.Thread(target=self._serve, daemon=True)
        self.thread.start()
        return self

    def serve_forever(self):
        self.bind()
        self.running = True
        print(f"psbx proxy listening on http://{self.host}:{self.port} allow={','.join(self.allow) or 'none'}")
        print(f"psbx proxy log: {self.log}")
        try:
            self._serve()
        except KeyboardInterrupt:
            pass
        finally:
            self.close()

    def _serve(self):
        while self.running:
            try:
                client, _ = self.sock.accept()
            except OSError:
                break
            threading.Thread(target=self._handle, args=(client,), daemon=True).start()

    def close(self):
        self.running = False
        if self.sock is not None:
            try:
                self.sock.close()
            except OSError:
                pass

    def _read_head(self, client):
        data = b""
        while b"\r\n\r\n" not in data and len(data) < MAX_HEAD:
            chunk = client.recv(4096)
            if not chunk:
                return None
            data += chunk
        return data

    def _handle(self, client):
        try:
            head = self._read_head(client)
            if not head:
                client.close()
                return
            head_text = head.decode("latin-1")
            lines = head_text.split("\r\n")
            parts = lines[0].split()
            if len(parts) < 3:
                self._deny(client, 400, "bad request")
                return
            method, target, _version = parts[0], parts[1], parts[2]
            if method.upper() == "CONNECT":
                host, _, port = target.rpartition(":")
                port = port or "443"
                self._connect(client, host or target, int(port))
                return
            split = urlsplit(target)
            if not split.hostname:
                self._deny(client, 400, "absolute URL required")
                return
            self._forward_http(client, head, method, split, lines)
        except Exception as exc:
            self.log_line(f"error: {exc}")
            try:
                client.close()
            except OSError:
                pass

    def _deny(self, client, code, reason, host=""):
        self.log_line(f"DENY {host or '-'} {reason}")
        body = f"psbx: blocked by sandbox network policy ({reason})\n".encode()
        client.sendall(
            b"HTTP/1.1 " + str(code).encode() + b" " + reason.encode() + b"\r\n"
            b"Content-Type: text/plain\r\n"
            b"Connection: close\r\n"
            b"Content-Length: " + str(len(body)).encode() + b"\r\n\r\n" + body
        )
        client.close()

    def _connect(self, client, host, port):
        if not host_allowed(host, self.allow):
            self._deny(client, 403, "not allowlisted", host)
            return
        try:
            upstream = socket.create_connection((host, port), timeout=15)
        except OSError as exc:
            self.log_line(f"FAIL {host}:{port} {exc}")
            client.sendall(b"HTTP/1.1 502 Bad Gateway\r\n\r\n")
            client.close()
            return
        self.log_line(f"CONNECT {host}:{port}")
        client.sendall(b"HTTP/1.1 200 Connection established\r\n\r\n")
        self._pump(client, upstream)

    def _forward_http(self, client, head, method, split, lines):
        host = split.hostname
        port = split.port or (443 if split.scheme == "https" else 80)
        if not host_allowed(host, self.allow):
            self._deny(client, 403, "not allowlisted", host)
            return
        path = split.path or "/"
        if split.query:
            path += "?" + split.query
        rest = [line for line in lines[1:] if line]
        out = [f"{method} {path} HTTP/1.1", *rest]
        request = ("\r\n".join(out) + "\r\n\r\n").encode("latin-1")
        try:
            upstream = socket.create_connection((host, port), timeout=15)
            upstream.sendall(request)
            leftover = head.split(b"\r\n\r\n", 1)
            if len(leftover) > 1 and leftover[1]:
                upstream.sendall(leftover[1])
        except OSError as exc:
            self.log_line(f"FAIL {host}:{port} {exc}")
            client.sendall(b"HTTP/1.1 502 Bad Gateway\r\n\r\n")
            client.close()
            return
        self.log_line(f"{method} {host}:{port}{path}")
        self._pump(client, upstream)

    def _pump(self, client, upstream):
        client.settimeout(None)
        upstream.settimeout(None)
        done = threading.Event()

        def relay(src, dst, half):
            try:
                while True:
                    chunk = src.recv(65536)
                    if not chunk:
                        break
                    dst.sendall(chunk)
            except OSError:
                pass
            finally:
                try:
                    if half:
                        dst.shutdown(socket.SHUT_WR)
                except OSError:
                    pass
                done.set()

        a = threading.Thread(target=relay, args=(client, upstream, True), daemon=True)
        b = threading.Thread(target=relay, args=(upstream, client, True), daemon=True)
        a.start()
        b.start()
        done.wait(timeout=600)
        for sock in (client, upstream):
            try:
                sock.close()
            except OSError:
                pass


def load_allow(cfg, extra=None):
    allow = list(((cfg.get("network") or {}).get("allow") or []))
    for entry in extra or []:
        if entry not in allow:
            allow.append(entry)
    return allow
