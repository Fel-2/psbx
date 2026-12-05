import hashlib
import json
import shutil
from pathlib import Path

from .util import BUILD_DIR, die, warn

REPO_ROOT = Path(__file__).resolve().parents[2]
IMAGE_DIR = REPO_ROOT / "images"

BASE_TAG = "localhost/psbx-base:1"
BASE_IMAGE = "docker.io/library/node:22-bookworm-slim"

BASE_CONTAINERFILE = """FROM {base}

ARG DEBIAN_FRONTEND=noninteractive
ENV LANG=C.UTF-8 \\
    SHELL=/bin/bash \\
    npm_config_update_notifier=false \\
    npm_config_fund=false \\
    npm_config_audit=false

RUN apt-get update \\
 && apt-get install -y --no-install-recommends \\
      bash ca-certificates curl wget git openssh-client openssh-server less nano \\
      ripgrep jq python3 python3-venv xz-utils unzip tar \\
      build-essential pkg-config \\
      sudo podman uidmap passt socat procps iproute2 nftables \\
 && rm -rf /var/lib/apt/lists/*

RUN groupmod -n agent node \\
 && usermod -l agent -d /home/agent -m node \\
 && echo 'agent:psbx-password-auth-disabled' | chpasswd \\
 && printf 'agent:100000:65536\\n' > /etc/subuid \\
 && printf 'agent:100000:65536\\n' > /etc/subgid \\
 && printf 'agent ALL=(ALL) NOPASSWD:ALL\\n' > /etc/sudoers.d/agent \\
 && chmod 0440 /etc/sudoers.d/agent \\
 && mkdir -p /home/agent/workspace /home/agent/.config/containers /home/agent/.ssh /run/sshd \\
 && chmod 0700 /home/agent/.ssh \\
 && printf '[storage]\\ndriver = "vfs"\\n' > /home/agent/.config/containers/storage.conf \\
 && chown -R 1000:1000 /home/agent

COPY entrypoint.sh /usr/local/bin/psbx-entrypoint
RUN chmod 0755 /usr/local/bin/psbx-entrypoint

USER root
WORKDIR /home/agent
ENV HOME=/home/agent
ENTRYPOINT ["/usr/local/bin/psbx-entrypoint"]
CMD ["bash", "-l"]
"""


def _write(path, text, mode=0o644):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(mode)
    return path


def _context_dir():
    d = BUILD_DIR / "base"
    d.mkdir(parents=True, exist_ok=True)
    return d


def _entrypoint_source():
    for candidate in (IMAGE_DIR / "entrypoint.sh", REPO_ROOT / "images" / "entrypoint.sh"):
        if candidate.is_file():
            return candidate
    die(f"missing image asset: {IMAGE_DIR / 'entrypoint.sh'}")


def ensure_base(podman, force=False, quiet=False):
    if not force and podman.image_exists(BASE_TAG):
        return BASE_TAG
    ctx = _context_dir()
    _write(ctx / "Containerfile", BASE_CONTAINERFILE.format(base=BASE_IMAGE))
    shutil.copy2(_entrypoint_source(), ctx / "entrypoint.sh")
    (ctx / "entrypoint.sh").chmod(0o755)
    if not quiet:
        print(f"psbx: building base image {BASE_TAG} (one-off, ~2 min)")
    podman.build(BASE_TAG, ctx, ctx / "Containerfile")
    return BASE_TAG


def agent_tag(agent_name):
    return f"localhost/psbx-agent-{agent_name}:1"


def ensure_agent(podman, agent, force=False, quiet=False):
    tag = agent_tag(agent.name)
    if not force and podman.image_exists(tag):
        return tag
    ensure_base(podman, force=force, quiet=quiet)
    ctx = BUILD_DIR / f"agent-{agent.name}"
    ctx.mkdir(parents=True, exist_ok=True)
    lines = [f"FROM {BASE_TAG}", "USER root"]
    for step in agent.install:
        lines.append(f"RUN {step}")
    lines.append("USER agent")
    lines.append(f'CMD {json.dumps(agent.command)}')
    _write(ctx / "Containerfile", "\n".join(lines) + "\n")
    if not quiet:
        print(f"psbx: building agent image {tag} (one-off)")
    podman.build(tag, ctx, ctx / "Containerfile")
    return tag


def kit_tag(agent, kit):
    payload = {
        "agent": agent.name,
        "packages": sorted(kit.packages),
        "image": kit.image,
        "env": kit.env,
    }
    digest = hashlib.sha256(json.dumps(payload, sort_keys=True).encode()).hexdigest()[:12]
    return f"localhost/psbx-kit-{agent.name}-{digest}:1"


def ensure_kit_image(podman, agent, kit, force=False, quiet=False):
    if not kit.packages and not kit.image:
        return ensure_agent(podman, agent, force=force, quiet=quiet)
    tag = kit_tag(agent, kit)
    if not force and podman.image_exists(tag):
        return tag
    if kit.image and not kit.packages and kit.agent is None:
        podman.pull(kit.image)
        return kit.image
    parent = ensure_agent(podman, agent, quiet=quiet) if not kit.image else kit.image
    if kit.image and not podman.image_exists(kit.image):
        podman.pull(kit.image)
    ctx = BUILD_DIR / f"kit-{tag.split(':')[0].split('/')[-1]}"
    ctx.mkdir(parents=True, exist_ok=True)
    lines = [f"FROM {parent}", "USER root"]
    if kit.packages:
        pkgs = " ".join(kit.packages)
        lines.append(
            "RUN apt-get update && apt-get install -y --no-install-recommends "
            f"{pkgs} && rm -rf /var/lib/apt/lists/*"
        )
    if kit.image and agent.install:
        for step in agent.install:
            lines.append(f"RUN {step}")
    lines += ["USER agent", f'CMD {json.dumps(agent.command)}']
    _write(ctx / "Containerfile", "\n".join(lines) + "\n")
    if not quiet:
        print(f"psbx: building kit image {tag}")
    podman.build(tag, ctx, ctx / "Containerfile")
    return tag


def local_images(podman):
    data = podman.call_json(["images", "--format", "json"]) or []
    out = []
    for item in data:
        names = item.get("Names") or []
        if isinstance(names, str):
            names = [names]
        for n in names:
            if n.startswith("localhost/psbx-"):
                out.append(n)
    return sorted(set(out))
