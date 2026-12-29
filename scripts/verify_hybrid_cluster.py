#!/usr/bin/env python3
"""
Hybrid Multi-Vendor Multi-Host Cluster Verification!
  - Local Host: Alpine Host + Huawei AR2200 (VRPv5)
  - Remote Worker ($NETSIM_REMOTE_URL): Cisco vIOS (IOS 15.9)
  - Scheduler: worker="auto" automatically places AR2200+Alpine locally & Cisco vIOS on remote worker!
  - Wiring: Automatic cross-host L2 UDP tunnel between Local Huawei AR2200 and Remote Cisco vIOS!
  - Routing: Live Huawei <-> Cisco OSPF Area 0 interop + End-to-End Ping + Live PCAP Stream + Remote Telnet!
"""
import json, os, socket, struct, threading, time, urllib.request

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
LOCAL = os.environ.get("NETSIM_URL", "http://127.0.0.1:18080")
REMOTE = os.environ.get("NETSIM_REMOTE_URL", "http://10.0.0.20:18080")

def req(base, m, p, b=None):
    r = urllib.request.Request(
        base + p,
        data=json.dumps(b).encode() if b is not None else None,
        headers={"Content-Type": "application/json"} if b is not None else {},
        method=m,
    )
    with OPENER.open(r, timeout=240) as resp:
        return json.loads(resp.read())

def main():
    print("=== 1. Cluster Worker Discovery ===")
    workers = req(LOCAL, "GET", "/api/v1/workers")["workers"]
    for w in workers:
        print(f"  - worker={w['name']:10} host={w['hostname']:12} ip={w['tunnel_ip']:15} cpu={w['cpu_cores']} ram_avail={w['ram_avail_mb']}MB ready_tpls={len(w['ready_templates'])}")
    assert len(workers) >= 2 and all(w["online"] for w in workers)

    print("\n=== 2. Ensure Cisco vIOS Golden Snapshot on remote worker ===")
    rpool = req(REMOTE, "GET", "/api/v1/pool")
    if not rpool.get("vios", {}).get("golden_slots"):
        t_b = time.time()
        baked = req(REMOTE, "POST", "/api/v1/pool/bake", {"template": "vios", "slots": 1, "timeout_sec": 180})
        print(f"Baked Cisco vIOS on remote worker in {time.time()-t_b:.1f}s:", baked)
    else:
        print("Remote worker already has Cisco vIOS golden snapshot!")

    print("\n=== 3. Create Unified Hybrid Multi-Vendor Sandbox (AUTO-SCHEDULING!) ===")
    t0 = time.time()
    topo = req(LOCAL, "POST", "/api/v1/sandboxes", {
        "name": "hybrid-huawei-cisco-ospf",
        "nodes": [
            {"id": "LocalHost",  "name": "LocalHost",  "template": "alpine-host",  "worker": "auto"},
            {"id": "HuaweiAR1",  "name": "HuaweiAR1",  "template": "huaweiar2200", "worker": "auto"},
            {"id": "CiscoR2",    "name": "CiscoR2",    "template": "vios",         "worker": "auto"},
        ],
        "links": [
            {"id": "l-local", "endpoints": [{"node_id": "LocalHost", "interface": "eth0"},    {"node_id": "HuaweiAR1", "interface": "GE0/0/1"}]},
            {"id": "l-xhost", "endpoints": [{"node_id": "HuaweiAR1", "interface": "GE0/0/0"}, {"node_id": "CiscoR2",   "interface": "0"}]},
        ],
    })
    sid = topo["sandbox_id"]
    print(f"Hybrid Huawei(local) + Cisco(remote) sandbox {sid} ready in {time.time()-t0:.2f}s!")
    for n in topo["nodes"]:
        print(f"  - {n['id']:10} worker={n['worker']:9} vendor={n['vendor']:12} boot={n['boot_source']:15} telnet={n['access'].get('telnet')}")

    try:
        print("\n=== 4. Push Huawei VRP OSPF (Local) + Cisco IOS OSPF (Remote 58) ===")
        r1 = req(LOCAL, "POST", f"/api/v1/sandboxes/{sid}/nodes/HuaweiAR1/config", {
            "lines": [
                "sysname HuaweiAR1",
                "interface GigabitEthernet0/0/0", "ip address 10.88.0.1 30", "undo shutdown", "quit",
                "interface GigabitEthernet0/0/1", "ip address 10.88.1.1 24", "undo shutdown", "quit",
                "ospf 1 router-id 1.1.1.1", "area 0",
                "network 10.88.0.0 0.0.0.3",
                "network 10.88.1.0 0.0.0.255",
                "quit", "quit",
            ]
        })
        r2 = req(LOCAL, "POST", f"/api/v1/sandboxes/{sid}/nodes/CiscoR2/config", {
            "lines": [
                "hostname CiscoR2",
                "interface GigabitEthernet0/0", "ip address 10.88.0.2 255.255.255.252", "no shutdown", "exit",
                "interface Loopback0", "ip address 10.88.2.2 255.255.255.0", "ip ospf network point-to-point", "exit",
                "router ospf 1", "router-id 2.2.2.2",
                "network 10.88.0.0 0.0.0.3 area 0",
                "network 10.88.2.0 0.0.0.255 area 0",
                "exit",
            ]
        })
        print("HuaweiAR1 prompt:", r1["results"][-1]["prompt"], "| CiscoR2 prompt:", r2["results"][-1]["prompt"])

        req(LOCAL, "POST", f"/api/v1/sandboxes/{sid}/nodes/LocalHost/exec", {
            "commands": ["ip addr add 10.88.1.10/24 dev eth0", "ip route add default via 10.88.1.1"]
        })

        print("\n=== 5. Wait for Cross-Host Huawei <-> Cisco OSPF Full Adjacency ===")
        for _ in range(25):
            ospf = req(LOCAL, "POST", f"/api/v1/sandboxes/{sid}/nodes/CiscoR2/exec", {"command": "show ip ospf neighbor"})["results"][0]["output"]
            if "FULL" in ospf:
                print("--- CiscoR2 (on remote worker): show ip ospf neighbor ---\n" + ospf)
                time.sleep(4)  # wait for SPF FIB install on both Huawei & Cisco
                break
            time.sleep(2)

        print("\n=== 6. Cross-Host Ping: LocalHost -> HuaweiAR1 -> [UDP L2 Tunnel] -> CiscoR2 (remote) ===")
        ping_out = req(LOCAL, "POST", f"/api/v1/sandboxes/{sid}/nodes/LocalHost/exec", {
            "command": "ping -c 4 -W 2 10.88.2.2"
        })["results"][0]["output"]
        print(ping_out)
        assert ping_out.count("bytes from 10.88.2.2") >= 3, f"Cross-host ping failed:\n{ping_out}"

        print("\n=== 7. Verify Live Streaming PCAP (/capture/stream) on Cross-Host Wire ===")
        stream_bytes = bytearray()
        def read_stream():
            with OPENER.open(LOCAL + f"/api/v1/sandboxes/{sid}/links/l-xhost/capture/stream", timeout=5) as resp:
                chunk = resp.read(200)
                stream_bytes.extend(chunk)
        th = threading.Thread(target=read_stream)
        th.start()
        time.sleep(0.3)
        req(LOCAL, "POST", f"/api/v1/sandboxes/{sid}/nodes/LocalHost/exec", {"command": "ping -c 2 10.88.2.2"})
        th.join(timeout=4)
        magic = struct.unpack("<I", stream_bytes[:4])[0]
        print(f"Live PCAP stream OK: magic=0x{magic:08x}, received={len(stream_bytes)} bytes")
        assert magic == 0xa1b2c3d4 and len(stream_bytes) > 40

        print("\n=== 8. Verify Direct Telnet to Remote CiscoR2 ===")
        rtel = next(n["access"]["telnet"] for n in topo["nodes"] if n["id"] == "CiscoR2")
        host, port = rtel.split(":")
        with socket.create_connection((host, int(port)), timeout=3) as s:
            s.settimeout(1.5)
            s.sendall(b"\r\n")
            time.sleep(0.3)
            txt = s.recv(4096).decode(errors="replace")
            print(f"Direct remote Telnet {rtel} OK! Tail: {txt.strip().splitlines()[-1]!r}")

        print("\n=== HYBRID HUAWEI(LOCAL) + CISCO(REMOTE58) OSPF + LIVE PCAP 100% PASSED! ===")
    finally:
        req(LOCAL, "DELETE", f"/api/v1/sandboxes/{sid}")

if __name__ == "__main__":
    main()
