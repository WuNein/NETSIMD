"""Probe the authorized VLAN through ACC12 without setting a PVID or static ARP."""
import json
import re
import subprocess
import sys
import time
from pathlib import Path

from check_native import check, logs, nodes, push, query, records


def boot():
    import os
    import urllib.request
    import lab
    from concurrent.futures import ThreadPoolExecutor

    path = Path("lab.json")
    snapshot = json.loads(path.read_text())
    sid = snapshot["sandbox_id"]
    if os.getenv("NEW_GATEWAY_SID") != sid:
        raise RuntimeError("boot only runs in a newly created gateway test")
    url = os.getenv("NETSIM_URL", "http://127.0.0.1:18080") + "/api/v1/sandboxes/" + sid
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def request(method, suffix, body=None):
        data = json.dumps(body).encode() if body else None
        req = urllib.request.Request(url + suffix, data, method=method)
        with opener.open(req, timeout=180) as response:
            return response.read()

    def login(name):
        try:
            subprocess.run([sys.executable, "login.py", name], timeout=210, check=True)
            return True
        except subprocess.TimeoutExpired:
            return False

    switches = ["ACC12", "AGG1"]
    with ThreadPoolExecutor(2) as pool:
        ready = list(pool.map(login, switches))
    for name, ok in zip(switches, ready):
        if ok:
            continue
        for attempt in (1, 2):
            current = json.loads(request("GET", ""))
            if current["revision"] != snapshot["revision"] or current["sandbox_id"] != sid:
                raise RuntimeError("sandbox changed during boot")
            spec = lab.topology()
            node = next(n for n in spec["nodes"] if n["id"] == name)
            attached = {link["id"] for link in current["links"]
                        if any(e["node_id"] == name for e in link["endpoints"])}
            links = [link for link in spec["links"] if link["id"] in attached]
            if len(links) != len(attached) or node.get("driver") != "ensp-pod":
                raise RuntimeError("unexpected topology during boot")
            print(f"{sid} cold boot timeout, rebuilding {name} ({attempt}/2)", flush=True)
            for link in links:
                request("DELETE", "/links/" + link["id"])
            request("DELETE", "/nodes/" + name)
            request("POST", "/nodes", node)
            for link in links:
                request("POST", "/links", link)
            snapshot = json.loads(request("GET", ""))
            path.write_text(json.dumps(snapshot, indent=2))
            if login(name):
                break
        else:
            raise RuntimeError(f"{name} still unavailable after two retries")


def setup():
    commands = ["system-view", "interface Eth-Trunk 2", "port hybrid tagged vlan 11 to 15", "quit"]
    for vid in range(11, 16):
        commands.extend([f"interface Vlanif{vid}", f"ip address 10.1.{vid}.254 24", "quit"])
    if not push("AGG1", commands + ["return"]):
        raise RuntimeError("VLANIF configuration failed")


def probe():
    sid = json.loads(Path("lab.json").read_text())["sandbox_id"]
    mac = nodes["market"]["interfaces"][0]["mac"].replace(":", "")
    address = "-".join(mac[i:i+4] for i in (0, 4, 8))
    for _ in range(20):
        table = query("AGG1", "display access-user")
        user = re.search(rf"(?im)^\s*(\d+)\s+market\s+.*{address}\s+Success\s*$", table)
        if user:
            break
        time.sleep(3)
    else:
        raise RuntimeError("market did not come online")
    time.sleep(3)
    if not check("AGG1", table, "market", 11, records(logs(sid+"-radius")), sid):
        raise RuntimeError("802.1X or accounting verification failed")
    info = query("AGG1", "display access-user user-id " + user[1])
    match = re.search(r"(?m)^\s*Dynamic VLAN ID\s*:\s*(1[1-5])\s*$", info)
    if not match:
        raise RuntimeError("missing market VLAN")
    subnet = "10.1." + match[1]
    host = ["docker", "exec", "netsim-" + sid + "-market"]
    if not push("AGG1", ["system-view", "dhcp enable", "interface Vlanif " + match[1],
                         "dhcp select interface", "return"]):
        raise RuntimeError("DHCP configuration failed")
    subprocess.run(host + ["udhcpc", "-n", "-q", "-i", "eth0", "-t", "4", "-T", "3"], check=True)
    addresses = subprocess.check_output(host + ["ip", "-4", "addr", "show", "eth0"], text=True)
    print(addresses)
    lease = re.search(rf"inet ({re.escape(subnet)}\.\d+)/24\b", addresses)
    if not lease:
        raise RuntimeError("missing DHCP lease in the authorized subnet")
    result = subprocess.run(host + ["ping", "-c", "5", "-W", "2", subnet+".254"])
    subprocess.run(host + ["ip", "neigh", "show", "dev", "eth0"], check=True)
    arp = query("AGG1", "display arp interface Vlanif" + match[1])
    print(arp)
    result.check_returncode()
    client = re.escape(lease[1])
    if not re.search(rf"(?im)^\s*{client}\s+{address}\s+\d+\s+D/{match[1]}\s+Eth-Trunk2\b", arp):
        raise RuntimeError("missing dynamic ARP on Eth-Trunk2")


if __name__ == "__main__":
    {"boot": boot, "setup": setup, "check": probe}[sys.argv[1]]()
