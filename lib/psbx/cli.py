import argparse
import getpass
import json
import os
import sys
from pathlib import Path

from . import config as cfgmod
from . import doctor, images, kits, mcp, net, sandbox
from .agents import agent_names, get_agent
from .podman import Podman
from .spec import build_spec, seed_agent_config, workspace_default_name
from .util import (
    CONFIG_FILE,
    MCP_FILE,
    PsbxError,
    die,
    ensure_dirs,
    human_bytes,
    mem_available_mib,
    warn,
)

VERSION = "0.1.0"


def build_parser():
    p = argparse.ArgumentParser(
        prog="psbx",
        description="MicroVM-isolated agent sandboxes on podman + krun.",
        epilog="Run 'psbx help' for the command list, or 'psbx doctor' to check the host.",
    )
    p.add_argument("--version", action="version", version=f"psbx {VERSION}")
    sub = p.add_subparsers(dest="command")

    def add_run_opts(sp, with_path=True):
        sp.add_argument("-n", "--name", help="sandbox name (default: workspace basename)")
        sp.add_argument("-k", "--kit", action="append", default=[], help="kit name or path (repeatable)")
        sp.add_argument("--agent", help=f"agent to run: {', '.join(agent_names())}")
        sp.add_argument("--cpus", type=int, help="vCPUs for the microVM")
        sp.add_argument("--ram", type=int, dest="ram_mib", help="guest RAM in MiB")
        sp.add_argument("-e", "--env", action="append", default=[], metavar="K=V", help="extra env var")
        sp.add_argument("--no-workspace", action="store_true", help="do not mount a host directory")
        sp.add_argument("--proxy", action="store_true", help="route egress through the policy proxy")
        sp.add_argument("--allow", action="append", default=[], help="extra allowlisted host for the proxy")
        sp.add_argument("-q", "--quiet", action="store_true")

    sp = sub.add_parser("run", help="create if needed and start an agent")
    sp.add_argument("target", nargs="?", help="agent name or workspace path")
    sp.add_argument("path", nargs="?", help="workspace path")
    add_run_opts(sp)
    sp.set_defaults(func=cmd_run)

    sp = sub.add_parser("create", help="create a sandbox without starting it")
    sp.add_argument("target", nargs="?")
    sp.add_argument("path", nargs="?")
    add_run_opts(sp)
    sp.add_argument("-f", "--force", action="store_true", help="recreate if it exists")
    sp.set_defaults(func=cmd_create)

    sp = sub.add_parser("ls", aliases=["ps"], help="list sandboxes")
    sp.add_argument("-q", "--quiet", action="store_true", help="names only")
    sp.add_argument("--json", action="store_true")
    sp.set_defaults(func=cmd_ls)

    sp = sub.add_parser("exec", help="run a command inside a running sandbox")
    sp.add_argument("name")
    sp.set_defaults(func=cmd_exec)

    sp = sub.add_parser("shell", help="open a shell in a sandbox")
    sp.add_argument("name", nargs="?")
    sp.set_defaults(func=cmd_shell)

    sp = sub.add_parser("cp", help="copy files between host and sandbox")
    sp.add_argument("src")
    sp.add_argument("dst")
    sp.set_defaults(func=cmd_cp)

    for verb, helptext, fn in (
        ("stop", "stop sandboxes without removing them", cmd_stop),
        ("start", "start stopped sandboxes", cmd_start),
        ("rm", "delete sandboxes and their contents", cmd_rm),
    ):
        sp = sub.add_parser(verb, help=helptext)
        sp.add_argument("names", nargs="+")
        sp.set_defaults(func=fn)

    sp = sub.add_parser("prune", help="remove every stopped sandbox")
    sp.add_argument("-n", "--dry-run", action="store_true")
    sp.set_defaults(func=cmd_prune)

    sp = sub.add_parser("inspect", help="show how a sandbox is configured")
    sp.add_argument("name")
    sp.add_argument("--json", action="store_true")
    sp.set_defaults(func=cmd_inspect)

    sp = sub.add_parser("logs", help="show agent console output")
    sp.add_argument("name")
    sp.add_argument("-n", "--lines", type=int, default=60)
    sp.set_defaults(func=cmd_logs)

    sp = sub.add_parser("login", help="refresh a sandbox's agent credentials from the host")
    sp.add_argument("name")
    sp.add_argument("--agent", help="override agent whose credentials to copy")
    sp.set_defaults(func=cmd_login)

    sp = sub.add_parser("df", help="show disk used by sandboxes")
    sp.set_defaults(func=cmd_df)

    sp = sub.add_parser("doctor", help="check host readiness for microVM sandboxes")
    sp.add_argument("--json", action="store_true")
    sp.set_defaults(func=cmd_doctor)

    sp = sub.add_parser("images", help="manage psbx images")
    isub = sp.add_subparsers(dest="images_cmd")
    b = isub.add_parser("build", help="build base and agent images")
    b.add_argument("-f", "--force", action="store_true")
    b.add_argument("agent", nargs="?")
    b.set_defaults(func=cmd_images_build)
    ls = isub.add_parser("ls", help="list psbx images")
    ls.set_defaults(func=cmd_images_ls)
    sp.set_defaults(func=lambda a: sp.print_help())

    sp = sub.add_parser("kit", help="manage kits")
    ksub = sp.add_subparsers(dest="kit_cmd")
    k = ksub.add_parser("ls")
    k.set_defaults(func=cmd_kit_ls)
    k = ksub.add_parser("show")
    k.add_argument("name")
    k.set_defaults(func=cmd_kit_show)
    k = ksub.add_parser("new")
    k.add_argument("name")
    k.set_defaults(func=cmd_kit_new)
    k = ksub.add_parser("path")
    k.set_defaults(func=cmd_kit_path)
    sp.set_defaults(func=lambda a: sp.print_help())

    sp = sub.add_parser("secret", help="manage secrets handed to sandboxes")
    ssub = sp.add_subparsers(dest="secret_cmd")
    s = ssub.add_parser("set")
    s.add_argument("name")
    s.add_argument("--stdin", action="store_true")
    s.set_defaults(func=cmd_secret_set)
    s = ssub.add_parser("ls")
    s.set_defaults(func=cmd_secret_ls)
    s = ssub.add_parser("rm")
    s.add_argument("name")
    s.set_defaults(func=cmd_secret_rm)
    sp.set_defaults(func=lambda a: sp.print_help())

    sp = sub.add_parser("mcp", help="scope MCP servers to sandboxes")
    msub = sp.add_subparsers(dest="mcp_cmd")
    m = msub.add_parser("ls")
    m.add_argument("--sandbox")
    m.set_defaults(func=cmd_mcp_ls)
    m = msub.add_parser("init", help="write an example mcp.toml")
    m.set_defaults(func=cmd_mcp_init)
    m = msub.add_parser("enable")
    m.add_argument("servers", nargs="+")
    m.add_argument("--sandbox", required=True)
    m.set_defaults(func=cmd_mcp_enable)
    m = msub.add_parser("disable")
    m.add_argument("servers", nargs="+")
    m.add_argument("--sandbox", required=True)
    m.set_defaults(func=cmd_mcp_disable)
    m = msub.add_parser("serve", help="run the host-side bridge for a server")
    m.add_argument("server")
    m.add_argument("--port", type=int)
    m.set_defaults(func=cmd_mcp_serve)
    m = msub.add_parser("snippet", help="print the config block for an agent")
    m.add_argument("server")
    m.set_defaults(func=cmd_mcp_snippet)
    sp.set_defaults(func=lambda a: sp.print_help())

    sp = sub.add_parser("proxy", help="run the egress allowlist proxy")
    sp.add_argument("--port", type=int, default=8899)
    sp.add_argument("--allow", action="append", default=[])
    sp.set_defaults(func=cmd_proxy)

    sp = sub.add_parser("config", help="show resolved configuration")
    sp.set_defaults(func=cmd_config)

    sp = sub.add_parser("help", help="show this help")
    sp.set_defaults(func=lambda a: build_parser().print_help() or 0)

    return p


def _podman():
    podman = Podman()
    if not podman.version():
        die("podman not found — install it first (pacman -S podman)")
    return podman


def _resolve_targets(args):
    target = getattr(args, "target", None)
    path = getattr(args, "path", None)
    agent = getattr(args, "agent", None)
    workspace = None
    if target and not agent and get_agent(target):
        agent = target
        workspace = path
    elif target:
        workspace = target if path is None else path
    else:
        workspace = path
    if getattr(args, "no_workspace", False):
        workspace = None
    elif workspace is None:
        workspace = os.getcwd()
    if workspace and not get_agent(agent or ""):
        pass
    return agent, workspace


def _load_kits(args):
    loaded = []
    for name in getattr(args, "kit", []) or []:
        loaded.append(kits.load_kit(name))
    return loaded


def _env_pairs(args):
    out = {}
    for item in getattr(args, "env", []) or []:
        if "=" not in item:
            die(f"--env expects K=V, got: {item}")
        key, _, value = item.partition("=")
        out[key] = value
    return out


def _make_spec(args):
    cfg = cfgmod.load()
    agent_name, workspace = _resolve_targets(args)
    loaded_kits = _load_kits(args)
    name = getattr(args, "name", None)
    if not name:
        name = workspace_default_name(workspace, agent_name or (cfg.get("defaults") or {}).get("agent"))
    overrides = {
        "name": name,
        "agent": agent_name,
        "cpus": getattr(args, "cpus", None),
        "ram_mib": getattr(args, "ram_mib", None),
        "env": _env_pairs(args),
    }
    spec = build_spec(name, agent_name, workspace, kits=loaded_kits, cfg=cfg, overrides=overrides)
    return spec, cfg


def _start_proxy(cfg, extra_allow):
    allow = net.load_allow(cfg, extra_allow)
    port = int((cfg.get("network") or {}).get("proxy_port") or 8899)
    proxy = net.Proxy(allow, port=port)
    proxy.start_background()
    return f"http://127.0.0.1:{port}"


def _warn_memory(spec):
    avail = mem_available_mib()
    if avail and avail < spec.ram_annotation() + 512:
        warn(
            f"only {avail} MiB free, sandbox wants {spec.ram_annotation()} MiB — "
            "lower it with --ram or close something"
        )


def cmd_run(args):
    ensure_dirs()
    podman = _podman()
    spec, cfg = _make_spec(args)
    _warn_memory(spec)
    if args.proxy:
        spec.proxy = _start_proxy(cfg, args.allow)
    passthrough = list(getattr(args, "passthrough", []) or [])
    if passthrough:
        spec.command = passthrough
    row = sandbox.find(podman, spec.name)
    if row is None:
        sandbox.create(podman, spec, quiet=args.quiet)
        _apply_kit_mcp(spec)
    sandbox.run(podman, spec, quiet=args.quiet)
    return 0


def _apply_kit_mcp(spec):
    names = []
    for kit in spec.kits:
        names += list((kit.mcp or {}).get("enable") or [])
    names += mcp.enabled_for(spec.name)
    if names:
        mcp.set_enabled(spec.name, names)
        mcp.apply_claude(spec.name, sorted(set(names)))
        print(f"psbx: mcp enabled for {spec.name}: {', '.join(sorted(set(names)))}")
        print("psbx: start the bridges with: " + " && ".join(f"psbx mcp serve {n}" for n in sorted(set(names))))


def cmd_create(args):
    ensure_dirs()
    podman = _podman()
    spec, _cfg = _make_spec(args)
    _warn_memory(spec)
    sandbox.create(podman, spec, force=args.force, quiet=args.quiet)
    _apply_kit_mcp(spec)
    print(f"psbx: created {spec.name} ({spec.agent.name}, {spec.cpu_annotation()} vCPU, {spec.ram_annotation()} MiB)")
    return 0


def cmd_ls(args):
    podman = _podman()
    rows = sandbox.list_sandboxes(podman)
    if args.json:
        print(json.dumps(rows, indent=2))
        return 0
    if not rows:
        print("no sandboxes. psbx run claude")
        return 0
    if args.quiet:
        for row in rows:
            print(row["name"])
        return 0
    head = ("NAME", "AGENT", "STATUS", "CPU", "RAM", "WORKSPACE")
    table = [head]
    for row in rows:
        table.append(
            (
                row["name"],
                row["agent"],
                row["status"],
                row["cpus"] or "-",
                f"{row['ram']}M" if row["ram"] else "-",
                row["workspace"] or "(none)",
            )
        )
    widths = [max(len(str(r[i])) for r in table) for i in range(len(head))]
    for idx, row in enumerate(table):
        line = "  ".join(str(cell).ljust(widths[i]) for i, cell in enumerate(row))
        print(line.rstrip())
        if idx == 0:
            print("  ".join("-" * w for w in widths))
    return 0


def cmd_exec(args):
    podman = _podman()
    command = list(getattr(args, "passthrough", []) or [])
    if not command:
        die("psbx exec NAME -- command")
    return sandbox.exec_in(podman, args.name, command)


def cmd_shell(args):
    podman = _podman()
    name = args.name
    if not name:
        running = [r for r in sandbox.list_sandboxes(podman) if r["status"] == "running"]
        if not running:
            die("no running sandbox — psbx run <agent>")
        name = running[0]["name"]
    return sandbox.exec_in(podman, name, ["bash", "-l"], force_tty=True)


def cmd_cp(args):
    podman = _podman()
    sandbox.copy(podman, args.src, args.dst)
    return 0


def cmd_stop(args):
    podman = _podman()
    for name in args.names:
        sandbox.stop(podman, name)
        print(f"psbx: stopped {name}")
    return 0


def cmd_start(args):
    podman = _podman()
    for name in args.names:
        sandbox.start(podman, name)
        print(f"psbx: started {name}")
    return 0


def cmd_rm(args):
    podman = _podman()
    for name in args.names:
        sandbox.remove(podman, name)
        print(f"psbx: removed {name}")
    return 0


def cmd_prune(args):
    podman = _podman()
    if args.dry_run:
        stopped = [r["name"] for r in sandbox.list_sandboxes(podman) if r["status"] not in ("running", "paused")]
        print("\n".join(stopped) or "nothing to prune")
        return 0
    removed = sandbox.prune(podman)
    if removed:
        print(f"psbx: removed {len(removed)} sandbox(es): {', '.join(removed)}")
    else:
        print("psbx: nothing to prune")
    return 0


def cmd_inspect(args):
    podman = _podman()
    row = sandbox.find(podman, args.name)
    if row is None:
        die(f"no such sandbox: {args.name}")
    meta = sandbox.read_meta(row["name"])
    payload = {"podman": row, "meta": meta, "mcp": mcp.enabled_for(row["name"])}
    if args.json:
        print(json.dumps(payload, indent=2))
        return 0
    print(f"name       {row['name']}")
    print(f"agent      {row['agent']}")
    print(f"status     {row['status']}")
    print(f"workspace  {row['workspace'] or '(none)'}")
    print(f"resources  {row['cpus']} vCPU / {row['ram']} MiB")
    if meta.get("ssh_port"):
        print(f"ssh        ssh -p {meta['ssh_port']} -i {meta['ssh_key']} agent@127.0.0.1")
    print(f"image      {meta.get('image') or '?'}")
    print(f"kits       {row['kits'] or '(none)'}")
    if meta.get("mounts"):
        print("mounts")
        for m in meta["mounts"]:
            print(f"  {m['host']} -> {m['guest']} ({m['mode']})")
    if meta.get("secrets"):
        print(f"secrets    {', '.join(meta['secrets'])}")
    if payload["mcp"]:
        print(f"mcp        {', '.join(payload['mcp'])}")
    return 0


def cmd_logs(args):
    podman = _podman()
    print(sandbox.tail_log(podman, args.name, args.lines))
    return 0


def cmd_login(args):
    podman = _podman()
    row = sandbox.find(podman, args.name)
    if row is None:
        die(f"no such sandbox: {args.name}")
    meta = sandbox.read_meta(row["name"])
    agent = get_agent(args.agent or meta.get("agent") or row["agent"])
    if agent is None:
        die("unknown agent")
    spec, _cfg = _make_spec(argparse.Namespace(**{**vars(args), **{
        "target": None, "path": meta.get("workspace") or os.getcwd(), "name": row["name"],
        "kit": [], "cpus": None, "ram_mib": None, "env": [], "no_workspace": False,
    }}))
    spec.agent = agent
    seeded = seed_agent_config(spec, force=True)
    for rel, how in seeded:
        print(f"  {rel}: {how}")
    if row["status"] == "running":
        warn("sandbox is running; restart it to pick up new credentials: psbx stop " + row["name"])
    return 0


def cmd_df(args):
    podman = _podman()
    rows, total = sandbox.disk_usage(podman)
    if not rows:
        print("no sandboxes")
        return 0
    for row in rows:
        print(f"{row['name']:<24} {human_bytes(row['size'])}")
    print(f"{'total':<24} {human_bytes(total)}")
    return 0


def cmd_doctor(args):
    podman = Podman()
    results = doctor.run_checks(podman if podman.version() else None)
    if args.json:
        print(json.dumps([{"status": s, "check": n, "detail": d} for s, n, d in results], indent=2))
        return 0
    marks = {"ok": "ok", "warn": "WARN", "bad": "FAIL", "info": "info"}
    for status, name, detail in results:
        print(f"  {marks.get(status, status):<5} {name:<16} {detail}")
    counts = doctor.summarize(results)
    if counts.get("bad"):
        print("\npsbx will not run until the FAIL lines are fixed.")
        return 1
    if counts.get("warn"):
        print("\nRuns, but check the WARN lines.")
    return 0


def cmd_images_build(args):
    podman = _podman()
    if args.agent:
        agent = get_agent(args.agent)
        if agent is None:
            die(f"unknown agent: {args.agent}")
        tag = images.ensure_agent(podman, agent, force=args.force)
        print(f"psbx: {tag}")
        return 0
    base = images.ensure_base(podman, force=args.force)
    print(f"psbx: {base}")
    for name in agent_names():
        agent = get_agent(name)
        tag = images.ensure_agent(podman, agent, force=args.force)
        print(f"psbx: {tag}")
    return 0


def cmd_images_ls(args):
    podman = _podman()
    for tag in images.local_images(podman):
        print(tag)
    return 0


def cmd_kit_ls(args):
    found = kits.list_kits()
    if not found:
        print("no kits found. psbx kit path")
        return 0
    for name, kit in sorted(found.items()):
        desc = kit.get("description") or ""
        print(f"{name:<20} {desc}")
    return 0


def cmd_kit_show(args):
    kit = kits.load_kit(args.name)
    print(f"# resolved from {kit.source}")
    print(json.dumps(kit.to_dict(), indent=2))
    return 0


def cmd_kit_new(args):
    from .kits import scaffold

    target = Path.cwd() / ".psbx" / "kits" / f"{args.name}.toml"
    if target.exists():
        die(f"already exists: {target}")
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(scaffold(args.name))
    print(target)
    return 0


def cmd_kit_path(args):
    for path in kits.search_paths():
        print(path)
    return 0


def cmd_secret_set(args):
    podman = _podman()
    if args.stdin:
        value = sys.stdin.read().rstrip("\n")
    else:
        value = getpass.getpass(f"value for {args.name}: ")
    if not value:
        die("empty secret")
    podman.secret_create(args.name, value)
    print(f"psbx: stored secret {args.name}")
    return 0


def cmd_secret_ls(args):
    podman = _podman()
    for item in podman.secret_list():
        name = item.get("Name") or item.get("ID")
        print(name)
    return 0


def cmd_secret_rm(args):
    podman = _podman()
    podman.secret_rm(args.name)
    print(f"psbx: removed secret {args.name}")
    return 0


def cmd_mcp_init(args):
    path = mcp.write_example_config()
    print(path)
    return 0


def cmd_mcp_ls(args):
    defs = mcp.server_defs()
    if args.sandbox:
        enabled = mcp.enabled_for(args.sandbox)
        for name in sorted(defs):
            mark = "*" if name in enabled else " "
            print(f" {mark} {name}")
        return 0
    podman = _podman()
    rows = sandbox.list_sandboxes(podman)
    print(f"config {MCP_FILE}")
    print(f"servers: {', '.join(sorted(defs)) or '(none)'}")
    for row in rows:
        enabled = mcp.enabled_for(row["name"])
        if enabled:
            print(f"  {row['name']:<20} {', '.join(enabled)}")
    return 0


def cmd_mcp_enable(args):
    current = set(mcp.enabled_for(args.sandbox))
    current.update(args.servers)
    mcp.set_enabled(args.sandbox, current)
    mcp.apply_claude(args.sandbox, sorted(current))
    print(f"psbx: {args.sandbox} mcp -> {', '.join(sorted(current))}")
    return 0


def cmd_mcp_disable(args):
    current = set(mcp.enabled_for(args.sandbox))
    current.difference_update(args.servers)
    mcp.set_enabled(args.sandbox, current)
    mcp.apply_claude(args.sandbox, sorted(current))
    print(f"psbx: {args.sandbox} mcp -> {', '.join(sorted(current)) or '(none)'}")
    return 0


def cmd_mcp_serve(args):
    mcp.bridge(args.server, port=args.port)
    return 0


def cmd_mcp_snippet(args):
    print(mcp.snippet(args.server))
    return 0


def cmd_proxy(args):
    cfg = cfgmod.load()
    allow = net.load_allow(cfg, args.allow)
    if not allow:
        warn("allowlist is empty — every request will be refused; pass --allow host")
    net.Proxy(allow, port=args.port).serve_forever()
    return 0


def cmd_config(args):
    cfg = cfgmod.load()
    print(f"config   {CONFIG_FILE} ({'present' if CONFIG_FILE.exists() else 'defaults'})")
    print(f"mcp      {MCP_FILE}")
    print(f"state    {CONFIG_FILE.parent}")
    print(json.dumps(cfg, indent=2, default=str))
    return 0


def dispatch(args):
    ensure_dirs()
    if not getattr(args, "func", None):
        build_parser().print_help()
        return 0
    return args.func(args) or 0


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    passthrough = []
    if "--" in argv:
        split = argv.index("--")
        passthrough = argv[split + 1:]
        argv = argv[:split]
    parser = build_parser()
    args = parser.parse_args(argv)
    args.passthrough = passthrough
    try:
        return dispatch(args)
    except PsbxError as exc:
        print(f"psbx: {exc}", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        return 130
