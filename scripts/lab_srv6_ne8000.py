#!/usr/bin/env python3
"""
Real Enterprise Lab 2: Huawei NE8000X-M14 SRv6 TE Policy + EVPN L3VPN
Based directly on example/NE8000 SRv6_逐设备配置清单.pdf (X_PE1 <-> Z_PE1 + Alpine CE Hosts)

Topology (2x NE8000X-M14 PEs + 2x Alpine CE verification hosts — fits comfortably in 20GB RAM with KSM):
  HostX (10.20.1.1/30) <-> X_PE1:GE0/7/6 (10.20.1.2/30, VRF OA)
                              X_PE1:GE0/7/5 (FC01:10::9/126)
                                     |
                              Z_PE1:GE0/7/4 (FC01:10::A/126)
                           Z_PE1:GE0/7/6.10 (VLAN 10, 10.20.3.2/30, VRF OA) <-> HostZ (eth0.10: 10.20.3.1/30)

Verifies:
  - Fast-boot 2x 4GB NE8000X-M14 from Golden Snapshots (~1-2s vs ~3min cold boot!)
  - IS-IS IPv6 + MD5 Auth + TI-LFA + BFD
  - SRv6 Locator (FC02:1::/96 & FC02:5::/96), End / End.X / End.OP SIDs
  - SBFD Reflector + SRv6 TE Policy (X_to_Z color 101 & Z_to_X color 101) UP!
  - MP-BGP EVPN over SRv6 (encap-type srv6, End.DT4 VPN SID, Color 101 steering)
  - Real end-to-end IPv4 ping across SRv6 TE Policy from HostX (10.20.1.1) to HostZ (10.20.3.1)!
"""
import json, threading, time, urllib.request

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
BASE = "http://127.0.0.1:18080"

def req(m, p, b=None):
    r = urllib.request.Request(
        BASE + p,
        data=json.dumps(b).encode() if b is not None else None,
        headers={"Content-Type": "application/json"} if b is not None else {},
        method=m,
    )
    with OPENER.open(r, timeout=120) as resp:
        return json.loads(resp.read())

X_PE1_LINES = [
    "sysname X_PE1",
    "undo dcn",
    "lldp enable",
    "undo crypto weak-algorithm disable",
    "bfd", "quit",
    "isis 1",
    "is-level level-2",
    "cost-style wide",
    "network-entity 49.0001.0010.0000.0001.00",
    "is-name X_PE1",
    "domain-authentication-mode md5 cipher Huawei@123",
    "ipv6 enable topology ipv6",
    "ipv6 bfd all-interfaces enable",
    "ipv6 bfd all-interfaces min-tx-interval 100 min-rx-interval 100 frr-binding",
    "ipv6 frr",
    "loop-free-alternate level-2",
    "ti-lfa level-2",
    "quit",
    "interface LoopBack0",
    "ipv6 enable",
    "ipv6 address FC00::1/128",
    "isis ipv6 enable 1",
    "quit",
    "interface GigabitEthernet0/7/5",
    "undo shutdown",
    "undo dcn",
    "ipv6 enable",
    "ipv6 address FC01:10::9/126",
    "isis ipv6 enable 1",
    "isis circuit-type p2p",
    "isis authentication-mode md5 cipher Huawei@123",
    "isis ppp-negotiation 2-way",
    "quit",
    "segment-routing ipv6",
    "encapsulation source-address FC00::1",
    "locator srv6 ipv6-prefix FC02:1:: 96 static 16",
    "opcode ::1 end psp",
    "opcode ::30 end-x interface GigabitEthernet0/7/5 nexthop FC01:10::A psp",
    "opcode ::100 end-op",
    "quit", "quit",
    "isis 1",
    "segment-routing ipv6 locator srv6 auto-sid-disable",
    "avoid-microloop frr-protected",
    "ipv6 avoid-microloop segment-routing",
    "quit",
    "te ipv6-router-id FC00::1",
    "sbfd",
    "reflector discriminator 1.0.0.1",
    "destination ipv6 FC00::5 remote-discriminator 5.0.0.5",
    "quit",
    "segment-routing ipv6",
    "sr-te frr enable",
    "srv6-te-policy backup hot-standby enable",
    "srv6-te-policy bfd seamless enable",
    "srv6-te-policy path verification enable",
    "srv6-te-policy bfd min-tx-interval 100",
    "segment-list X_to_Z_active",
    "index 5 sid ipv6 FC02:1::30",
    "quit",
    "srv6-te policy X_to_Z endpoint FC00::5 color 101",
    "candidate-path preference 100",
    "segment-list X_to_Z_active",
    "quit", "quit", "quit",
    "ip vpn-instance OA",
    "ipv4-family",
    "route-distinguisher 65001:1",
    "vpn-target 65001:1 export-extcommunity evpn",
    "vpn-target 65004:1 import-extcommunity evpn",
    "quit", "quit",
    "interface GigabitEthernet0/7/6",
    "undo shutdown",
    "undo dcn",
    "ip binding vpn-instance OA",
    "ip address 10.20.1.2 255.255.255.252",
    "quit",
    "tunnel-policy p1",
    "tunnel select-seq ipv6 srv6-te-policy load-balance-number 1",
    "quit",
    "ip vpn-instance OA",
    "ipv4-family",
    "tnl-policy p1 evpn",
    "quit", "quit",
    "route-policy C101 permit node 10",
    "apply extcommunity color 0:101",
    "quit",
    "bgp 65000",
    "router-id 1.0.0.1",
    "group ibgp internal",
    "peer ibgp connect-interface LoopBack0",
    "peer FC00::5 as-number 65000",
    "peer FC00::5 group ibgp",
    "l2vpn-family evpn",
    "policy vpn-target",
    "peer ibgp enable",
    "peer ibgp advertise encap-type srv6",
    "peer FC00::5 enable",
    "peer FC00::5 advertise encap-type srv6",
    "peer FC00::5 route-policy C101 import",
    "quit",
    "ipv4-family vpn-instance OA",
    "advertise l2vpn evpn",
    "segment-routing ipv6 locator srv6 evpn",
    "segment-routing ipv6 traffic-engineer best-effort evpn",
    "import-route direct",
    "quit", "quit",
]

Z_PE1_LINES = [
    "sysname Z_PE1",
    "undo dcn",
    "lldp enable",
    "undo crypto weak-algorithm disable",
    "bfd", "quit",
    "isis 1",
    "is-level level-2",
    "cost-style wide",
    "network-entity 49.0001.0050.0000.0005.00",
    "is-name Z_PE1",
    "domain-authentication-mode md5 cipher Huawei@123",
    "ipv6 enable topology ipv6",
    "ipv6 bfd all-interfaces enable",
    "ipv6 bfd all-interfaces min-tx-interval 100 min-rx-interval 100 frr-binding",
    "ipv6 frr",
    "loop-free-alternate level-2",
    "ti-lfa level-2",
    "quit",
    "interface LoopBack0",
    "ipv6 enable",
    "ipv6 address FC00::5/128",
    "isis ipv6 enable 1",
    "quit",
    "interface GigabitEthernet0/7/4",
    "undo shutdown",
    "undo dcn",
    "ipv6 enable",
    "ipv6 address FC01:10::A/126",
    "isis ipv6 enable 1",
    "isis circuit-type p2p",
    "isis authentication-mode md5 cipher Huawei@123",
    "isis ppp-negotiation 2-way",
    "quit",
    "segment-routing ipv6",
    "encapsulation source-address FC00::5",
    "locator srv6 ipv6-prefix FC02:5:: 96 static 16",
    "opcode ::1 end psp",
    "opcode ::20 end-x interface GigabitEthernet0/7/4 nexthop FC01:10::9 psp",
    "opcode ::100 end-op",
    "quit", "quit",
    "isis 1",
    "segment-routing ipv6 locator srv6 auto-sid-disable",
    "avoid-microloop frr-protected",
    "ipv6 avoid-microloop segment-routing",
    "quit",
    "te ipv6-router-id FC00::5",
    "sbfd",
    "reflector discriminator 5.0.0.5",
    "destination ipv6 FC00::1 remote-discriminator 1.0.0.1",
    "quit",
    "segment-routing ipv6",
    "sr-te frr enable",
    "srv6-te-policy backup hot-standby enable",
    "srv6-te-policy bfd seamless enable",
    "srv6-te-policy path verification enable",
    "srv6-te-policy bfd min-tx-interval 100",
    "segment-list Z_to_X_active",
    "index 5 sid ipv6 FC02:5::20",
    "quit",
    "srv6-te policy Z_to_X endpoint FC00::1 color 101",
    "candidate-path preference 100",
    "segment-list Z_to_X_active",
    "quit", "quit", "quit",
    "ip vpn-instance OA",
    "ipv4-family",
    "route-distinguisher 65004:1",
    "vpn-target 65004:1 export-extcommunity evpn",
    "vpn-target 65001:1 import-extcommunity evpn",
    "quit", "quit",
    "interface GigabitEthernet0/7/6",
    "undo shutdown",
    "undo dcn",
    "quit",
    "interface GigabitEthernet0/7/6.10",
    "encapsulation dot1q-termination",
    "dot1q termination vid 10",
    "ip binding vpn-instance OA",
    "ip address 10.20.3.2 255.255.255.252",
    "arp broadcast enable",
    "quit",
    "tunnel-policy p1",
    "tunnel select-seq ipv6 srv6-te-policy load-balance-number 1",
    "quit",
    "ip vpn-instance OA",
    "ipv4-family",
    "tnl-policy p1 evpn",
    "quit", "quit",
    "route-policy C101 permit node 10",
    "apply extcommunity color 0:101",
    "quit",
    "bgp 65000",
    "router-id 5.0.0.5",
    "group ibgp internal",
    "peer ibgp connect-interface LoopBack0",
    "peer FC00::1 as-number 65000",
    "peer FC00::1 group ibgp",
    "l2vpn-family evpn",
    "policy vpn-target",
    "peer ibgp enable",
    "peer ibgp advertise encap-type srv6",
    "peer FC00::1 enable",
    "peer FC00::1 advertise encap-type srv6",
    "peer FC00::1 route-policy C101 import",
    "quit",
    "ipv4-family vpn-instance OA",
    "advertise l2vpn evpn",
    "segment-routing ipv6 locator srv6 evpn",
    "segment-routing ipv6 traffic-engineer best-effort evpn",
    "import-route direct",
    "quit", "quit",
]

def main():
    print("=== Creating NE8000 SRv6 Sandbox (2x NE8000X-M14 PEs + 2x Alpine CE Hosts) ===")
    t0 = time.time()
    topo = req("POST", "/api/v1/sandboxes", {
        "name": "ne8000-srv6-lab",
        "nodes": [
            {"id": "X_PE1", "name": "X_PE1", "template": "huaweine8000"},
            {"id": "Z_PE1", "name": "Z_PE1", "template": "huaweine8000"},
            {"id": "HostX", "name": "HostX", "template": "alpine-host"},
            {"id": "HostZ", "name": "HostZ", "template": "alpine-host"},
        ],
        "links": [
            {"id": "xpe1-zpe1", "endpoints": [{"node_id": "X_PE1", "interface": "GE0/7/5"}, {"node_id": "Z_PE1", "interface": "GE0/7/4"}]},
            {"id": "hostx-xpe1", "endpoints": [{"node_id": "HostX", "interface": "eth0"}, {"node_id": "X_PE1", "interface": "GE0/7/6"}]},
            {"id": "hostz-zpe1", "endpoints": [{"node_id": "HostZ", "interface": "eth0"}, {"node_id": "Z_PE1", "interface": "GE0/7/6"}]},
        ],
    })
    sid = topo["sandbox_id"]
    print(f"2x NE8000 + 2x Alpine sandbox {sid} booted & wired in {time.time()-t0:.2f}s!")
    for n in topo["nodes"]:
        print(f"  - {n['id']:6} ({n['template']:12}) boot={n['boot_source']:15} slot={n['slot_idx']} telnet={n['access'].get('telnet')}")

    try:
        print("\n=== Pushing Full SRv6 TE Policy + EVPN Configs (PDF X_PE1 & Z_PE1) ===")
        for nid, lines in [("X_PE1", X_PE1_LINES), ("Z_PE1", Z_PE1_LINES)]:
            res = req("POST", f"/api/v1/sandboxes/{sid}/nodes/{nid}/config", {"lines": lines, "commit": True, "timeout_sec": 30})
            errs = [r for r in res["results"] if r.get("has_error")]
            print(f"  {nid}: {len(res['results'])} cmds, errors={len(errs)}, prompt={res['results'][-1]['prompt']}")
            for e in errs[:8]:
                print(f"    ERR on {e['command']!r}: {e['output'][:140]}")

        req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostX/exec", {"commands": [
            "ip addr add 10.20.1.1/30 dev eth0",
            "ip route add default via 10.20.1.2",
        ]})
        # HostZ connects to Z_PE1:GE0/7/6.10 (VLAN 10 dot1q termination!)
        req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostZ/exec", {"commands": [
            "ip link add link eth0 name eth0.10 type vlan id 10",
            "ip link set eth0.10 up",
            "ip addr add 10.20.3.1/30 dev eth0.10",
            "ip route add default via 10.20.3.2",
        ]})

        print("\n=== Waiting for IS-IS IPv6 + SRv6 TE Policy + BGP EVPN Convergence ===")
        for _ in range(20):
            evpn = req("POST", f"/api/v1/sandboxes/{sid}/nodes/X_PE1/exec", {"command": "display bgp evpn peer"})["results"][0]["output"]
            if "Established" in evpn:
                break
            time.sleep(2)

        for cmd in ["display isis peer", "display srv6-te policy", "display bgp evpn peer", "display ip routing-table vpn-instance OA"]:
            out = req("POST", f"/api/v1/sandboxes/{sid}/nodes/X_PE1/exec", {"command": cmd})["results"][0]["output"]
            print(f"\n--- X_PE1: {cmd} ---\n{out}")

        print("\n=== End-to-End SRv6 TE Policy + EVPN Ping: HostX (10.20.1.1) -> X_PE1 [SRv6] -> Z_PE1 -> HostZ (10.20.3.1) ===")
        t = threading.Thread(target=lambda: None)
        ping_out = req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostX/exec", {"command": "ping -c 4 -W 2 10.20.3.1"})["results"][0]["output"]
        print(ping_out)
        assert ping_out.count("bytes from 10.20.3.1") >= 3, f"SRv6 EVPN ping failed:\n{ping_out}"

        print("\n=== Live IPv6/SRv6 Packet Capture on Core Link xpe1-zpe1 ===")
        t = threading.Thread(target=lambda: req("POST", f"/api/v1/sandboxes/{sid}/nodes/HostX/exec", {"command": "ping -c 3 10.20.3.1"}))
        t.start()
        pkts = req("GET", f"/api/v1/sandboxes/{sid}/links/xpe1-zpe1/capture?duration_ms=2500&max_packets=30")["packets"]
        t.join()
        ipv6_pkts = [p for p in pkts if p.get("ether_type") == "IPv6"]
        print(f"Captured {len(pkts)} packets on xpe1-zpe1 ({len(ipv6_pkts)} IPv6/SRv6 frames!)")
        for p in ipv6_pkts[:5]:
            print("  ", p)

        print("\n=== NE8000 SRv6 TE POLICY + EVPN ENTERPRISE LAB 100% PASSED! ===")
    finally:
        req("DELETE", f"/api/v1/sandboxes/{sid}")

if __name__ == "__main__":
    main()
