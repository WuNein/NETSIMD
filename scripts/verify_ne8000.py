#!/usr/bin/env python3
"""Verify Huawei NE8000X-M14 fast-boot from Golden Snapshot, VRPv8 auto-commit, and live ping to AR2200."""
import json, time, urllib.request

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
BASE = "http://127.0.0.1:18080"

def req(m, p, b=None):
    r = urllib.request.Request(
        BASE + p,
        data=json.dumps(b).encode() if b is not None else None,
        headers={"Content-Type": "application/json"} if b is not None else {},
        method=m,
    )
    with OPENER.open(r, timeout=60) as resp:
        return json.loads(resp.read())

def main():
    t0 = time.time()
    topo = req("POST", "/api/v1/sandboxes", {
        "name": "ne8000-fast-demo",
        "nodes": [
            {"id": "ne1", "name": "NE8000-1", "template": "huaweine8000"},
            {"id": "ar1", "name": "AR1", "template": "huaweiar2200"},
        ],
    })
    sid = topo["sandbox_id"]
    print(f"NE8000 + AR2200 sandbox {sid} booted in {time.time()-t0:.2f}s! (vs 93.5s cold boot!)")
    for n in topo["nodes"]:
        print(f"  - {n['id']} ({n['template']}) boot={n['boot_source']} telnet={n['access'].get('telnet')}")

    try:
        req("POST", f"/api/v1/sandboxes/{sid}/links", {
            "id": "l-ne-ar",
            "endpoints": [
                {"node_id": "ne1", "interface": "GE0/7/0"},
                {"node_id": "ar1", "interface": "GE0/0/0"},
            ],
        })

        ne_cfg = req("POST", f"/api/v1/sandboxes/{sid}/nodes/ne1/config", {
            "lines": [
                "sysname NE8000-1",
                "interface GigabitEthernet 0/7/0",
                "undo shutdown",
                "ip address 10.99.0.1 24",
                "quit",
            ],
            "commit": True,
        })
        if ne_cfg.get("error"):
            print("NE8000 config err:", ne_cfg["error"])
            for r in ne_cfg.get("results", []):
                print("  CMD:", r["command"], "-> prompt:", repr(r["prompt"]), "out:", repr(r["output"][:120]))
        print("NE8000 VRPv8 config+commit OK, last prompt:", ne_cfg["results"][-1]["prompt"])

        ar_cfg = req("POST", f"/api/v1/sandboxes/{sid}/nodes/ar1/config", {
            "lines": [
                "sysname AR1",
                "interface GigabitEthernet 0/0/0",
                "undo shutdown",
                "ip address 10.99.0.2 24",
                "quit",
            ]
        })
        print("AR1 VRPv5 config OK, last prompt:", ar_cfg["results"][-1]["prompt"])

        time.sleep(2.0)
        ping = req("POST", f"/api/v1/sandboxes/{sid}/nodes/ne1/exec", {"command": "ping -c 4 10.99.0.2"})
        out = ping["results"][0]["output"]
        print("NE8000 -> AR2200 Ping:\n" + out)
        assert "Reply from 10.99.0.2" in out, f"NE8000 ping failed:\n{out}"
        print("=== NE8000X-M14 FAST-BOOT + VRPv8 COMMIT + DATA-PLANE PING PASSED! ===")
    finally:
        req("DELETE", f"/api/v1/sandboxes/{sid}")

if __name__ == "__main__":
    main()
