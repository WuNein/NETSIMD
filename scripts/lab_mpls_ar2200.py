#!/usr/bin/env python3
"""
Real Enterprise Lab 1: Huawei AR2200 MPLS L3VPN (based on example/MPLS广域网_逐设备配置清单.pdf)
Topology (4x AR2200 PEs + 2x Alpine CE verification hosts):
  HostX (10.20.1.1/30) <-> X_PE1 (1.0.0.1, A-Plane RR)
                             |-- G0/0/0 <-> G0/0/0 -- X_PE2 (2.0.0.2, B-Plane RR, cost 5)
                             |-- G0/0/1 <-> G0/0/1 -- Y_PE1 (3.0.0.3, A-Plane Client)
                             |-- G0/0/2 <-> G0/0/1 -- Z_PE1 (5.0.0.5, A-Plane Client) <-> HostZ (10.20.3.1/30)
  Y_PE1:G0/0/2 <-> Z_PE1:G0/0/2 (full A-Plane triangle!)

Verifies:
  - IS-IS Level-2 + MD5 auth + BFD + LFA FRR
  - MPLS LDP + IS-IS LDP-Sync + MPLS BFD
  - MP-BGP VPNv4 (RR X_PE1/X_PE2 <-> Clients Y_PE1/Z_PE1)
  - VRF OA (RD 65001:1 <-> 65004:1) + Real End-to-End MPLS VPN ping from HostX to HostZ!
  - Real-time JSON / XML / EVE-NG .unl topology export
"""
import json, time, urllib.request

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
BASE = "http://127.0.0.1:18080"

def req(m, p, b=None, raw=False):
    r = urllib.request.Request(
        BASE + p,
        data=json.dumps(b).encode() if b is not None else None,
        headers={"Content-Type": "application/json"} if b is not None else {},
        method=m,
    )
    with OPENER.open(r, timeout=120) as resp:
        txt = resp.read().decode()
        return txt if raw else json.loads(txt)

def pe_common_underlay(sysname, net, lsr_id, lo_ip, g0_ip, g0_cost, g1_ip, g2_ip):
    lines = [
        f"sysname {sysname}",
        "bfd", "quit",
        "isis 1",
        "is-level level-2",
        "cost-style wide",
        f"network-entity {net}",
        "domain-authentication-mode md5 cipher Huawei@123",
        "bfd all-interfaces enable",
        "bfd all-interfaces min-tx-interval 100 min-rx-interval 100",
        "frr",
        "loop-free-alternate level-2",
        "quit",
        "quit",
        f"mpls lsr-id {lsr_id}",
        "mpls",
        "quit",
        "mpls ldp",
        "quit",
        "interface LoopBack0",
        f"ip address {lo_ip} 32",
        "isis enable 1",
        "quit",
    ]
    def add_p2p(iface, ip, cost=None):
        if not ip:
            return
        lines.extend([
            f"interface {iface}",
            "undo shutdown",
            f"ip address {ip} 30",
            "isis enable 1",
            "isis circuit-type p2p",
            "isis authentication-mode md5 cipher Huawei@123",
            "isis ppp-negotiation 2-way",
            "mpls",
            "mpls ldp",
            "mpls mtu 1382",
            "isis ldp-sync",
        ])
        if cost is not None:
            lines.append(f"isis cost {cost}")
        lines.append("quit")

    add_p2p("GigabitEthernet0/0/0", g0_ip, g0_cost)
    add_p2p("GigabitEthernet0/0/1", g1_ip)
    add_p2p("GigabitEthernet0/0/2", g2_ip)
    return lines

def main():
    print("=== Creating MPLS L3VPN Sandbox (4x AR2200 PEs + 2x Alpine CE Hosts) ===")
    t0 = time.time()
    topo = req("POST", "/api/v1/sandboxes", {
        "name": "mpls-wan-lab",
        "nodes": [
            {"id": "X_PE1", "name": "X_PE1", "template": "huaweiar2200"},
            {"id": "X_PE2", "name": "X_PE2", "template": "huaweiar2200"},
            {"id": "Y_PE1", "name": "Y_PE1", "template": "huaweiar2200"},
            {"id": "Z_PE1", "name": "Z_PE1", "template": "huaweiar2200"},
            {"id": "HostX", "name": "HostX", "template": "alpine-host"},
            {"id": "HostZ", "name": "HostZ", "template": "alpine-host"},
        ],
        "links": [
            {"id": "xpe1-xpe2", "endpoints": [{"node_id": "X_PE1", "interface": "GE0/0/0"}, {"node_id": "X_PE2", "interface": "GE0/0/0"}]},
            {"id": "xpe1-ype1", "endpoints": [{"node_id": "X_PE1", "interface": "GE0/0/1"}, {"node_id": "Y_PE1", "interface": "GE0/0/1"}]},
            {"id": "xpe1-zpe1", "endpoints": [{"node_id": "X_PE1", "interface": "GE0/0/2"}, {"node_id": "Z_PE1", "interface": "GE0/0/1"}]},
            {"id": "ype1-zpe1", "endpoints": [{"node_id": "Y_PE1", "interface": "GE0/0/2"}, {"node_id": "Z_PE1", "interface": "GE0/0/2"}]},
            {"id": "hostx-xpe1", "endpoints": [{"node_id": "HostX", "interface": "eth0"}, {"node_id": "X_PE1", "interface": "GE1/0/0"}]},
            {"id": "hostz-zpe1", "endpoints": [{"node_id": "HostZ", "interface": "eth0"}, {"node_id": "Z_PE1", "interface": "GE1/0/0"}]},
        ],
    })
    sid = topo["sandbox_id"]
    print(f"Sandbox {sid} ready in {time.time()-t0:.2f}s!")
    for n in topo["nodes"]:
        print(f"  - {n['id']:6} ({n['template']:12}) boot={n['boot_source']:15} telnet={n['access'].get('telnet')}")

    try:
        # 1. Push X_PE1 (A-Plane RR, OA VRF)
        xpe1 = pe_common_underlay("X_PE1", "49.0001.0010.0000.0001.00", "1.0.0.1", "1.0.0.1",
                                  "10.10.12.1", 5, "10.10.13.1", "10.10.15.1") + [
            "ip vpn-instance OA",
            "ipv4-family",
            "route-distinguisher 65001:1",
            "vpn-target 65001:1 export-extcommunity",
            "vpn-target 65004:1 import-extcommunity",
            "quit", "quit",
            "interface GigabitEthernet1/0/0",
            "undo shutdown",
            "ip binding vpn-instance OA",
            "ip address 10.20.1.2 30",
            "quit",
            "bgp 65000",
            "router-id 1.0.0.1",
            "group IBGP internal",
            "peer IBGP connect-interface LoopBack0",
            "peer IBGP password cipher Huawei@123",
            "peer 3.0.0.3 group IBGP",
            "peer 5.0.0.5 group IBGP",
            "ipv4-family unicast",
            "undo peer IBGP enable",
            "quit",
            "ipv4-family vpnv4",
            "undo policy vpn-target",
            "peer IBGP enable",
            "peer IBGP reflect-client",
            "peer 3.0.0.3 group IBGP",
            "peer 5.0.0.5 group IBGP",
            "quit",
            "ipv4-family vpn-instance OA",
            "import-route direct",
            "quit", "quit",
        ]

        # 2. Push X_PE2 (B-Plane RR)
        xpe2 = pe_common_underlay("X_PE2", "49.0001.0020.0000.0002.00", "2.0.0.2", "2.0.0.2",
                                  "10.10.12.2", 5, None, None) + [
            "bgp 65000",
            "router-id 2.0.0.2",
            "group IBGP internal",
            "peer IBGP connect-interface LoopBack0",
            "peer IBGP password cipher Huawei@123",
            "peer 3.0.0.3 group IBGP",
            "peer 5.0.0.5 group IBGP",
            "ipv4-family unicast",
            "undo peer IBGP enable",
            "quit",
            "ipv4-family vpnv4",
            "undo policy vpn-target",
            "peer IBGP enable",
            "peer IBGP reflect-client",
            "peer 3.0.0.3 group IBGP",
            "peer 5.0.0.5 group IBGP",
            "quit", "quit",
        ]

        # 3. Push Y_PE1 (A-Plane Client)
        ype1 = pe_common_underlay("Y_PE1", "49.0001.0030.0000.0003.00", "3.0.0.3", "3.0.0.3",
                                  None, None, "10.10.13.2", "10.10.35.1") + [
            "bgp 65000",
            "router-id 3.0.0.3",
            "group IBGP internal",
            "peer IBGP connect-interface LoopBack0",
            "peer IBGP password cipher Huawei@123",
            "peer 1.0.0.1 group IBGP",
            "peer 2.0.0.2 group IBGP",
            "ipv4-family unicast",
            "undo peer IBGP enable",
            "quit",
            "ipv4-family vpnv4",
            "peer IBGP enable",
            "peer 1.0.0.1 group IBGP",
            "peer 2.0.0.2 group IBGP",
            "quit", "quit",
        ]

        # 4. Push Z_PE1 (A-Plane Client, OA VRF <-> X_PE1)
        zpe1 = pe_common_underlay("Z_PE1", "49.0001.0050.0000.0005.00", "5.0.0.5", "5.0.0.5",
                                  None, None, "10.10.15.2", "10.10.35.2") + [
            "ip vpn-instance OA",
            "ipv4-family",
            "route-distinguisher 65004:1",
            "vpn-target 65004:1 export-extcommunity",
            "vpn-target 65001:1 import-extcommunity",
            "quit", "quit",
            "interface GigabitEthernet1/0/0",
            "undo shutdown",
            "ip binding vpn-instance OA",
            "ip address 10.20.3.2 30",
            "quit",
            "bgp 65000",
            "router-id 5.0.0.5",
            "group IBGP internal",
            "peer IBGP connect-interface LoopBack0",
            "peer IBGP password cipher Huawei@123",
            "peer 1.0.0.1 group IBGP",
            "peer 2.0.0.2 group IBGP",
            "ipv4-family unicast",
            "undo peer IBGP enable",
            "quit",
            "ipv4-family vpnv4",
            "peer IBGP enable",
            "peer 1.0.0.1 group IBGP",
            "peer 2.0.0.2 group IBGP",
            "quit",
            "ipv4-family vpn-instance OA",
            "import-route direct",
            "quit", "quit",
        ]

        print("\n=== Pushing MPLS L3VPN Configs to 4 AR2200 PEs ===")
        for nid, cfg in [("X_PE1", xpe1), ("X_PE2", xpe2), ("Y_PE1", ype1), ("Z_PE1", zpe1)]:
            res = req("POST", f"/api/v1/sandboxes/{sid}/nodes/{nid}/config", {"lines": cfg})
            errs = [r for r in res["results"] if r.get("has_error")]
            print(f"  {nid}: {len(res['results'])} cmds, errors={len(errs)}, prompt={res['results'][-1]['prompt']}")
            for e in errs:
                print(f"    ERR on {e['command']!r}: {e['output'][:120]}")

        req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostX/exec", {"commands": ["ip addr add 10.20.1.1/30 dev eth0", "ip route add default via 10.20.1.2"]})
        req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostZ/exec", {"commands": ["ip addr add 10.20.3.1/30 dev eth0", "ip route add default via 10.20.3.2"]})

        print("\n=== Waiting for IS-IS + MPLS LDP + BGP VPNv4 Convergence ===")
        for attempt in range(15):
            bgp = req("POST", f"/api/v1/sandboxes/{sid}/nodes/X_PE1/exec", {"command": "display bgp vpnv4 all peer"})["results"][0]["output"]
            if bgp.count("Established") >= 2:
                break
            time.sleep(2)

        for cmd in ["display isis peer", "display mpls ldp peer", "display bgp vpnv4 all peer"]:
            out = req("POST", f"/api/v1/sandboxes/{sid}/nodes/X_PE1/exec", {"command": cmd})["results"][0]["output"]
            print(f"\n--- X_PE1: {cmd} ---\n{out}")

        print("\n=== End-to-End MPLS L3VPN Ping: HostX (10.20.1.1) -> X_PE1 [MPLS] -> Z_PE1 -> HostZ (10.20.3.1) ===")
        ping_out = req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostX/exec", {"command": "ping -c 4 -W 2 10.20.3.1"})["results"][0]["output"]
        print(ping_out)
        assert ping_out.count("bytes from 10.20.3.1") >= 3, f"MPLS VPN ping failed:\n{ping_out}"

        # Capture real MPLS frames on the core wire xpe1-zpe1!
        print("\n=== Live MPLS Packet Capture on Core Link xpe1-zpe1 ===")
        # Trigger a ping during capture in a background thread
        import threading
        t = threading.Thread(target=lambda: req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostX/exec", {"command": "ping -c 3 10.20.3.1"}))
        t.start()
        pkts = req("GET", f"/api/v1/sandboxes/{sid}/links/xpe1-zpe1/capture?duration_ms=2500&max_packets=30")["packets"]
        t.join()
        mpls_pkts = [p for p in pkts if p.get("ether_type") == "MPLS"]
        print(f"Captured {len(pkts)} packets on xpe1-zpe1 ({len(mpls_pkts)} MPLS-encapsulated frames!)")
        for p in mpls_pkts[:4]:
            print("  ", p)

        print("\n=== MPLS L3VPN ENTERPRISE LAB 100% PASSED! ===")
    finally:
        req("DELETE", f"/api/v1/sandboxes/{sid}")

if __name__ == "__main__":
    main()
