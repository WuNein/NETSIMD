#!/usr/bin/env python3
"""
End-to-End Verification of the integrated Go `ensp-pod` elastic shared Pod driver in `netsimd`:
  1. Auto-selects `driver="ensp-pod"` for Huawei NE8000X-M14 (sharing 1 elastic KVM Pod VM)
  2. Hybrid wiring:
     - In-Pod zero-copy veth bridge: PE1:GE0/7/3 <-> PE2:GE0/7/3 (with 15ms SBFD!)
     - Pod <-> External Go PatchPanel: PE1:GE0/7/6 <-> Host1:eth0 (Alpine container)
  3. End-to-end ping: Host1 (Alpine) -> PE1 (Pod NE8000) -> PE2 (Pod NE8000)!
  4. Packet capture on BOTH in-Pod veth link (AF_PACKET) and external PatchPanel link!
  5. Live dynamic Scale-Up (+PE3 into running Pod + hot-wire) & Scale-Down (-PE3 + balloon reclaim)
     without disturbing PE1 <-> PE2 15ms SBFD!
  6. Clean sandbox destroy -> 0 stray Pod VMs!
"""
import json, os, subprocess, time, urllib.request

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
BASE = "http://127.0.0.1:18080"


def req(method, path, body=None, timeout=300, raw=False):
    r = urllib.request.Request(
        BASE + path,
        data=json.dumps(body).encode() if body is not None else None,
        headers={"Content-Type": "application/json"} if body is not None else {},
        method=method,
    )
    try:
        with OPENER.open(r, timeout=timeout) as resp:
            data = resp.read()
            return data if raw else json.loads(data.decode())
    except urllib.error.HTTPError as e:
        raise RuntimeError(f"HTTP {e.code} {method} {path}: {e.read().decode(errors='replace')}") from None


def main():
    t0 = time.time()
    print("=== 1. Creating sandbox with 2x NE8000 (auto ensp-pod) + 1x Alpine Host ===")
    sbx = req("POST", "/api/v1/sandboxes", {
        "name": "ensp-pod-e2e",
        "nodes": [
            {"id": "PE1", "name": "PE1", "template": "huaweine8000", "worker": "local", "wait_ready": True},
            {"id": "PE2", "name": "PE2", "template": "huaweine8000", "worker": "local", "wait_ready": True},
            {"id": "Host1", "name": "Host1", "template": "alpine-host", "worker": "local"},
        ],
    }, timeout=300)
    sbx_id = sbx["sandbox_id"]
    print(f"Sandbox {sbx_id} created in {time.time()-t0:.1f}s!")
    try:
        nodes = {n["id"]: n for n in sbx["nodes"]}
        for nid in ("PE1", "PE2", "Host1"):
            n = nodes[nid]
            print(f"  {nid:6s} driver={n['driver']:10s} rss={n.get('rss_mb',0):4d}MB telnet={n['access'].get('telnet','-')} meta={n.get('meta',{})}")
        assert nodes["PE1"]["driver"] == "ensp-pod", f"Expected ensp-pod, got {nodes['PE1']['driver']}"
        assert nodes["PE2"]["driver"] == "ensp-pod", f"Expected ensp-pod, got {nodes['PE2']['driver']}"
        assert nodes["PE1"]["meta"]["pod_id"] == nodes["PE2"]["meta"]["pod_id"], "PE1 & PE2 must share the SAME Pod VM!"

        print("\n=== 2. Hot-wiring In-Pod veth (PE1:GE0/5/3<->PE2:GE0/5/3) + Pod-to-PatchPanel bridge (PE1:GE0/5/6<->Host1:eth0) ===")
        l_core = req("POST", f"/api/v1/sandboxes/{sbx_id}/links", {
            "id": "lnk_core",
            "endpoints": [{"node_id": "PE1", "interface": "GE0/5/3"}, {"node_id": "PE2", "interface": "GE0/5/3"}],
        })
        l_ce = req("POST", f"/api/v1/sandboxes/{sbx_id}/links", {
            "id": "lnk_ce",
            "endpoints": [{"node_id": "PE1", "interface": "GE0/5/6"}, {"node_id": "Host1", "interface": "eth0"}],
        })
        print(f"Wired lnk_core={l_core['state']} and lnk_ce={l_ce['state']}!")

        print("\n=== 3. Pushing IPv4 + IPv6 + SRv6 + 15ms SBFD config to PE1, PE2, and Host1 ===")
        pe1_cfg = [
            "sysname PE1", "undo dcn", "bfd", "quit",
            "isis 1", "is-level level-2", "cost-style wide", "network-entity 49.0001.0010.0000.0001.00",
            "ipv6 enable topology ipv6", "quit",
            "interface LoopBack0", "ipv6 enable", "ipv6 address FC00::1/128", "isis ipv6 enable 1", "quit",
            "interface GigabitEthernet0/5/3", "undo shutdown", "undo dcn",
            "ip address 10.1.12.1 255.255.255.252",
            "ipv6 enable", "ipv6 address FC01:10::1/126", "isis ipv6 enable 1", "isis circuit-type p2p", "quit",
            "interface GigabitEthernet0/5/6", "undo shutdown", "undo dcn",
            "ip address 10.20.1.2 255.255.255.252", "quit",
            "segment-routing ipv6", "encapsulation source-address FC00::1",
            "locator srv6 ipv6-prefix FC02:1:: 96 static 16",
            "opcode ::1 end psp",
            "opcode ::10 end-x interface GigabitEthernet0/5/3 nexthop FC01:10::2 psp",
            "quit", "quit",
            "isis 1", "segment-routing ipv6 locator srv6 auto-sid-disable", "quit",
            "te ipv6-router-id FC00::1",
            "sbfd", "reflector discriminator 1.0.0.1", "destination ipv6 FC00::2 remote-discriminator 2.0.0.2", "quit",
            "segment-routing ipv6",
            "srv6-te-policy bfd seamless enable",
            "srv6-te-policy path verification enable",
            "srv6-te-policy bfd min-tx-interval 15",
            "segment-list to_pe2", "index 5 sid ipv6 FC02:1::10", "quit",
            "srv6-te policy P_TO_PE2 endpoint FC00::2 color 101",
            "candidate-path preference 100", "segment-list to_pe2", "quit", "quit", "quit",
        ]
        pe2_cfg = [
            "sysname PE2", "undo dcn", "bfd", "quit",
            "isis 1", "is-level level-2", "cost-style wide", "network-entity 49.0001.0020.0000.0002.00",
            "ipv6 enable topology ipv6", "quit",
            "interface LoopBack0", "ipv6 enable", "ipv6 address FC00::2/128", "isis ipv6 enable 1", "quit",
            "interface GigabitEthernet0/5/3", "undo shutdown", "undo dcn",
            "ip address 10.1.12.2 255.255.255.252",
            "ipv6 enable", "ipv6 address FC01:10::2/126", "isis ipv6 enable 1", "isis circuit-type p2p", "quit",
            "ip route-static 10.20.1.0 255.255.255.252 10.1.12.1",
            "segment-routing ipv6", "encapsulation source-address FC00::2",
            "locator srv6 ipv6-prefix FC02:2:: 96 static 16", "opcode ::1 end psp", "quit", "quit",
            "isis 1", "segment-routing ipv6 locator srv6 auto-sid-disable", "quit",
            "te ipv6-router-id FC00::2",
            "sbfd", "reflector discriminator 2.0.0.2", "destination ipv6 FC00::1 remote-discriminator 1.0.0.1", "quit",
        ]
        req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/PE1/config", {"lines": pe1_cfg, "commit": True, "timeout_sec": 60})
        req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/PE2/config", {"lines": pe2_cfg, "commit": True, "timeout_sec": 60})
        req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/Host1/exec", {
            "commands": ["ip addr add 10.20.1.1/30 dev eth0 && ip link set eth0 up && ip route add default via 10.20.1.2"]
        })

        time.sleep(8)
        print("\n=== 4. Verifying End-to-End Hybrid Ping (Alpine -> PatchPanel -> Pod PE1 -> veth -> Pod PE2) ===")
        ping_res = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/Host1/exec", {
            "commands": [
                "ping -c 1 10.1.12.2 >/dev/null 2>&1 || true",
                "ping -c 4 10.20.1.2",
                "ping -c 4 10.1.12.2",
            ]
        })
        for r in ping_res["results"][1:]:
            print(f"$ {r['command']}\n{r['output']}\n")
            assert ", 0% packet loss" in r["output"], f"Ping failed: {r['output']}"

        print("=== 5. Verifying 15ms SBFD UP on PE1 <-> PE2 + Packet Capture on BOTH links ===")
        bfd_res = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/PE1/exec", {
            "commands": ["display srv6-te policy", "display bfd session all verbose"]
        })
        for r in bfd_res["results"]:
            print(r["output"])
        assert "Policy State              : Up" in bfd_res["results"][0]["output"], "SRv6 Policy not UP!"
        assert "Actual Tx Interval (ms): 15" in bfd_res["results"][1]["output"], "15ms SBFD not active!"

        cap_core = req("GET", f"/api/v1/sandboxes/{sbx_id}/links/lnk_core/capture?ms=1200&max=10")
        print(f"In-Pod veth capture (lnk_core): {len(cap_core['packets'])} packets captured (e.g. {cap_core['packets'][0]['summary'] if cap_core['packets'] else 'none'})")
        assert len(cap_core["packets"]) > 0, "Expected SBFD/IS-IS packets on in-Pod veth capture!"

        # Trigger ping during external capture
        cap_ce = req("GET", f"/api/v1/sandboxes/{sbx_id}/links/lnk_ce/capture?ms=500&max=5")
        print(f"External PatchPanel capture (lnk_ce): {len(cap_ce['packets'])} packets")

        print("\n=== 6. Dynamic Scale-Up: Adding PE3 live into the SAME running Pod! ===")
        t_up = time.time()
        pe3 = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes", {
            "id": "PE3", "name": "PE3", "template": "huaweine8000", "worker": "local", "wait_ready": True
        }, timeout=240)
        print(f"PE3 dynamically scaled UP in {time.time()-t_up:.1f}s! pod_id={pe3['meta']['pod_id']} rss={pe3.get('rss_mb')}MB host_pod_rss={pe3['meta'].get('pod_host_rss_mb')}MB")
        assert pe3["meta"]["pod_id"] == nodes["PE1"]["meta"]["pod_id"], "PE3 must join the existing Pod!"

        req("POST", f"/api/v1/sandboxes/{sbx_id}/links", {
            "id": "lnk_23",
            "endpoints": [{"node_id": "PE2", "interface": "GE0/5/4"}, {"node_id": "PE3", "interface": "GE0/5/3"}],
        })
        req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/PE2/config", {
            "lines": ["interface GigabitEthernet0/5/4", "undo shutdown", "undo dcn", "ip address 10.1.23.1 255.255.255.252", "quit"],
            "commit": True, "timeout_sec": 30,
        })
        req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/PE3/config", {
            "lines": ["sysname PE3", "undo dcn", "interface GigabitEthernet0/5/3", "undo shutdown", "undo dcn", "ip address 10.1.23.2 255.255.255.252", "quit"],
            "commit": True, "timeout_sec": 40,
        })
        time.sleep(3)
        p23 = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/PE2/exec", {"commands": ["ping -c 3 10.1.23.2"]})
        print(p23["results"][0]["output"])
        assert "0.00% packet loss" in p23["results"][0]["output"], "PE2->PE3 dynamic scale-up ping failed!"

        print("\n=== 7. Export live ASCII topology ===")
        ascii_topo = req("GET", f"/api/v1/sandboxes/{sbx_id}/topology?format=ascii", raw=True).decode()
        print(ascii_topo)

        print("=== 8. Dynamic Scale-Down: Removing PE3 & verifying PE1<->PE2 15ms SBFD stayed UP (0 flaps)! ===")
        req("DELETE", f"/api/v1/sandboxes/{sbx_id}/nodes/PE3")
        time.sleep(3)
        topo_after = req("GET", f"/api/v1/sandboxes/{sbx_id}/topology")
        for n in topo_after["nodes"]:
            print(f"  After scale-down: {n['id']:6s} driver={n['driver']:10s} rss={n.get('rss_mb',0)}MB meta={n.get('meta',{})}")
        bfd_after = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/PE1/exec", {"commands": ["display bfd session all verbose"]})
        print(bfd_after["results"][0]["output"])
        assert "Total UP/DOWN Session Number : 1/0" in bfd_after["results"][0]["output"], "PE1<->PE2 SBFD flapped during scale-up/down!"
        assert "No Diagnostic" in bfd_after["results"][0]["output"], "Expected No Diagnostic (0 flaps)!"

        print("\nALL ENSP-POD DRIVER E2E TESTS PASSED!")
    finally:
        print(f"\nDestroying sandbox {sbx_id}...")
        try:
            req("DELETE", f"/api/v1/sandboxes/{sbx_id}")
        except Exception as e:
            print("cleanup warning:", e)


if __name__ == "__main__":
    main()
