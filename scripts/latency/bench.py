"""Measure real forwarding between Linux endpoints through local QEMU nodes."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import math
from pathlib import Path
import re
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.request

BASE = "http://127.0.0.1:18080/api/v1/sandboxes"
CLI = Path(__file__).resolve().parents[1] / "nac"
API = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def topology(fast):
    nodes, links = [], []
    specs = [
        ("ar", "x-ar2200-fast" if fast else "huaweiar2200", ["GE0/0/0", "GE0/0/1"]),
        ("sw", "x-s6730-fast" if fast else "huaweis6700", ["GE1/0/1", "GE1/0/2"]),
        ("ref", None, []),
    ]
    for name, template, ports in specs:
        if template:
            nodes.append(dict(id=name, template=template, worker="local", driver="qemu"))
        for i in range(2):
            host = name + str(i)
            nodes.append(dict(id=host, template="alpine-host", worker="local"))
            if template or i:
                links.append(dict(id=host, endpoints=[
                    dict(node_id=host, interface="eth0"),
                    dict(node_id=name if template else name+"0", interface=ports[i] if template else "eth0")
                ]))
    return dict(name="latency", nodes=nodes, links=links)


def run(lab, work):
    def docker(node, *args, check=True):
        return subprocess.run(["docker", "exec", "netsim-"+lab["sandbox_id"]+"-"+node, *args],
                              check=check, capture_output=True, text=True, timeout=60).stdout

    def cli(script, *args):
        subprocess.run([sys.executable, CLI/script, *args], cwd=work, check=True,
                       stdout=subprocess.DEVNULL, timeout=400)

    def measure(node):
        dst = "10.5.1.3" if node == "ar" else "10.5.0.3"
        def ping(count, interval):
            output = docker(node+"0", "ping", "-W", "1", "-i", str(interval),
                            "-c", str(count), dst, check=False)
            return sorted(float(x) for x in re.findall(r"time[=<]([0-9.]+)", output))
        for _ in range(30):
            if len(ping(3, .2)) == 3:
                break
            time.sleep(1)
        else:
            raise RuntimeError(f"{node}: forwarding did not converge")
        rows = []
        for count, interval in [(200, .05), (20, 1)]:
            samples = ping(count, interval)
            if not samples:
                raise RuntimeError(f"{node}: no replies")
            rows.append(dict(path=node, interval=interval, sent=count, received=len(samples),
                             median_ms=round(statistics.median(samples), 4),
                             p95_ms=samples[math.ceil(len(samples)*.95)-1], max_ms=samples[-1]))
        return rows

    for name in ("ar", "sw", "ref"):
        for i in range(2):
            host = name + str(i)
            subnet = i if name == "ar" else 0
            docker(host, "ip", "addr", "replace", f"10.5.{subnet}.{i+2}/24", "dev", "eth0")
            if name == "ar":
                docker(host, "ip", "route", "replace", f"10.5.{1-i}.0/24", "via", f"10.5.{i}.1")
    cli("login.py", "ar", "sw")
    cli("cli.py", "ar", "system-view", "interface GigabitEthernet 0/0/0",
        "ip address 10.5.0.1 24", "quit", "interface GigabitEthernet 0/0/1",
        "ip address 10.5.1.1 24", "return")
    time.sleep(25)
    with ThreadPoolExecutor(3) as pool:
        rows = sum(pool.map(measure, ["ref", "ar", "sw"]), [])
    print(json.dumps(rows, indent=2))
    return all(row["sent"] == row["received"] for row in rows)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--stock", action="store_true", help="Use the original local AR and NAC templates")
    args = parser.parse_args()
    body = json.dumps(topology(not args.stock)).encode()
    with tempfile.TemporaryDirectory() as work:
        request = urllib.request.Request(BASE, body, {"Content-Type":"application/json"})
        with API.open(request, timeout=180) as response:
            lab = json.load(response)
        try:
            print(lab["sandbox_id"], file=sys.stderr, flush=True)
            (Path(work)/"lab.json").write_text(json.dumps(lab))
            return run(lab, work)
        finally:
            with API.open(urllib.request.Request(BASE+"/"+lab["sandbox_id"], method="DELETE"), timeout=90):
                pass


if __name__ == "__main__":
    sys.exit(0 if main() else 1)
