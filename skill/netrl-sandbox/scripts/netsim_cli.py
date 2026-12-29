#!/usr/bin/env python3
"""Zero-dependency CLI wrapper for NetRL-Sandbox (netsimd), bypassing HTTP_PROXY."""
import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
DEFAULT_LOCAL = os.environ.get("NETSIM_URL", "http://127.0.0.1:18080")
DEFAULT_REMOTE = os.environ.get("NETSIM_REMOTE_URL", "http://10.0.0.20:18080")


def api(base: str, method: str, path: str, body=None, raw_bytes: bool = False, timeout: int = 240):
    data = json.dumps(body).encode() if isinstance(body, (dict, list)) else (body.encode() if isinstance(body, str) else body)
    headers = {"Content-Type": "application/json"} if isinstance(body, (dict, list)) else {}
    req = urllib.request.Request(base.rstrip("/") + path, data=data, headers=headers, method=method)
    try:
        with OPENER.open(req, timeout=timeout) as resp:
            content = resp.read()
            if raw_bytes:
                return content
            ct = resp.headers.get("Content-Type", "")
            if "json" in ct:
                return json.loads(content.decode())
            return content.decode()
    except urllib.error.HTTPError as e:
        sys.stderr.write(f"HTTP {e.code} {method} {path}: {e.read().decode(errors='replace')}\n")
        sys.exit(1)


def dump(obj):
    if isinstance(obj, str):
        print(obj)
    else:
        print(json.dumps(obj, indent=2, ensure_ascii=False))


def parse_ep(text: str):
    if ":" not in text:
        raise ValueError(f"endpoint {text!r} must be in NodeID:Interface format")
    node, iface = text.split(":", 1)
    return {"node_id": node, "interface": iface}


def main():
    p = argparse.ArgumentParser(prog="netsim_cli.py", description="NetRL-Sandbox CLI helper")
    p.add_argument("--url", default=DEFAULT_LOCAL, help="Coordinator URL (default http://127.0.0.1:18080)")
    p.add_argument("--remote", action="store_true", help=f"Target remote worker ({DEFAULT_REMOTE}) directly")
    sub = p.add_subparsers(dest="cmd", required=True)

    sub.add_parser("workers", help="List local and remote compute workers")
    sub.add_parser("templates", help="List available device templates")
    sub.add_parser("pool", help="Show Golden Snapshot & Warm Pool status")
    sub.add_parser("list", help="List active sandboxes")

    sp = sub.add_parser("bake", help="Bake Golden Booted Snapshot slots")
    sp.add_argument("template")
    sp.add_argument("--slots", type=int, default=1)
    sp.add_argument("--start-slot", type=int, default=0)
    sp.add_argument("--timeout", type=int, default=240)

    sp = sub.add_parser("warm", help="Set Frozen Warm Pool target count")
    sp.add_argument("template")
    sp.add_argument("count", type=int)

    sp = sub.add_parser("create", help="Create a new sandbox (empty, from JSON, or from EVE-NG .unl)")
    sp.add_argument("name", nargs="?", default="lab")
    sp.add_argument("--file", help="JSON topology spec file")
    sp.add_argument("--unl", help="EVE-NG .unl XML file to import")
    sp.add_argument("--idle-pause", type=int, default=0, help="Auto-pause idle seconds (0%% CPU; auto-wakes <5ms)")
    sp.add_argument("--id-only", action="store_true", help="Print only sandbox_id")

    sp = sub.add_parser("destroy", help="Destroy a sandbox")
    sp.add_argument("sandbox_id")

    sp = sub.add_parser("add-node", help="Add a router/switch/container node")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")
    sp.add_argument("template")
    sp.add_argument("--driver", default="auto", choices=["auto", "ensp-pod", "qemu"], help="Runtime driver (auto uses elastic shared ensp-pod for NE8000/S6730H/AC)")
    sp.add_argument("--pic-slot", type=int, default=0, help="NE8000 PIC subcard slot (1-9; default 5 -> native GE0/5/0..9 matching real HCIE rack; 7 -> GE0/7/0..9)")
    sp.add_argument("--worker", default="auto", help="Worker placement: auto, local, or remote worker name (e.g. worker1)")
    sp.add_argument("--ports", type=int, default=0, help="Custom port count override (e.g. 12 for AR2200, 8 for alpine-host)")
    sp.add_argument("--cpu", type=int, default=0, help="Custom vCPU count override")
    sp.add_argument("--ram", type=int, default=0, help="Custom RAM MB override")
    sp.add_argument("--cpu-limit", type=int, default=0, help="Rootless cgroup v2 CPUQuota %% (e.g. 50 for NE8000)")
    sp.add_argument("--cpu-pin", default="", help="Pin vCPUs via taskset (e.g. 0-1 for low-jitter BFD)")
    sp.add_argument("--vnc", action="store_true", help="Enable QEMU VNC display (returns access.vnc)")
    sp.add_argument("--vnc-port", type=int, default=0, help="Explicit VNC TCP port (>=5900)")
    sp.add_argument("--forward", action="append", default=[], help="OOB SLIRP port forward [host_port:]guest_port (repeatable, e.g. 8443:443 or 443)")
    sp.add_argument("--wait-ready", action="store_true")

    sp = sub.add_parser("rm-node", help="Remove a node")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")

    sp = sub.add_parser("node-stop", help="Stop a single node (preserves overlay disk & link wiring)")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")

    sp = sub.add_parser("node-start", help="Start a single stopped node and re-attach saved links")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")

    sp = sub.add_parser("node-wipe", help="Factory-reset a single node (delete overlay disk, optionally restart)")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")
    sp.add_argument("--restart", action="store_true", help="Immediately boot fresh after wipe")

    sp = sub.add_parser("export-configs", help="Export all active device running-configs (JSON, directory, or .tar.gz bundle)")
    sp.add_argument("sandbox_id")
    sp.add_argument("--dir", help="Write portable lab.json + configs/<node>.cfg into this directory")
    sp.add_argument("--tar", help="Write complete reproducible .tar.gz bundle to this file path")

    sp = sub.add_parser("add-ext", help="Add external nat_cloud (rootless Internet NAT), remote_udp, or tap_bridge endpoint")
    sp.add_argument("sandbox_id")
    sp.add_argument("ext_id")
    sp.add_argument("kind", choices=["nat_cloud", "remote_udp", "tap_bridge"])
    sp.add_argument("--cidr", default="", help="For nat_cloud: IPv4 CIDR (default 10.0.2.0/24)")
    sp.add_argument("--mtu", type=int, default=0, help="For nat_cloud: MTU (default 1500)")
    sp.add_argument("--listen", default="0.0.0.0:0")
    sp.add_argument("--peer", default="")
    sp.add_argument("--tap", default="")
    sp.add_argument("--bridge", default="")

    sp = sub.add_parser("forwards", help="List active port forwards on a nat_cloud or QEMU node")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")

    sp = sub.add_parser("forward-add", help="Add live host->guest TCP/UDP port forward on a nat_cloud node")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")
    sp.add_argument("guest_port", type=int)
    sp.add_argument("--host-port", type=int, default=0, help="Host port (0 = auto-allocate)")
    sp.add_argument("--guest-addr", default="", help="Guest IP inside nat_cloud (default dhcp_start e.g. 10.0.2.15)")
    sp.add_argument("--proto", default="tcp", choices=["tcp", "udp"])

    sp = sub.add_parser("forward-del", help="Remove an active port forward by ID from a nat_cloud node")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")
    sp.add_argument("fwd_id", type=int)

    sp = sub.add_parser("connect", help="Hot-wire two or more endpoints (Node:Iface)")
    sp.add_argument("sandbox_id")
    sp.add_argument("endpoints", nargs="+", help="NodeID:Interface pairs")
    sp.add_argument("--id", default="")
    sp.add_argument("--delay-ms", type=int, default=0)
    sp.add_argument("--jitter-ms", type=int, default=0)
    sp.add_argument("--loss-pct", type=float, default=0.0)

    sp = sub.add_parser("disconnect", help="Hot-unplug a link")
    sp.add_argument("sandbox_id")
    sp.add_argument("link_id")

    sp = sub.add_parser("impair", help="Inject latency/jitter/loss/drop/flap on a link")
    sp.add_argument("sandbox_id")
    sp.add_argument("link_id")
    sp.add_argument("--delay-ms", type=int, default=0)
    sp.add_argument("--jitter-ms", type=int, default=0)
    sp.add_argument("--loss-pct", type=float, default=0.0)
    sp.add_argument("--drop", action="store_true")
    sp.add_argument("--flap-ms", type=int, default=0)

    sp = sub.add_parser("exec", help="Execute CLI commands on a node")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")
    sp.add_argument("commands", nargs="+")
    sp.add_argument("--transport", default="auto", choices=["auto", "ssh", "telnet"])
    sp.add_argument("--timeout", type=int, default=30)

    sp = sub.add_parser("push-config", help="Enter config mode, push lines, and auto-commit on VRPv8")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")
    sp.add_argument("lines", nargs="*")
    sp.add_argument("--file", help="Read config lines from file")
    sp.add_argument("--no-commit", action="store_true")
    sp.add_argument("--timeout", type=int, default=30)

    sp = sub.add_parser("get-config", help="Fetch running config from a node")
    sp.add_argument("sandbox_id")
    sp.add_argument("node_id")

    sp = sub.add_parser("capture", help="Capture packets (JSON summary or Wireshark .pcap)")
    sp.add_argument("sandbox_id")
    sp.add_argument("link_id")
    sp.add_argument("--ms", type=int, default=2000)
    sp.add_argument("--max", type=int, default=100)
    sp.add_argument("--pcap", help="Save standard libpcap output to this file path")

    sp = sub.add_parser("export", help="Export live topology (json|lab|xml|unl|dot|mermaid|svg|ascii)")
    sp.add_argument("sandbox_id")
    sp.add_argument("--format", default="json", choices=["json", "lab", "xml", "unl", "dot", "mermaid", "svg", "ascii"])
    sp.add_argument("--out", help="Write exported content to file path")

    sp = sub.add_parser("layout", help="Update normalized 0..1000 node coordinates & annotations (PATCH /layout)")
    sp.add_argument("sandbox_id")
    sp.add_argument("--file", help="JSON file with {description?, nodes: {id: {x,y,icon?,group?}}, annotations?}")
    sp.add_argument("--pos", action="append", default=[], help="Node position as NODE=X,Y (0..1000; repeatable)")
    sp.add_argument("--description", help="Optional lab description")

    sp = sub.add_parser("mobaxterm", help="Export a sandbox as a MobaXterm .mxtsessions bookmark file")
    sp.add_argument("sandbox_id", nargs="?", default="", help="Sandbox ID (omit to use first active sandbox)")
    sp.add_argument("--host", default=os.environ.get("NETSIM_HOST", "127.0.0.1"), help="Local host LAN IP for Telnet/SSH (default $NETSIM_HOST or 127.0.0.1)")
    sp.add_argument("--remote-host", default=os.environ.get("NETSIM_REMOTE_HOST", ""), help="Optional remote worker IP override")
    sp.add_argument("--ssh-user", default=os.environ.get("NETSIM_SSH_USER", os.environ.get("USER", "root")), help="SSH username for Docker container exec sessions")
    sp.add_argument("--ssh-port", type=int, default=22, help="SSH port for Docker container exec sessions")
    sp.add_argument("--folder", default="", help="Root bookmark folder name (defaults to sandbox name)")
    sp.add_argument("--font", default="Consolas", help="Terminal font (default Consolas)")
    sp.add_argument("--font-size", type=int, default=10, help="Terminal font size (default 10)")
    sp.add_argument("--syntax", default="cisco", choices=["none", "standard", "unix", "cisco", "perl", "sql"], help="Syntax coloring (default cisco)")
    sp.add_argument("--out", help="Output .mxtsessions path (defaults to stdout)")

    sp = sub.add_parser("watch", help="Live terminal dashboard refreshing topology state and link PPS")
    sp.add_argument("sandbox_id")
    sp.add_argument("--interval", type=float, default=1.0, help="Refresh interval seconds")
    sp.add_argument("--once", action="store_true", help="Render once and exit")

    sp = sub.add_parser("checkpoint", help="Save Episode checkpoint")
    sp.add_argument("sandbox_id")
    sp.add_argument("label", nargs="?", default="init")

    sp = sub.add_parser("reset", help="Fast-reset sandbox to Episode checkpoint")
    sp.add_argument("sandbox_id")
    sp.add_argument("label", nargs="?", default="init")

    for act in ("pause", "resume", "stop", "start"):
        sp = sub.add_parser(act, help=f"{act.title()} all VMs/containers in a sandbox (stop/start preserves overlay disks)")
        sp.add_argument("sandbox_id")

    sub.add_parser("pod-snapshots", help="List baked Golden Pod Snapshots across local and remote workers")
    sp = sub.add_parser("pod-bake", help="Bake an ensp-pod Golden Pod Snapshot for instant multi-NE8000 fast-boot")
    sp.add_argument("--template", default="huaweine8000")
    sp.add_argument("--count", type=int, default=4, help="Number of prebaked containers inside Pod snapshot")
    sp.add_argument("--pic-slot", type=int, default=5, help="NE8000 PIC subcard slot (5 -> native GE0/5/0..9)")
    sp.add_argument("--worker", default="local", help="Target worker: local or remote worker name")
    sp.add_argument("--force", action="store_true", help="Overwrite existing snapshot")

    args = p.parse_args()
    base = DEFAULT_REMOTE if args.remote else args.url

    if args.cmd == "workers":
        dump(api(base, "GET", "/api/v1/workers"))
    elif args.cmd == "templates":
        tpls = api(base, "GET", "/api/v1/templates")["templates"]
        dump([t for t in tpls if t.get("ready")])
    elif args.cmd == "pool":
        dump(api(base, "GET", "/api/v1/pool"))
    elif args.cmd == "list":
        dump(api(base, "GET", "/api/v1/sandboxes"))
    elif args.cmd == "bake":
        dump(api(base, "POST", "/api/v1/pool/bake", {
            "template": args.template, "slots": args.slots,
            "start_slot": args.start_slot, "timeout_sec": args.timeout,
        }, timeout=max(300, args.timeout * args.slots + 60)))
    elif args.cmd == "warm":
        dump(api(base, "POST", "/api/v1/pool/warm", {"template": args.template, "count": args.count}))
    elif args.cmd == "create":
        if args.unl:
            with open(args.unl, "r", encoding="utf-8") as f:
                res = api(base, "POST", "/api/v1/sandboxes/import?format=unl", f.read())
        elif args.file:
            import os as _os
            lab_dir = _os.path.dirname(_os.path.abspath(args.file))
            with open(args.file, "r", encoding="utf-8") as f:
                spec = json.load(f)
            # Resolve relative startup_config file paths against the .lab.json directory
            for n in spec.get("nodes", []):
                sc = n.get("startup_config", "")
                if sc and "\n" not in sc and not _os.path.isabs(sc):
                    cand = _os.path.join(lab_dir, sc)
                    if _os.path.isfile(cand):
                        n["startup_config"] = cand
            res = api(base, "POST", "/api/v1/sandboxes", spec, timeout=300)
        else:
            res = api(base, "POST", "/api/v1/sandboxes", {"name": args.name, "auto_pause_idle_sec": args.idle_pause})
        print(res["sandbox_id"]) if args.id_only else dump(res)
    elif args.cmd == "destroy":
        dump(api(base, "DELETE", f"/api/v1/sandboxes/{args.sandbox_id}"))
    elif args.cmd == "add-node":
        fwds = []
        for fspec in args.forward:
            if ":" in fspec:
                hp, gp = fspec.split(":", 1)
                fwds.append({"proto": "tcp", "host_port": int(hp), "guest_port": int(gp)})
            else:
                fwds.append({"proto": "tcp", "host_port": 0, "guest_port": int(fspec)})
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/nodes", {
            "id": args.node_id, "name": args.node_id, "template": args.template,
            "driver": args.driver, "pic_slot": args.pic_slot, "worker": args.worker, "ethernet": args.ports, "cpu": args.cpu, "ram": args.ram,
            "cpu_limit_pct": args.cpu_limit, "cpu_pin": args.cpu_pin, "wait_ready": args.wait_ready,
            "vnc": args.vnc, "vnc_port": args.vnc_port, "port_forwards": fwds,
        }, timeout=300))
    elif args.cmd == "rm-node":
        dump(api(base, "DELETE", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}"))
    elif args.cmd == "node-stop":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/stop"))
    elif args.cmd == "node-start":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/start", timeout=300))
    elif args.cmd == "node-wipe":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/wipe", {"restart": args.restart}, timeout=300))
    elif args.cmd == "export-configs":
        if args.tar:
            data = api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/configs?format=tar.gz", raw_bytes=True, timeout=180)
            with open(args.tar, "wb") as f:
                f.write(data)
            print(f"Saved config bundle ({len(data)} bytes) to {args.tar}")
        elif args.dir:
            import io as _io, os as _os, tarfile as _tarfile
            data = api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/configs?format=tar.gz", raw_bytes=True, timeout=180)
            _os.makedirs(args.dir, exist_ok=True)
            with _tarfile.open(fileobj=_io.BytesIO(data), mode="r:gz") as tf:
                tf.extractall(args.dir)
            print(f"Extracted lab.json + configs/ into {args.dir}")
        else:
            dump(api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/configs", timeout=180))
    elif args.cmd == "add-ext":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/externals", {
            "id": args.ext_id, "name": args.ext_id, "kind": args.kind,
            "cidr": args.cidr, "mtu": args.mtu,
            "listen_addr": args.listen, "peer_addr": args.peer,
            "tap_name": args.tap, "bridge_name": args.bridge,
        }))
    elif args.cmd == "forwards":
        dump(api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/forwards"))
    elif args.cmd == "forward-add":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/forwards", {
            "proto": args.proto, "host_port": args.host_port,
            "guest_addr": args.guest_addr, "guest_port": args.guest_port,
        }))
    elif args.cmd == "forward-del":
        dump(api(base, "DELETE", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/forwards/{args.fwd_id}"))
    elif args.cmd == "connect":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/links", {
            "id": args.id,
            "endpoints": [parse_ep(e) for e in args.endpoints],
            "impairment": {"delay_ms": args.delay_ms, "jitter_ms": args.jitter_ms, "loss_pct": args.loss_pct},
        }))
    elif args.cmd == "disconnect":
        dump(api(base, "DELETE", f"/api/v1/sandboxes/{args.sandbox_id}/links/{args.link_id}"))
    elif args.cmd == "impair":
        dump(api(base, "PATCH", f"/api/v1/sandboxes/{args.sandbox_id}/links/{args.link_id}/impair", {
            "delay_ms": args.delay_ms, "jitter_ms": args.jitter_ms, "loss_pct": args.loss_pct,
            "drop_all": args.drop, "flap_ms": args.flap_ms,
        }))
    elif args.cmd == "exec":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/exec", {
            "commands": args.commands, "transport": args.transport, "timeout_sec": args.timeout,
        }))
    elif args.cmd == "push-config":
        lines = list(args.lines)
        if args.file:
            with open(args.file, "r", encoding="utf-8") as f:
                lines.extend([ln.rstrip("\r\n") for ln in f])
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/config", {
            "lines": lines, "commit": not args.no_commit, "timeout_sec": args.timeout,
        }))
    elif args.cmd == "get-config":
        print(api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/nodes/{args.node_id}/config")["config"])
    elif args.cmd == "capture":
        q = urllib.parse.urlencode({"duration_ms": args.ms, "max_packets": args.max})
        if args.pcap:
            data = api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/links/{args.link_id}/capture?{q}&format=pcap", raw_bytes=True)
            with open(args.pcap, "wb") as f:
                f.write(data)
            print(f"Saved {len(data)} bytes to {args.pcap}")
        else:
            dump(api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/links/{args.link_id}/capture?{q}"))
    elif args.cmd == "export":
        out = api(base, "GET", f"/api/v1/sandboxes/{args.sandbox_id}/topology?format={args.format}")
        if args.out:
            text = out if isinstance(out, str) else json.dumps(out, indent=2, ensure_ascii=False)
            with open(args.out, "w", encoding="utf-8") as f:
                f.write(text)
            print(f"Saved {args.format} topology to {args.out}")
        else:
            dump(out)
    elif args.cmd == "layout":
        payload = {}
        if args.file:
            with open(args.file, "r", encoding="utf-8") as f:
                payload = json.load(f)
        if args.description is not None:
            payload["description"] = args.description
        if args.pos:
            nodes_map = payload.setdefault("nodes", {})
            for item in args.pos:
                nid, xy = item.split("=", 1)
                x, y = xy.split(",", 1)
                nodes_map[nid] = {"x": int(x), "y": int(y)}
        dump(api(base, "PATCH", f"/api/v1/sandboxes/{args.sandbox_id}/layout", payload))
    elif args.cmd == "mobaxterm":
        sbx_id = args.sandbox_id
        if not sbx_id:
            sbs = api(base, "GET", "/api/v1/sandboxes").get("sandboxes", [])
            if not sbs:
                sys.stderr.write("No active sandbox found.\n")
                sys.exit(1)
            sbx_id = sbs[0]["sandbox_id"]
        topo = api(base, "GET", f"/api/v1/sandboxes/{sbx_id}")
        content = build_mobaxterm_sessions(
            topo,
            local_host=args.host,
            remote_host=args.remote_host,
            ssh_user=args.ssh_user,
            ssh_port=args.ssh_port,
            root_folder=args.folder or topo.get("name") or sbx_id,
            font=args.font,
            font_size=args.font_size,
            syntax=args.syntax,
        )
        if args.out:
            with open(args.out, "w", encoding="utf-8", newline="") as f:
                f.write(content)
            print(f"Exported {len(topo.get('nodes', []))} nodes ({sbx_id}, font={args.font} {args.font_size}, syntax={args.syntax}) -> {args.out}")
        else:
            sys.stdout.write(content)
    elif args.cmd == "watch":
        watch_topology(base, args.sandbox_id, args.interval, args.once)
    elif args.cmd == "checkpoint":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/checkpoints", {"label": args.label}))
    elif args.cmd == "reset":
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/reset", {"label": args.label}))
    elif args.cmd in ("pause", "resume", "stop", "start"):
        dump(api(base, "POST", f"/api/v1/sandboxes/{args.sandbox_id}/{args.cmd}"))
    elif args.cmd == "pod-snapshots":
        dump(api(base, "GET", "/api/v1/pods/snapshots"))
    elif args.cmd == "pod-bake":
        dump(api(base, "POST", "/api/v1/pods/bake", {
            "template": args.template, "count": args.count, "pic_slot": args.pic_slot,
            "worker": args.worker, "force": args.force,
        }, timeout=900))


def build_mobaxterm_sessions(
    topo: dict,
    local_host: str = "127.0.0.1",
    remote_host: str = "",
    ssh_user: str = "root",
    ssh_port: int = 22,
    root_folder: str = "NetRL-Sandbox",
    font: str = "Consolas",
    font_size: int = 10,
    syntax: str = "cisco",
) -> str:
    syntax_map = {"none": 0, "standard": 1, "unix": 2, "cisco": 3, "perl": 4, "sql": 5}
    syntax_id = syntax_map.get(syntax, 3)

    def term_tail(backspace_del: int) -> str:
        return (
            f"#{font}%{font_size}%0%0%-1%15%236,236,236%30,30,30%180,180,192%"
            f"0%-1%0%%xterm%-1%-1%_Std_Colors_0_%80%24%0%{syntax_id}%-1%<none>%%0%{backspace_del}%-1#0# #-1"
        )

    def node_host(node: dict) -> str:
        worker = node.get("worker", "local")
        acc_t = node.get("access", {}).get("telnet", "")
        if worker and worker != "local":
            if remote_host:
                return remote_host
            if acc_t and not acc_t.startswith(("127.0.0.1:", "0.0.0.0:", "localhost:")):
                return acc_t.rsplit(":", 1)[0]
            return local_host
        if local_host and local_host not in ("127.0.0.1", "0.0.0.0", "localhost"):
            return local_host
        if acc_t and not acc_t.startswith(("127.0.0.1:", "0.0.0.0:", "localhost:")):
            return acc_t.rsplit(":", 1)[0]
        return local_host

    def format_entry(sbx_id: str, node: dict):
        nid = node["id"]
        acc = node.get("access", {})
        h = node_host(node)
        if "telnet" in acc:
            port = acc["telnet"].rsplit(":", 1)[-1]
            return f"{nid}= #98#1%{h}%{port}%%%2%%%%%0%0%%1080%" + term_tail(1)
        if acc.get("exec_mode") == "docker_exec":
            cmd = f"docker exec -it netsim-{sbx_id}-{nid} sh"
            return f"{nid}= #109#0%{h}%{ssh_port}%{ssh_user}%%-1%-1%{cmd}%%0%0%0%%%-1%0%0%0%%1080%%0%0%1" + term_tail(0)
        return None

    sbx_id = topo["sandbox_id"]
    nodes = sorted(topo.get("nodes", []), key=lambda x: x["id"])
    groups = {}
    for n in nodes:
        entry = format_entry(sbx_id, n)
        if not entry:
            continue
        tpl = n.get("template", "other")
        if n.get("driver") == "container":
            grp = "Containers-SSH"
        else:
            grp = tpl
        groups.setdefault(grp, []).append(entry)

    lines = ["[Bookmarks]", f"SubRep={root_folder}", "ImgNum=41"]
    if len(groups) == 1:
        lines.extend(next(iter(groups.values())))
    else:
        for idx, (grp, entries) in enumerate(sorted(groups.items()), 1):
            lines.append("")
            lines.append(f"[Bookmarks_{idx}]")
            lines.append(f"SubRep={root_folder}\\{grp}")
            lines.append("ImgNum=42")
            lines.extend(entries)
    return "\r\n".join(lines) + "\r\n"


def watch_topology(base: str, sandbox_id: str, interval: float, once: bool):
    prev_stats = {}
    prev_ts = None
    try:
        while True:
            now = time.time()
            topo = api(base, "GET", f"/api/v1/sandboxes/{sandbox_id}")
            dt = (now - prev_ts) if prev_ts else 0.0
            if not once:
                sys.stdout.write("\033[2J\033[H")
            print(f"\033[1;36m=== NetRL-Sandbox LIVE: {topo['name']} ({topo['sandbox_id']}) | rev={topo['revision']} | state={topo['state']} | {time.strftime('%H:%M:%S')} ===\033[0m")
            if topo.get("checkpoints"):
                print(f"Checkpoints: {', '.join(topo['checkpoints'])}")
            print("\n\033[1m[NODES]\033[0m")
            print(f"  {'ID':14} {'TEMPLATE':14} {'WORKER':10} {'BOOT':15} {'STATE':8} {'RSS':7} {'ACCESS'}")
            for n in topo.get("nodes", []):
                st = n.get("state", "?")
                color = "\033[32m" if st == "running" else ("\033[33m" if st == "paused" else "\033[31m")
                acc = n.get("access", {}).get("telnet") or n.get("access", {}).get("exec_mode", "")
                rss = f"{n['rss_mb']}MB" if n.get("rss_mb") else "-"
                print(f"  {n['id']:14} {n['template']:14} {n.get('worker','local'):10} {n.get('boot_source',''):15} {color}{st:8}\033[0m {rss:7} {acc}")
            print("\n\033[1m[LINKS & LIVE TRAFFIC]\033[0m")
            for l in topo.get("links", []):
                lid = l["id"]
                st = l.get("state", "up")
                sc = "\033[32m" if st == "up" else "\033[31m"
                stats = l.get("stats", {})
                cur_a, cur_b = stats.get("a_to_b_pkts", 0), stats.get("b_to_a_pkts", 0)
                pps_str = ""
                if lid in prev_stats and dt > 0:
                    pa, pb = prev_stats[lid]
                    pps = ((cur_a - pa) + (cur_b - pb)) / dt
                    pps_str = f" | {pps:5.1f} pps"
                prev_stats[lid] = (cur_a, cur_b)
                eps = l.get("endpoints", [])
                if len(eps) == 2:
                    wire = f"{eps[0]['node_id']}:{eps[0]['interface']} <===> {eps[1]['node_id']}:{eps[1]['interface']}"
                else:
                    wire = "BRIDGE(" + ", ".join(f"{e['node_id']}:{e['interface']}" for e in eps) + ")"
                imp = l.get("impairment", {})
                imp_parts = []
                if imp.get("drop_all"):
                    imp_parts.append("DROP")
                if imp.get("delay_ms"):
                    imp_parts.append(f"{imp['delay_ms']}ms")
                if imp.get("loss_pct"):
                    imp_parts.append(f"{imp['loss_pct']}%loss")
                imp_s = (" \033[33m[" + ",".join(imp_parts) + "]\033[0m") if imp_parts else ""
                print(f"  {lid:14} {sc}[{st.upper():4}]\033[0m {wire:40} tx={cur_a:<6} rx={cur_b:<6} drop={stats.get('dropped_pkts',0):<4}{pps_str}{imp_s}")
            sys.stdout.flush()
            prev_ts = now
            if once:
                return
            time.sleep(max(0.2, interval))
    except KeyboardInterrupt:
        print()


if __name__ == "__main__":
    main()
