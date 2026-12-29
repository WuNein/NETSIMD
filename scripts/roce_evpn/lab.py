#!/usr/bin/env python3
"""
RoCEv2 SONiC EVPN-VXLAN Fabric V2 (Hardware Mellanox ConnectX-4 Lx Offload)

Topology (faithful reproduction of EVE-NG RoCEv2 SONiC EVPN-VXLAN Fabric V2,
upgraded from Soft-RoCE RXE to 4x real Mellanox mlx5_ib hardware SR-IOV VFs):

  Spine1 (AS 65000, Lo0 10.45.255.1)   Spine2 (AS 65000, Lo0 10.45.255.2)
       |  Ethernet0        Ethernet4 |   | Ethernet0         Ethernet4  |
       +---------+      +------------+---+---------+       +------------+
                 |      |            |             |       |
            Leaf1 (AS 65101, VTEP 10.45.255.11)   Leaf2 (AS 65102, VTEP 10.45.255.12)
             | Ethernet8       Ethernet12 |        | Ethernet8        Ethernet12 |
           RDMA-A (zctap101)  RDMA-B (zctap102)  RDMA-C (zctap103)  RDMA-D (zctap104)
           10.45.100.2/24     10.45.200.2/24     10.45.100.3/24     10.45.200.3/24
           VLAN 100 / 10100   VLAN 200 / 10200   VLAN 100 / 10100   VLAN 200 / 10200
           mlx5_2 (roce-a)    mlx5_3 (roce-b)    mlx5_4 (roce-c)    mlx5_5 (roce-d)

Usage:
  sudo bash hw_setup.sh up
  python3 lab.py up          # Create sandbox + wait boot + configure Underlay & Overlay
  python3 lab.py configure   # Re-apply Underlay + Overlay config to running sandbox
  python3 lab.py verify      # Run ICMP + real mlx5_ib RoCEv2 benchmarks across all 3 paths
  python3 lab.py failover    # Live Spine link-cut BFD failover + isolation + hot-rewire
  python3 lab.py status      # Show sandbox nodes, BGP/BFD/EVPN summary
  python3 lab.py down        # Destroy sandbox (run `sudo bash hw_setup.sh down` to release VFs)
"""

import argparse
import base64
import json
import re
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request

API_BASE = "http://127.0.0.1:18080/api/v1"
SANDBOX_ID = "roce-evpn-v2"
ANYCAST_MAC = "02:00:00:45:ff:01"

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))

UNDERLAY = {
    "Spine1": {
        "asn": 65000, "lo0": "10.45.255.1", "is_spine": True,
        "intfs": [("Ethernet0", "10.45.0.1/30"), ("Ethernet4", "10.45.0.5/30")],
        "peers": [("10.45.0.2", 65101), ("10.45.0.6", 65102)],
    },
    "Spine2": {
        "asn": 65000, "lo0": "10.45.255.2", "is_spine": True,
        "intfs": [("Ethernet0", "10.45.0.9/30"), ("Ethernet4", "10.45.0.13/30")],
        "peers": [("10.45.0.10", 65101), ("10.45.0.14", 65102)],
    },
    "Leaf1": {
        "asn": 65101, "lo0": "10.45.255.11", "is_spine": False, "rmac": "02:45:ff:00:00:11",
        "intfs": [("Ethernet0", "10.45.0.2/30"), ("Ethernet4", "10.45.0.10/30")],
        "peers": [("10.45.0.1", 65000), ("10.45.0.9", 65000)],
    },
    "Leaf2": {
        "asn": 65102, "lo0": "10.45.255.12", "is_spine": False, "rmac": "02:45:ff:00:00:12",
        "intfs": [("Ethernet0", "10.45.0.6/30"), ("Ethernet4", "10.45.0.14/30")],
        "peers": [("10.45.0.5", 65000), ("10.45.0.13", 65000)],
    },
}

SANDBOX_SPEC = {
    "id": SANDBOX_ID,
    "name": "RoCEv2-SONiC-EVPN-VXLAN-Fabric-V2",
    "nodes": [
        {"id": "Spine1", "name": "Spine1", "template": "sonic-vs", "cpu": 2, "ram": 3072, "ethernet": 5, "fast_boot": False},
        {"id": "Spine2", "name": "Spine2", "template": "sonic-vs", "cpu": 2, "ram": 3072, "ethernet": 5, "fast_boot": False},
        {"id": "Leaf1",  "name": "Leaf1",  "template": "sonic-vs", "cpu": 2, "ram": 3072, "ethernet": 5, "fast_boot": False},
        {"id": "Leaf2",  "name": "Leaf2",  "template": "sonic-vs", "cpu": 2, "ram": 3072, "ethernet": 5, "fast_boot": False},
    ],
    "externals": [
        {"id": "RDMA-A", "name": "RDMA-A", "kind": "tap_bridge", "tap_name": "zctap101", "bridge_name": ""},
        {"id": "RDMA-B", "name": "RDMA-B", "kind": "tap_bridge", "tap_name": "zctap102", "bridge_name": ""},
        {"id": "RDMA-C", "name": "RDMA-C", "kind": "tap_bridge", "tap_name": "zctap103", "bridge_name": ""},
        {"id": "RDMA-D", "name": "RDMA-D", "kind": "tap_bridge", "tap_name": "zctap104", "bridge_name": ""},
    ],
    "links": [
        {"id": "l-s1-l1", "type": "p2p", "endpoints": [{"node_id": "Spine1", "interface": "Ethernet0"}, {"node_id": "Leaf1", "interface": "Ethernet0"}]},
        {"id": "l-s1-l2", "type": "p2p", "endpoints": [{"node_id": "Spine1", "interface": "Ethernet4"}, {"node_id": "Leaf2", "interface": "Ethernet0"}]},
        {"id": "l-s2-l1", "type": "p2p", "endpoints": [{"node_id": "Spine2", "interface": "Ethernet0"}, {"node_id": "Leaf1", "interface": "Ethernet4"}]},
        {"id": "l-s2-l2", "type": "p2p", "endpoints": [{"node_id": "Spine2", "interface": "Ethernet4"}, {"node_id": "Leaf2", "interface": "Ethernet4"}]},
        {"id": "l-l1-a",  "type": "p2p", "endpoints": [{"node_id": "Leaf1",  "interface": "Ethernet8"},  {"node_id": "RDMA-A", "interface": "ext0"}]},
        {"id": "l-l1-b",  "type": "p2p", "endpoints": [{"node_id": "Leaf1",  "interface": "Ethernet12"}, {"node_id": "RDMA-B", "interface": "ext0"}]},
        {"id": "l-l2-c",  "type": "p2p", "endpoints": [{"node_id": "Leaf2",  "interface": "Ethernet8"},  {"node_id": "RDMA-C", "interface": "ext0"}]},
        {"id": "l-l2-d",  "type": "p2p", "endpoints": [{"node_id": "Leaf2",  "interface": "Ethernet12"}, {"node_id": "RDMA-D", "interface": "ext0"}]},
    ],
}


def api(method, path, body=None, timeout=120):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(
        f"{API_BASE}{path}",
        data=data,
        headers={"Content-Type": "application/json"},
        method=method,
    )
    with OPENER.open(req, timeout=timeout) as resp:
        raw = resp.read().decode()
        return json.loads(raw) if raw else {}


def get_telnet_map():
    sbx = api("GET", f"/sandboxes/{SANDBOX_ID}")
    out = {}
    for n in sbx["nodes"]:
        if n["driver"] == "qemu":
            host, port = n["access"]["telnet"].split(":")
            out[n["id"]] = (host, int(port))
    return out


class Console:
    def __init__(self, host, port):
        self.s = socket.create_connection((host, port), timeout=5)
        self.s.setblocking(False)
        self.drain(0.1)

    def drain(self, t=0.15):
        end = time.time() + t
        while time.time() < end:
            try:
                self.s.recv(65536)
            except BlockingIOError:
                time.sleep(0.02)

    def read_for(self, t=0.5):
        buf = b""
        end = time.time() + t
        while time.time() < end:
            try:
                chunk = self.s.recv(8192)
                if not chunk:
                    break
                buf += chunk
            except BlockingIOError:
                time.sleep(0.03)
        return buf.decode("utf-8", errors="ignore")

    def login(self, timeout=120):
        start = time.time()
        while time.time() - start < timeout:
            self.s.sendall(b"\n")
            txt = self.read_for(1.0)
            tail = txt[-400:]
            if re.search(r"admin@[^:]+:~\$\s*$", tail) or re.search(r"root@[^:]+:.*#\s*$", tail):
                return True
            if "login:" in tail:
                self.s.sendall(b"admin\n")
                time.sleep(0.8)
                t2 = self.read_for(1.5)
                if "Password:" in t2:
                    self.s.sendall(b"YourPaSsWoRd\n")
                    time.sleep(1.5)
            elif "Password:" in tail:
                self.s.sendall(b"YourPaSsWoRd\n")
                time.sleep(1.5)
            time.sleep(1.0)
        return False

    def cmd(self, command, timeout=25):
        tok = f"{int(time.time() * 1000000) % 1000000}"
        marker = f"__DONE_{tok}__"
        self.s.sendall(f"{command}; printf '__DONE_'\"{tok}\"'__\\n'\n".encode())
        buf = b""
        t0 = time.time()
        while time.time() - t0 < timeout:
            try:
                buf += self.s.recv(8192)
            except BlockingIOError:
                time.sleep(0.02)
            txt = buf.decode("utf-8", errors="ignore").replace("\r", "")
            if f"\n{marker}\n" in txt or txt.startswith(f"{marker}\n"):
                idx = txt.find(marker)
                return "\n".join(txt[:idx].splitlines()[1:]).strip()
        return "[TIMEOUT] " + buf.decode("utf-8", errors="ignore")[-400:]

    def close(self):
        self.s.close()


def wait_sonic_ready(tmap):
    for nid in ["Spine1", "Spine2", "Leaf1", "Leaf2"]:
        c = Console(*tmap[nid])
        if not c.login(timeout=120):
            raise RuntimeError(f"{nid} did not reach login prompt")
        for _ in range(45):
            ps = c.cmd("docker ps --format '{{.Names}}'")
            if "bgp" in ps and "swss" in ps and "syncd" in ps:
                break
            time.sleep(2)
        print(f"[{nid}] SONiC-VS ready (bgp/swss/syncd UP)")
        c.close()


def configure_all():
    tmap = get_telnet_map()
    for nid, cfg in UNDERLAY.items():
        c = Console(*tmap[nid])
        base_sh = [
            "set -e",
            f"sudo hostname {nid}",
            f"grep -q '{nid}' /etc/hosts || echo '127.0.0.1 {nid}' | sudo tee -a /etc/hosts >/dev/null",
            "sudo sysctl -q -w net.ipv4.ip_forward=1 net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.default.rp_filter=0",
            "sudo ip addr flush dev Loopback0",
            f"sudo ip addr add {cfg['lo0']}/32 dev Loopback0",
            "sudo ip link set Loopback0 up",
        ]
        for intf in ["Ethernet0", "Ethernet4", "Ethernet8", "Ethernet12"]:
            base_sh.append(f"sudo ip addr flush dev {intf}")
            base_sh.append(f"sudo sysctl -q -w net.ipv4.conf.{intf}.rp_filter=0")
        for intf, ipcidr in cfg["intfs"]:
            base_sh.append(f"sudo ip addr add {ipcidr} dev {intf}")
            base_sh.append(f"sudo ip link set {intf} up")
        base_sh.append("docker exec bgp sh -c 'pgrep -x bfdd >/dev/null || /usr/lib/frr/bfdd -d -A 127.0.0.1 -P 0'")

        if not cfg["is_spine"]:
            base_sh.append(f"""
for d in gw100 gw200 vxlan10100 vxlan10200 vxlan10900 br100 br200 br10900 VrfRoce; do
    sudo ip link del "$d" 2>/dev/null || true
done
sudo ip link add VrfRoce type vrf table 1090
sudo ip link set VrfRoce up
sudo ip route replace table 1090 unreachable default metric 4278198272

sudo ip link add br10900 type bridge stp_state 0
sudo ip link set br10900 address {cfg['rmac']} addrgenmode none master VrfRoce up
sudo ip link add vxlan10900 type vxlan id 10900 local {cfg['lo0']} dstport 4789 nolearning
sudo ip link set vxlan10900 master br10900 addrgenmode none up
sudo /sbin/bridge link set dev vxlan10900 learning off neigh_suppress on

sudo ip link add br100 type bridge stp_state 0 mcast_snooping 0
sudo ip link set br100 address {ANYCAST_MAC} master VrfRoce up
sudo ip addr add 10.45.100.1/24 dev br100
sudo ip link add vxlan10100 type vxlan id 10100 local {cfg['lo0']} dstport 4789 nolearning
sudo ip link set vxlan10100 master br100 addrgenmode none up
sudo /sbin/bridge link set dev vxlan10100 learning off neigh_suppress on
sudo ip link set Ethernet8 master br100 up

sudo ip link add br200 type bridge stp_state 0 mcast_snooping 0
sudo ip link set br200 address {ANYCAST_MAC} master VrfRoce up
sudo ip addr add 10.45.200.1/24 dev br200
sudo ip link add vxlan10200 type vxlan id 10200 local {cfg['lo0']} dstport 4789 nolearning
sudo ip link set vxlan10200 master br200 addrgenmode none up
sudo /sbin/bridge link set dev vxlan10200 learning off neigh_suppress on
sudo ip link set Ethernet12 master br200 up

for iface in VrfRoce br100 br200 br10900; do
    sudo sysctl -q -w net.ipv4.conf.$iface.rp_filter=0 2>/dev/null || true
done
""")

        b64_sh = base64.b64encode(("\n".join(base_sh) + "\n").encode()).decode()
        out_sh = c.cmd(f"echo '{b64_sh}' | base64 -d | bash")
        print(f"[{nid}] Linux dataplane: {out_sh or 'OK'}")

        # FRR config (remove SONiC default AS 65100 and RM_SET_SRC before applying!)
        vty = [
            "no router bgp 65100",
            "no ip protocol bgp route-map RM_SET_SRC",
            "no route-map RM_SET_SRC",
            "bfd",
            " profile roce-bfd",
            "  detect-multiplier 3",
            "  transmit-interval 300",
            "  receive-interval 300",
            " !",
            "!",
        ]
        if cfg["is_spine"]:
            vty += [
                "route-map EVPN-NH-UNCHANGED permit 10",
                " set ip next-hop unchanged",
                "!",
            ]
        else:
            vty += [
                "vrf VrfRoce",
                " vni 10900",
                " exit-vrf",
                "!",
            ]

        vty += [
            f"router bgp {cfg['asn']}",
            f" bgp router-id {cfg['lo0']}",
            " no bgp ebgp-requires-policy",
            " bgp bestpath as-path multipath-relax",
            " timers bgp 3 9",
        ]
        for peer_ip, peer_as in cfg["peers"]:
            vty += [
                f" neighbor {peer_ip} remote-as {peer_as}",
                f" neighbor {peer_ip} bfd profile roce-bfd",
                f" neighbor {peer_ip} timers 3 9",
            ]
        vty += [
            " address-family ipv4 unicast",
            f"  network {cfg['lo0']}/32",
            "  maximum-paths 4",
        ]
        for peer_ip, _ in cfg["peers"]:
            vty.append(f"  neighbor {peer_ip} activate")
        vty += [
            " exit-address-family",
            " address-family l2vpn evpn",
        ]
        for peer_ip, _ in cfg["peers"]:
            vty.append(f"  neighbor {peer_ip} activate")
            if cfg["is_spine"]:
                vty.append(f"  neighbor {peer_ip} route-map EVPN-NH-UNCHANGED out")
        if not cfg["is_spine"]:
            vty += [
                "  advertise-all-vni",
                "  advertise-svi-ip",
                "  vni 10100",
                "   route-target import 65000:10100",
                "   route-target export 65000:10100",
                "  exit-vni",
                "  vni 10200",
                "   route-target import 65000:10200",
                "   route-target export 65000:10200",
                "  exit-vni",
            ]
        vty += [
            " exit-address-family",
            "!",
        ]
        if not cfg["is_spine"]:
            vty += [
                f"router bgp {cfg['asn']} vrf VrfRoce",
                f" bgp router-id {cfg['lo0']}",
                " address-family ipv4 unicast",
                "  redistribute connected",
                " exit-address-family",
                " address-family l2vpn evpn",
                "  advertise ipv4 unicast",
                "  route-target import 65000:10900",
                "  route-target export 65000:10900",
                " exit-address-family",
                "!",
            ]

        b64_vty = base64.b64encode(("\n".join(vty) + "\n").encode()).decode()
        c.cmd(f"echo '{b64_vty}' | base64 -d | docker exec -i bgp tee /tmp/roce_evpn.vty >/dev/null && docker exec bgp vtysh -f /tmp/roce_evpn.vty")
        print(f"[{nid}] FRR Underlay + EVPN + BFD applied")
        c.close()

    print("Waiting 6s for eBGP + BFD + EVPN convergence...")
    time.sleep(6)


def cmd_up():
    try:
        api("GET", f"/sandboxes/{SANDBOX_ID}")
        print(f"Sandbox {SANDBOX_ID} already exists; running configure...")
    except urllib.error.HTTPError:
        res = api("POST", "/sandboxes", SANDBOX_SPEC)
        print(f"Created sandbox {SANDBOX_ID}: {len(res.get('nodes', []))} nodes, {len(res.get('links', []))} links")
        tmap = get_telnet_map()
        wait_sonic_ready(tmap)
    configure_all()
    cmd_status()


def cmd_status():
    tmap = get_telnet_map()
    for nid in ["Spine1", "Spine2", "Leaf1", "Leaf2"]:
        c = Console(*tmap[nid])
        print(f"\n=== {nid} ===")
        print(c.cmd("docker exec bgp vtysh -c 'show bfd peers brief'"))
        if nid.startswith("Leaf"):
            print(c.cmd("docker exec bgp vtysh -c 'show evpn vni'"))
            print("VTEP ECMP:", c.cmd("ip route show 10.45.255.12" if nid == "Leaf1" else "ip route show 10.45.255.11"))
        c.close()


def cmd_verify():
    script = r"""set -e
echo "=== Warmup Anycast GW ==="
for pair in "roce-a 10.45.100.1" "roce-b 10.45.200.1" "roce-c 10.45.100.1" "roce-d 10.45.200.1"; do
    set -- $pair
    ip netns exec "$1" ping -c 2 -W 2 "$2" >/dev/null
done

run_path() {
    local label=$1 s_ns=$2 s_hca=$3 s_ip=$4 c_ns=$5 c_hca=$6
    echo "================================================================"
    echo ">>> ${label}: ${c_ns}(${c_hca}) -> ${s_ns}(${s_hca}, ${s_ip})"
    ip netns exec "${c_ns}" ping -c 3 -W 2 "${s_ip}" | grep -E "bytes from|rtt"
    local rx_b rx_a
    rx_b=$(cat /sys/class/infiniband/${s_hca}/ports/1/hw_counters/rx_write_requests 2>/dev/null || echo 0)
    ip netns exec "${s_ns}" timeout 12 ibv_rc_pingpong -d "${s_hca}" -g 3 -s 4096 -n 200 -m 1024 >/dev/null 2>&1 &
    local spid=$!; sleep 0.4
    ip netns exec "${c_ns}" timeout 10 ibv_rc_pingpong -d "${c_hca}" -g 3 -s 4096 -n 200 -m 1024 "${s_ip}" | tail -n 2
    wait "$spid" || true
    ip netns exec "${s_ns}" timeout 12 ib_send_lat -d "${s_hca}" -x 3 -s 64 -n 300 -m 1024 -F >/dev/null 2>&1 &
    spid=$!; sleep 0.4
    ip netns exec "${c_ns}" timeout 10 ib_send_lat -d "${c_hca}" -x 3 -s 64 -n 300 -m 1024 -F "${s_ip}" | grep -E "bytes|64 "
    wait "$spid" || true
    ip netns exec "${s_ns}" timeout 15 ib_write_bw -d "${s_hca}" -x 3 -s 4096 -t 8 -n 500 -m 1024 --report_gbits -F >/dev/null 2>&1 &
    spid=$!; sleep 0.4
    ip netns exec "${c_ns}" timeout 12 ib_write_bw -d "${c_hca}" -x 3 -s 4096 -t 8 -n 500 -m 1024 --report_gbits -F "${s_ip}" | grep -E "bytes|4096 "
    wait "$spid" || true
    rx_a=$(cat /sys/class/infiniband/${s_hca}/ports/1/hw_counters/rx_write_requests 2>/dev/null || echo 0)
    echo "HW ${s_hca} rx_write_requests: +$((rx_a - rx_b))"
}

run_path "Path 1 (Same-Rack Cross-VLAN Local IRB)"      roce-b mlx5_3 10.45.200.2 roce-a mlx5_2
run_path "Path 2 (Cross-Rack Same-VLAN L2VNI 10100)"  roce-c mlx5_4 10.45.100.3 roce-a mlx5_2
run_path "Path 3 (Cross-Rack Cross-VLAN L3VNI 10900)" roce-d mlx5_5 10.45.200.3 roce-a mlx5_2
"""
    subprocess.run(["sudo", "bash", "-c", script], check=True)


def cmd_failover():
    tmap = get_telnet_map()
    print("[1/3] Cutting Spine1<->Leaf1 (l-s1-l1) -> BFD failover to Spine2...")
    api("DELETE", f"/sandboxes/{SANDBOX_ID}/links/l-s1-l1")
    time.sleep(2.5)
    c = Console(*tmap["Leaf1"])
    print(c.cmd("docker exec bgp vtysh -c 'show bfd peers brief'"))
    print("Route:", c.cmd("ip route show 10.45.255.12"))
    subprocess.run(["sudo", "ip", "netns", "exec", "roce-a", "ping", "-c", "3", "-W", "2", "10.45.200.3"], check=True)

    print("[2/3] Cutting Spine2<->Leaf1 (l-s2-l1) too -> Zero-shortcut isolation proof...")
    api("DELETE", f"/sandboxes/{SANDBOX_ID}/links/l-s2-l1")
    time.sleep(2.5)
    p = subprocess.run(["sudo", "ip", "netns", "exec", "roce-a", "ping", "-c", "2", "-W", "1", "10.45.200.3"])
    assert p.returncode != 0, "Expected cross-rack failure when both Spines cut!"
    print("Cross-rack isolated as expected (rc != 0).")

    print("[3/3] Hot-rewiring both Spine links -> Auto-recovery...")
    api("POST", f"/sandboxes/{SANDBOX_ID}/links", {"id": "l-s1-l1", "type": "p2p", "endpoints": [{"node_id": "Spine1", "interface": "Ethernet0"}, {"node_id": "Leaf1", "interface": "Ethernet0"}]})
    api("POST", f"/sandboxes/{SANDBOX_ID}/links", {"id": "l-s2-l1", "type": "p2p", "endpoints": [{"node_id": "Spine2", "interface": "Ethernet0"}, {"node_id": "Leaf1", "interface": "Ethernet4"}]})
    time.sleep(6)
    print(c.cmd("docker exec bgp vtysh -c 'show bfd peers brief'"))
    print("ECMP restored:", c.cmd("ip route show 10.45.255.12"))
    c.close()
    subprocess.run(["sudo", "ip", "netns", "exec", "roce-a", "ping", "-c", "3", "-W", "2", "10.45.200.3"], check=True)


def cmd_down():
    api("DELETE", f"/sandboxes/{SANDBOX_ID}")
    print(f"Deleted sandbox {SANDBOX_ID}. Run `sudo bash hw_setup.sh down` to release Mellanox VFs.")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=["up", "configure", "status", "verify", "failover", "down"])
    args = parser.parse_args()
    {"up": cmd_up, "configure": configure_all, "status": cmd_status,
     "verify": cmd_verify, "failover": cmd_failover, "down": cmd_down}[args.action]()


if __name__ == "__main__":
    main()
