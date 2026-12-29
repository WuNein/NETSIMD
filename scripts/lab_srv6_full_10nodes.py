#!/usr/bin/env python3
"""
Full 10-Device HCIE SRv6 + EVPN L3VPN Lab from `example/NE8000 SRv6_逐设备配置清单.pdf`:
  - 6x Huawei NE8000X-M14 PEs (X_PE1, X_PE2, Y_PE1, Y_PE2, Z_PE1, Z_PE2)
    running in ONE Shared Elastic 5.10.0-ensp Pod on a remote compute worker (e.g. `worker1`)
    with NATIVE real-rack interface numbering `GE0/5/0`, `GE0/5/1`, `GE0/5/2`, `GE0/5/7` (pic_slot=5)!
  - 4x Huawei AR2200 Export CEs (X_Export1, X_Export2, Y_Export1, Z_Export1)
    running from 0.3s baked Golden Snapshots on `local` Ryzen 9,
    cross-host bridged to remote Pod's GE0/5/7 via L2-over-UDP + tc mirred + phy_sim_proto_d!
"""
import json, os, re, subprocess, threading, time, urllib.request

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
BASE = "http://127.0.0.1:18080"
PDF_PATH = os.environ.get("SRV6_CONFIG_PDF", "./srv6_device_configs.pdf")

PE_NODES = ["X_PE1", "X_PE2", "Y_PE1", "Y_PE2", "Z_PE1", "Z_PE2"]
CE_NODES = ["X_Export1", "X_Export2", "Y_Export1", "Z_Export1"]
PE_WORKER = os.environ.get("PE_WORKER", "local")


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


def load_configs_from_pdf():
    """Extract all 10 device configs directly from the user's PDF and map to real GE0/5/x & AR2200 GE0/0/x."""
    txt = subprocess.check_output(["pdftotext", PDF_PATH, "-"], text=True)
    pages = txt.split("\x0c")
    full = "\n".join(l.strip() for pg in pages[2:] for l in pg.splitlines() if l.strip())

    all_devs = PE_NODES + CE_NODES
    parsed = {}
    for i, dev in enumerate(all_devs):
        s = full.find(f"{dev} 设备配置清单")
        e = full.find(f"{all_devs[i+1]} 设备配置清单") if i + 1 < len(all_devs) else len(full)
        chunk = full[s:e]
        acc = chunk.find("验收（")
        if acc != -1:
            chunk = chunk[:acc]
        lines = []
        in_sec = False
        for ln in chunk.splitlines():
            if re.match(r"^[①②③④⑤⑥⑦⑧⑨⑩⑪⑫⑬]", ln):
                in_sec = True
                continue
            if ln.startswith(("NE8000 SRv6", "第 ")):
                continue
            if in_sec and re.match(r"^[a-zA-Z]", ln) and not re.search(r"[\u4e00-\u9fff]", ln):
                lines.append(ln.strip())
        parsed[dev] = lines

    # Translate NE8000 PEs back to real HCIE hardware GE0/5/0, 0/5/1, 0/5/2, 0/5/7!
    pe_if_map = [
        ("GigabitEthernet0/7/3", "GigabitEthernet0/5/0"),
        ("GigabitEthernet0/7/4", "GigabitEthernet0/5/1"),
        ("GigabitEthernet0/7/5", "GigabitEthernet0/5/2"),
        ("GigabitEthernet0/7/6", "GigabitEthernet0/5/7"),
    ]
    for pe in PE_NODES:
        out = []
        for ln in parsed[pe]:
            for old, new in pe_if_map:
                ln = ln.replace(old, new)
            out.append(ln)
        parsed[pe] = out

    # Adapt 4 Export CEs for Huawei AR2200 (VRPv5):
    # - GE0/7/7 -> GE0/0/0, GE0/7/6 -> GE0/0/1
    # - Drop VRPv8-only `undo dcn` & `encapsulation dot1q-termination`
    # - Add `route-distinguisher` inside AR2200 `ip vpn-instance` `ipv4-family` (required by VRPv5!)
    ar_rds = {
        ("Y_Export1", "vpn2"): "65003:2",
        ("Y_Export1", "vpn3"): "65003:3",
        ("Z_Export1", "OA"):   "65004:1",
        ("Z_Export1", "R&D"):  "65004:2",
    }
    for ce in CE_NODES:
        out = []
        cur_vpn = None
        for ln in parsed[ce]:
            if ln in ("undo dcn", "encapsulation dot1q-termination"):
                continue
            ln = ln.replace("GigabitEthernet0/7/7", "GigabitEthernet0/0/0")
            ln = ln.replace("GigabitEthernet0/7/6", "GigabitEthernet0/0/1")
            if ln.startswith("ip vpn-instance "):
                cur_vpn = ln.split()[-1]
            out.append(ln)
            if ln == "ipv4-family" and cur_vpn and (ce, cur_vpn) in ar_rds:
                out.append(f"route-distinguisher {ar_rds[(ce, cur_vpn)]}")
                cur_vpn = None
        parsed[ce] = out

    return parsed


# 9 Backbone links inside remote worker Shared Pod (zero-copy in-kernel veth, native GE0/5/0..2!)
BACKBONE_LINKS = [
    ("lnk_x1_x2", "X_PE1", "GE0/5/0", "X_PE2", "GE0/5/0"),
    ("lnk_y1_y2", "Y_PE1", "GE0/5/0", "Y_PE2", "GE0/5/0"),
    ("lnk_z1_z2", "Z_PE1", "GE0/5/0", "Z_PE2", "GE0/5/0"),
    ("lnk_x1_y1", "X_PE1", "GE0/5/1", "Y_PE1", "GE0/5/1"),
    ("lnk_x1_z1", "X_PE1", "GE0/5/2", "Z_PE1", "GE0/5/1"),
    ("lnk_y1_z1", "Y_PE1", "GE0/5/2", "Z_PE1", "GE0/5/2"),
    ("lnk_x2_y2", "X_PE2", "GE0/5/1", "Y_PE2", "GE0/5/1"),
    ("lnk_x2_z2", "X_PE2", "GE0/5/2", "Z_PE2", "GE0/5/1"),
    ("lnk_y2_z2", "Y_PE2", "GE0/5/2", "Z_PE2", "GE0/5/2"),
]

# 6 Cross-Host CE-to-PE links (local AR2200 GE0/0/0..1 <-> remote worker NE8000 Pod GE0/5/7!)
CE_LINKS = [
    ("lnk_x1_ce", "X_PE1", "GE0/5/7", "X_Export1", "GE0/0/0"),
    ("lnk_x2_ce", "X_PE2", "GE0/5/7", "X_Export2", "GE0/0/0"),
    ("lnk_y1_ce", "Y_PE1", "GE0/5/7", "Y_Export1", "GE0/0/0"),
    ("lnk_y2_ce", "Y_PE2", "GE0/5/7", "Y_Export1", "GE0/0/1"),
    ("lnk_z1_ce", "Z_PE1", "GE0/5/7", "Z_Export1", "GE0/0/0"),
    ("lnk_z2_ce", "Z_PE2", "GE0/5/7", "Z_Export1", "GE0/0/1"),
]


def spawn_wave(sbx_id, specs):
    errs = []
    def one(sp):
        try:
            t0 = time.time()
            n = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes", sp, timeout=900)
            print(f"  + {sp['id']:10s} [{sp['worker']:8s}] driver={n['driver']:9s} rss={n.get('rss_mb',0):4d}MB telnet={n['access'].get('telnet','-')} ({time.time()-t0:.1f}s)", flush=True)
        except Exception as e:
            errs.append((sp["id"], e))
    ths = [threading.Thread(target=one, args=(sp,)) for sp in specs]
    for th in ths: th.start()
    for th in ths: th.join()
    if errs:
        raise RuntimeError(f"Spawn wave errors: {errs}")


def main():
    t_all = time.time()
    cfgs = load_configs_from_pdf()
    print(f"Loaded exact PDF configs for {len(cfgs)} devices (6 NE8000 PEs on native GE0/5/x + 4 AR2200 CEs)!", flush=True)

    sbx = req("POST", "/api/v1/sandboxes", {"name": "hcie-srv6-full-10nodes"})
    sbx_id = sbx["sandbox_id"]
    print(f"Created sandbox {sbx_id}", flush=True)

    keep_alive = os.environ.get("KEEP_ALIVE", "0") == "1"
    succeeded = False
    try:
        print("\n=== 1. Spawning 4x local AR2200 Export CEs (from 0.3s Golden Snapshots) ===")
        spawn_wave(sbx_id, [
            {"id": ce, "name": ce, "template": "huaweiar2200", "worker": "local", "wait_ready": True}
            for ce in CE_NODES
        ])

        print(f"\n=== 2. Spawning ALL 6x {PE_WORKER} NE8000 PEs in 1 Shared Elastic Pod (native GE0/5/0..9, password Huawei@123) ===")
        # Two waves of 3 keep peak boot RAM & CPU contention minimal while booting all 6 in ~2 min on Ryzen 9!
        for wave in (PE_NODES[:3], PE_NODES[3:]):
            spawn_wave(sbx_id, [
                {"id": pe, "name": pe, "template": "huaweine8000", "worker": PE_WORKER, "pic_slot": 5, "wait_ready": True}
                for pe in wave
            ])

        topo = req("GET", f"/api/v1/sandboxes/{sbx_id}/topology")
        pod_ids = {n["meta"].get("pod_id") for n in topo["nodes"] if n["driver"] == "ensp-pod"}
        host_rss = {n["meta"].get("pod_host_rss_mb") for n in topo["nodes"] if n["driver"] == "ensp-pod"}
        print(f"All 6 NE8000s booted in {time.time()-t_all:.1f}s! Shared pod_ids={pod_ids}, {PE_WORKER} Pod Host VmRSS={host_rss} MB!", flush=True)

        print("\n=== 3. Hot-wiring ALL 15 Links (9 In-Pod veth backbone + 6 Cross-Host CE-PE links) ===")
        for lid, a, aif, b, bif in BACKBONE_LINKS + CE_LINKS:
            req("POST", f"/api/v1/sandboxes/{sbx_id}/links", {
                "id": lid,
                "endpoints": [{"node_id": a, "interface": aif}, {"node_id": b, "interface": bif}],
            })
        print(f"All {len(BACKBONE_LINKS)+len(CE_LINKS)} links wired live!", flush=True)

        print("\n=== 4. Pushing FULL HCIE SRv6 + EVPN + eBGP Configs to ALL 10 Devices in Parallel ===")
        push_errs = []
        def push_one(dev):
            t0 = time.time()
            try:
                res = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/{dev}/config", {
                    "lines": cfgs[dev], "commit": True, "timeout_sec": 90,
                }, timeout=300)
                bad = [r for r in res.get("results", []) if r.get("has_error")]
                print(f"  -> {dev:10s} pushed {len(cfgs[dev]):3d} lines in {time.time()-t0:.1f}s (cmd_errors={len(bad)})", flush=True)
                for b in bad[:5]:
                    print(f"     [ERR {dev}] {b['command']!r}: {b['output'][:120]!r}", flush=True)
            except Exception as e:
                push_errs.append((dev, e))
                print(f"  -> {dev:10s} FAILED: {e}", flush=True)

        ths = [threading.Thread(target=push_one, args=(d,)) for d in PE_NODES + CE_NODES]
        for th in ths: th.start()
        for th in ths: th.join()
        if push_errs:
            raise RuntimeError(f"Push config errors: {push_errs}")

        print("\nWaiting 20s for 6-node IS-IS IPv6 + 8 SRv6 TE Policies + EVPN + 6 eBGP CE peers to converge...", flush=True)
        time.sleep(20)

        print("\n================ 5. BACKBONE VERIFICATION (IS-IS, SRv6 TE POLICIES, EVPN) ================")
        for pe in PE_NODES:
            r = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/{pe}/exec", {
                "commands": ["display isis peer", "display srv6-te policy | include Policy Name|Policy State|Path State|List State|BFD State", "display bgp evpn peer"],
                "timeout_sec": 30,
            })
            print(f"\n--- {pe} ---")
            for item in r["results"]:
                print(item["output"])

        print("\n================ 6. TRACERT SRv6 TE POLICY (X_PE1 -> Z_PE1 end-op FC02:5::100) ================")
        tr = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/X_PE1/exec", {
            "commands": ["tracert srv6-te policy policy-name X_to_Z end-op FC02:5::100 -a FC00::1"],
            "timeout_sec": 30,
        })
        print(tr["results"][0]["output"])

        print("\n================ 7. REAL END-TO-END CE-TO-CE PING (AR2200 -> 6x NE8000 SRv6 EVPN -> AR2200) ================")
        ce_tests = [
            ("X_Export1", "display bgp peer", "ping -c 4 -a 10.1.1.1 10.3.101.254"),
            ("X_Export2", "display bgp peer", "ping -c 4 -a 10.1.2.1 10.3.101.254"),
            ("Y_Export1", "display bgp vpnv4 all peer", "ping -vpn-instance vpn2 -c 4 -a 10.2.1.254 10.3.101.254"),
            ("Y_Export1", "ping -vpn-instance vpn3 -c 4 -a 10.2.2.254 10.3.99.254", "ping -vpn-instance vpn3 -c 4 -a 10.2.2.254 10.3.100.254"),
            ("Z_Export1", "display bgp vpnv4 all peer", "ping -vpn-instance OA -c 4 -a 10.3.101.254 10.1.1.1"),
        ]
        for ce, c1, c2 in ce_tests:
            r = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/{ce}/exec", {"commands": [c1, c2], "timeout_sec": 30})
            print(f"\n--- {ce} ---")
            for item in r["results"]:
                print(f"$ {item['command']}\n{item['output']}")

        print(f"\n================ 8. BONUS: 15ms SBFD STRESS TEST ON 6-NODE {PE_WORKER} POD (X_to_Z Primary + 3-Hop Backup!) ================")
        req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/X_PE1/config", {
            "lines": ["segment-routing ipv6", "srv6-te-policy bfd min-tx-interval 15", "quit"],
            "commit": True, "timeout_sec": 30,
        })
        time.sleep(20)
        bfd15 = req("POST", f"/api/v1/sandboxes/{sbx_id}/nodes/X_PE1/exec", {
            "commands": ["display srv6-te policy", "display bfd session all verbose"],
            "timeout_sec": 30,
        })
        for item in bfd15["results"]:
            print(item["output"])

        print("\n================ 9. LIVE 10-DEVICE TOPOLOGY (ASCII) ================")
        print(req("GET", f"/api/v1/sandboxes/{sbx_id}/topology?format=ascii", raw=True).decode())
        topo_final = req("GET", f"/api/v1/sandboxes/{sbx_id}/topology")
        print("\n================ 10. DEVICE ACCESS TABLE (Password: Huawei@123) ================")
        for n in sorted(topo_final["nodes"], key=lambda x: x["id"]):
            print(f"  {n['id']:12s} [{n['worker']:8s}] driver={n['driver']:9s} telnet={n['access'].get('telnet','-')} rss={n.get('rss_mb',0)}MB")
        print(f"\nTOTAL ELAPSED: {time.time()-t_all:.1f}s (sandbox_id={sbx_id})")
        succeeded = True
    finally:
        if keep_alive and succeeded:
            print(f"\nKEEP_ALIVE=1: Sandbox {sbx_id} left RUNNING for interactive Telnet/API use!")
        else:
            print(f"\nCleaning up sandbox {sbx_id}...")
            try:
                req("DELETE", f"/api/v1/sandboxes/{sbx_id}")
            except Exception as e:
                print("cleanup warning:", e)


if __name__ == "__main__":
    main()
