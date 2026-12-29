#!/usr/bin/env python3
"""
HCIE-Datacom Full Local Lab (Campus NAC + Redirect Core + USG6000V FW + 6-PE MPLS WAN + 4 Exports + ISPs + Hosts)

Device mapping (all local on 21 GiB host thanks to S6700 zstd-zram + on-demand HugePages Pod):
  - Campus AGG/ACC (6x): huaweis6700 (V600R025C10SPC500-NAC) in 1 shared ensp-pod (~7 GiB total)
  - Campus Core    (1x): x-s5700-redirect (supports interface traffic-redirect)
  - Campus FW      (1x): x-usg6000v (USG6000V)
  - MPLS WAN PE    (6x): huaweiar2200 (X_PE1/2, Y_PE1/2, Z_PE1/2, 384 MiB each)
  - Site Exports   (4x): x-ar2220-full (X_T1_Export1/2, Y_Export1 w/ native GE4/0/0+Vlanif & GE2/0/0), huaweiar2200 (Z_Export1)
  - ISPs           (2x): huaweis5700 (ISP1, ISP2)
  - Servers/Hosts  (7x): alpine-host (Server_switch, RAD, Srv_60_99, Srv_60_100, terminal01, Terminal02, Client1)

Port mapping notes (from HCIE-Datacom考试拓扑.topo):
  - S6730H-V2 exposes 10 data ports GE1/0/1..10 (remapped cleanly from eNSP S5700 GE0/0/1..24):
      * X_T1_AGG1 / X_T2_AGG1: GE1/0/1..4 -> Core1 Eth-Trunk, GE1/0/5..6 -> ACC1 Eth-Trunk2, GE1/0/7..8 -> ACC2 Eth-Trunk3
      * X_T*_ACC*:             GE1/0/1..2 -> AGG Eth-Trunk1,  GE1/0/3 -> Terminal/AP
  - X_T1_Core1 (x-s5700-redirect): preserves exact original GE0/0/1..20 numbering!
  - MPLS PE1/PE2 (AR2200): preserves exact GE0/0/0 (cross-plane), GE0/0/1, GE0/0/2, GE1/0/0 (to CE)!
  - X_T1_Export1/2 (x-ar2220-full): GE0/0/0 (CE-CE), GE0/0/1 (->PE), GE0/0/2 (->ISP1), GE1/0/0 (->ISP2), GE4/0/0 (->Core1, L2 8FE1GE + Vlanif201/202)!
  - Y_Export1 (x-ar2220-full): GE0/0/1 (->Y_PE1), GE0/0/2 (->Y_PE2), GE1/0/0 (->ISP1), GE2/0/0 (->ISP2)!
  - Z_Export1 (AR2200): GE0/0/1 (->Z_PE1), GE0/0/2 (->Z_PE2)!
"""
import argparse
import json
import os
import sys
import urllib.error
import urllib.request
from pathlib import Path

BASE = os.getenv("NETSIM_URL", "http://127.0.0.1:18080")
STATE = Path(__file__).with_name("lab.json")
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def api(method, path, body=None, timeout=300):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(
        BASE + path,
        data=data,
        method=method,
        headers={"Content-Type": "application/json"} if data else {},
    )
    try:
        with OPENER.open(req, timeout=timeout) as r:
            return json.loads(r.read().decode())
    except urllib.error.HTTPError as e:
        print(f"HTTP {e.code}: {e.read().decode()}", file=sys.stderr)
        raise


def build_topology(include_wlan=False, wan_mode="mpls", pe_worker="local"):
    nodes = []
    links = []

    def add_node(name, template, **kw):
        n = {"id": name, "name": name, "template": template, "worker": "local"}
        n.update(kw)
        nodes.append(n)

    def wire(a, ia, b, ib):
        links.append({
            "endpoints": [
                {"node_id": a, "interface": ia},
                {"node_id": b, "interface": ib},
            ]
        })

    # 1. Campus AGG + ACC: 6x S6730H-V2 NAC in ONE shared ensp-pod (~7 GiB w/ zstd zram)
    for sw in ["X_T1_AGG1", "X_T2_AGG1", "X_T1_ACC1", "X_T1_ACC2", "X_T2_ACC1", "X_T2_ACC2"]:
        add_node(sw, "huaweis6700", driver="ensp-pod", fast_boot=False)

    # 2. Campus Core: S5700 with interface traffic-redirect (768 MiB avoids OOM with 30 DHCP pools)
    add_node("X_T1_Core1", "x-s5700-redirect", driver="qemu", ram=768, fast_boot=False)

    # 3. Campus Firewall: USG6000V
    add_node("X_T1_FW1", "x-usg6000v", driver="qemu", fast_boot=False)

    # 4. WAN PEs: either MPLS (6x AR2200) or SRv6 (6x NE8000X-M14 in shared ensp-pod, native GE0/5/x)
    for pe in ["X_PE1", "X_PE2", "Y_PE1", "Y_PE2", "Z_PE1", "Z_PE2"]:
        if wan_mode == "srv6":
            add_node(pe, "huaweine8000", worker=pe_worker, driver="ensp-pod", pic_slot=5, fast_boot=True)
        else:
            add_node(pe, "huaweiar2200", worker=pe_worker, driver="qemu", ram=288, cpu=1, ethernet=4, fast_boot=False)

    # 5. Site Export CEs: X_T1_Export1/2 & Y_Export1 use x-ar2220-full (native GE1/0/0, GE2/0/0, 8FE1GE GE4/0/0+Vlanif);
    #    Z_Export1 only needs 2 L3 links so keeps lightweight huaweiar2200.
    for ce in ["X_T1_Export1", "X_T1_Export2", "Y_Export1"]:
        add_node(ce, "x-ar2220-full", driver="qemu", ram=512, cpu=1, fast_boot=False)
    add_node("Z_Export1", "huaweiar2200", driver="qemu", ram=288, cpu=1, ethernet=4, fast_boot=False)

    # 6. ISPs (2x S5700)
    for isp in ["ISP1", "ISP2"]:
        add_node(isp, "huaweis5700", driver="qemu", fast_boot=False)

    # 7. Lightweight containers:
    #    - RAD, terminal01, Terminal02 use nac-host (netsim-nac:latest w/ FreeRADIUS + wired wpa_supplicant!)
    #    - Server_switch, Srv_60_99, Srv_60_100, Client1 use alpine-host
    add_node("Server_switch", "alpine-host", ethernet=5)
    for h in ["RAD", "terminal01", "Terminal02"]:
        add_node(h, "nac-host", ethernet=1)
    for h in ["Srv_60_99", "Srv_60_100", "Client1"]:
        add_node(h, "alpine-host", ethernet=1)

    if include_wlan:
        # AC + 2 AP share ONE unified "huaweiwlan" ensp-pod VM (16 GiB zstd zram + on-demand HugePages +
        # AP cgroup zram reclaim: ~2.5-2.7 GiB Host PSS, +227 MiB 256M wifi-sta = ~2.7-2.9 GiB total!).
        add_node("X_T1_AC1", "huaweiac", driver="ensp-pod", fast_boot=False)
        add_node("X_T1_AP1", "huaweiap", driver="ensp-pod", fast_boot=False)
        add_node("X_T2_AP1", "huaweiap", driver="ensp-pod", fast_boot=False)
        add_node("Terminal05", "wifi-sta", driver="qemu", cpu=1, ram=256, fast_boot=False)

    # === CAMPUS LINKS ===
    # X_T1_AGG1 <-> X_T1_Core1 (Eth-Trunk1: 4 links)
    for i, core_p in enumerate([17, 18, 19, 20], 1):
        wire("X_T1_AGG1", f"GE1/0/{i}", "X_T1_Core1", f"GE0/0/{core_p}")
    # X_T2_AGG1 <-> X_T1_Core1 (Eth-Trunk2: 4 links)
    for i, core_p in enumerate([13, 14, 15, 16], 1):
        wire("X_T2_AGG1", f"GE1/0/{i}", "X_T1_Core1", f"GE0/0/{core_p}")

    # AGG <-> ACC (2-link Eth-Trunks matching original .topo)
    wire("X_T1_AGG1", "GE1/0/5", "X_T1_ACC1", "GE1/0/1")
    wire("X_T1_AGG1", "GE1/0/6", "X_T1_ACC1", "GE1/0/2")
    wire("X_T1_AGG1", "GE1/0/7", "X_T1_ACC2", "GE1/0/1")
    wire("X_T1_AGG1", "GE1/0/8", "X_T1_ACC2", "GE1/0/2")

    wire("X_T2_AGG1", "GE1/0/5", "X_T2_ACC1", "GE1/0/1")
    wire("X_T2_AGG1", "GE1/0/6", "X_T2_ACC1", "GE1/0/2")
    wire("X_T2_AGG1", "GE1/0/7", "X_T2_ACC2", "GE1/0/1")
    wire("X_T2_AGG1", "GE1/0/8", "X_T2_ACC2", "GE1/0/2")

    # Campus Terminals
    wire("X_T1_ACC2", "GE1/0/3", "terminal01", "eth0")
    wire("X_T2_ACC1", "GE1/0/3", "Terminal02", "eth0")

    # Core1 <-> Exports (native 8FE1GE GE4/0/0), FW1, Server_switch
    wire("X_T1_Core1", "GE0/0/1", "X_T1_Export1", "GE4/0/0")
    wire("X_T1_Core1", "GE0/0/2", "X_T1_Export2", "GE4/0/0")
    wire("X_T1_Core1", "GE0/0/4", "X_T1_FW1", "GE1/0/1")
    wire("X_T1_Core1", "GE0/0/5", "X_T1_FW1", "GE1/0/2")
    wire("X_T1_Core1", "GE0/0/6", "Server_switch", "eth0")

    # Server_switch <-> RADIUS (10.1.60.2) + 60.99 + 60.100
    wire("Server_switch", "eth1", "RAD", "eth0")
    wire("Server_switch", "eth2", "Srv_60_99", "eth0")
    wire("Server_switch", "eth3", "Srv_60_100", "eth0")

    if include_wlan:
        wire("X_T1_Core1", "GE0/0/3", "X_T1_AC1", "GE0/0/1")
        wire("X_T1_ACC1", "GE1/0/3", "X_T1_AP1", "MultiGE0/0/0")
        wire("X_T2_ACC2", "GE1/0/3", "X_T2_AP1", "MultiGE0/0/0")
        # Shared 802.11 virtual RF air medium connecting both APs and WiFi-STA Terminal05
        links.append({
            "type": "bridge",
            "endpoints": [
                {"node_id": "X_T1_AP1", "interface": "Wlan0/0/1"},
                {"node_id": "X_T2_AP1", "interface": "Wlan0/0/1"},
                {"node_id": "Terminal05", "interface": "wlan0"},
            ],
        })

    # === WAN BACKBONE (MPLS AR2200 GE0/0/0..2+GE1/0/0 OR SRv6 NE8000 GE0/5/0..2+GE0/5/7) ===
    p0, p1, p2, pce = ("GE0/5/0", "GE0/5/1", "GE0/5/2", "GE0/5/7") if wan_mode == "srv6" else ("GE0/0/0", "GE0/0/1", "GE0/0/2", "GE1/0/0")
    # Cross-plane PE links
    wire("X_PE1", p0, "X_PE2", p0)
    wire("Y_PE1", p0, "Y_PE2", p0)
    wire("Z_PE1", p0, "Z_PE2", p0)
    # Plane A ring (X_PE1, Y_PE1, Z_PE1)
    wire("X_PE1", p1, "Y_PE1", p1)
    wire("X_PE1", p2, "Z_PE1", p1)
    wire("Y_PE1", p2, "Z_PE1", p2)
    # Plane B ring (X_PE2, Y_PE2, Z_PE2)
    wire("X_PE2", p1, "Y_PE2", p1)
    wire("X_PE2", p2, "Z_PE2", p1)
    wire("Y_PE2", p2, "Z_PE2", p2)

    # PE <-> Export CEs (Export interfaces stay 100% identical across MPLS & SRv6!)
    wire("X_T1_Export1", "GE0/0/0", "X_T1_Export2", "GE0/0/0")
    wire("X_PE1", pce, "X_T1_Export1", "GE0/0/1")
    wire("X_PE2", pce, "X_T1_Export2", "GE0/0/1")
    wire("Y_PE1", pce, "Y_Export1", "GE0/0/1")
    wire("Y_PE2", pce, "Y_Export1", "GE0/0/2")
    wire("Z_PE1", pce, "Z_Export1", "GE0/0/1")
    wire("Z_PE2", pce, "Z_Export1", "GE0/0/2")

    # Exports <-> ISP1 / ISP2 + Client1
    wire("X_T1_Export1", "GE0/0/2", "ISP1", "GE0/0/1")
    wire("X_T1_Export2", "GE0/0/2", "ISP1", "GE0/0/2")
    wire("Y_Export1", "GE1/0/0", "ISP1", "GE0/0/3")

    wire("X_T1_Export1", "GE1/0/0", "ISP2", "GE0/0/1")
    wire("X_T1_Export2", "GE1/0/0", "ISP2", "GE0/0/2")
    wire("Y_Export1", "GE2/0/0", "ISP2", "GE0/0/3")
    wire("Client1", "eth0", "ISP2", "GE0/0/5")

    name = "HCIE-Datacom-SRv6-Full" if wan_mode == "srv6" else "HCIE-Datacom-Full"
    return {"name": name, "nodes": nodes, "links": links}


def cmd_up(args):
    if STATE.exists():
        print(f"{STATE} already exists. Run `down` first or inspect `status`.", file=sys.stderr)
        sys.exit(1)
    topo = build_topology(include_wlan=args.with_wlan, wan_mode=args.wan, pe_worker=args.pe_worker)
    nodes = topo["nodes"]
    links = topo["links"]
    print(f"Creating HCIE-Datacom sandbox: {len(nodes)} nodes, {len(links)} links (phased startup)...")

    # Phase 1: create sandbox with first node of each shared ensp-pod + lightweight containers,
    # avoiding simultaneous QMP greeting contention on 15+ standalone QEMU VMs.
    pod_seen = set()
    batch1, rest_qemu, rest_pod = [], [], []
    for n in nodes:
        if n.get("driver") == "ensp-pod":
            pod_key = "wlan" if n["template"] in ("huaweiac", "huaweiap") else n["template"]
            if pod_key not in pod_seen:
                pod_seen.add(pod_key)
                batch1.append(n)
            else:
                rest_pod.append(n)
        elif n.get("driver") == "qemu":
            rest_qemu.append(n)
        else:
            batch1.append(n)

    sbx = api("POST", "/api/v1/sandboxes", {"name": topo["name"], "nodes": batch1, "links": []}, timeout=420)
    sbx_id = sbx["sandbox_id"]
    print(f"Sandbox {sbx_id} initialized ({len(batch1)} base nodes). Starting remaining nodes...")

    # Phase 2: add standalone QEMU VMs in small steps so QMP handshake never resets
    for n in rest_qemu:
        api("POST", f"/api/v1/sandboxes/{sbx_id}/nodes", n, timeout=180)
        print(f"  + {n['id']} ({n['template']})", flush=True)

    # Phase 3: add remaining shared ensp-pod nodes sequentially
    for n in rest_pod:
        api("POST", f"/api/v1/sandboxes/{sbx_id}/nodes", n, timeout=240)
        print(f"  + {n['id']} ({n['template']} pod)", flush=True)

    # Phase 4: wire all links
    print(f"Wiring {len(links)} links...", flush=True)
    for lk in links:
        api("POST", f"/api/v1/sandboxes/{sbx_id}/links", lk, timeout=60)

    sbx = api("GET", f"/api/v1/sandboxes/{sbx_id}", timeout=60)
    STATE.write_text(json.dumps(sbx, indent=2))
    print(f"Sandbox created: {sbx['sandbox_id']}")
    print_summary(sbx)


def print_summary(sbx):
    print(f"\n{'NODE':16s} {'TEMPLATE':18s} {'DRIVER':10s} {'ACCESS'}")
    print("-" * 72)
    for n in sorted(sbx["nodes"], key=lambda x: x["id"]):
        acc = n.get("access", {})
        ep = acc.get("telnet") or acc.get("exec_mode") or "-"
        print(f"{n['id']:16s} {n['template']:18s} {n['driver']:10s} {ep}")


def cmd_status(_args):
    if not STATE.exists():
        print("No active HCIE lab (lab.json missing).")
        return
    sbx_id = json.loads(STATE.read_text())["sandbox_id"]
    sbx = api("GET", f"/api/v1/sandboxes/{sbx_id}")
    print(f"Sandbox {sbx_id} ({sbx['state']}): {len(sbx['nodes'])} nodes, {len(sbx['links'])} links")
    print_summary(sbx)


def cmd_down(_args):
    if not STATE.exists():
        print("No lab.json found.")
        return
    sbx_id = json.loads(STATE.read_text())["sandbox_id"]
    try:
        api("DELETE", f"/api/v1/sandboxes/{sbx_id}")
        print(f"Deleted sandbox {sbx_id}.")
    finally:
        STATE.unlink(missing_ok=True)


def main():
    p = argparse.ArgumentParser(description="Manage full local HCIE-Datacom sandbox")
    sub = p.add_subparsers(dest="cmd", required=True)
    up = sub.add_parser("up", help="Create full HCIE-Datacom sandbox (includes AC + 2 AP + WiFi-STA + 2 wired 802.1X by default)")
    up.add_argument("--wan", choices=["mpls", "srv6"], default="mpls", help="WAN PE track: mpls (6x AR2200, default) or srv6 (6x NE8000 pic_slot=5)")
    up.add_argument("--pe-worker", default="local", help="Worker placement for the 6 WAN PEs (default: local; e.g. worker1 for offload)")
    up.add_argument("--no-wlan", action="store_true", help="Skip X_T1_AC1, X_T1_AP1, X_T2_AP1, Terminal05")
    sub.add_parser("status", help="Show active HCIE-Datacom sandbox and Telnet ports")
    sub.add_parser("down", help="Destroy HCIE-Datacom sandbox")
    args = p.parse_args()
    if args.cmd == "up":
        args.with_wlan = not args.no_wlan
    {"up": cmd_up, "status": cmd_status, "down": cmd_down}[args.cmd](args)


if __name__ == "__main__":
    main()
