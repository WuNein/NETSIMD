"""Check real VRP sessions by endpoint MAC, including dynamic VLAN assignment."""
import contextlib
import io
import re
import sys
import json
import subprocess
from pathlib import Path

from session_log import acknowledged, records

from config import nodes, push


def query(device, command):
    output = io.StringIO()
    with contextlib.redirect_stdout(output):
        ok = push(device, ["screen-length 0 temporary", command])
    if not ok:
        raise RuntimeError(output.getvalue())
    return output.getvalue()


def logs(container):
    return subprocess.check_output(["docker", "logs", container], stderr=subprocess.STDOUT, text=True)


def check(agg, table, host, start, events, sid):
    mac = nodes[host]["interfaces"][0]["mac"].replace(":", "").lower()
    address = "-".join(mac[i:i+4] for i in (0, 4, 8))
    match = re.search(rf"(?im)^[ \t]*(\d+) .*?{address}\s+Success\s*$", table)
    if not match:
        print(agg, host, address, "FAIL: no successful VRP session")
        return False
    info = query(agg, "display access-user user-id " + match[1])
    fields = dict(re.findall(r"(?m)^[ \t]*([^:\r\n]+?)[ \t]+:[ \t]*([^\r\n]*)", info))
    domain = fields.get("Domain-name", "").strip().lower()
    method = fields.get("User access type", "").strip().lower()
    vlan = fields.get("Dynamic VLAN ID", "").strip()
    valid = fields.get("User MAC","").strip().lower() == address
    if host.startswith("AP"):
        valid &= not any(e.get("User-Name") == mac for e in events)
        valid &= fields.get("Current authentication method","").strip().lower() == "none"
        valid &= domain == "ap_noauthen" and method == "mac"
    else:
        valid &= domain == "employee" and vlan in map(str, range(start, start+5))
        valid &= fields.get("User vlan source", "").strip() == "server vlan pool"
        valid &= fields.get("Current accounting method", "").strip() == "RADIUS"
        user = mac if host.startswith("MAC") else host
        nas = "10.1.60.1" if agg == "AGG1" else "10.1.60.3"
        pool = {21: "procure", 41: "hr"}.get(start, host)
        valid &= acknowledged(events, user, pool, nas)
        if host.startswith("MAC"):
            valid &= method == "mac"
        else:
            valid &= "CTRL-EVENT-EAP-SUCCESS" in logs(sid+"-"+host)
            valid &= method in ("802.1x", "dot1x") and fields.get("User name","").strip().split("@")[0] == host
    print(agg, host, address, domain, method, vlan, "PASS" if valid else "FAIL")
    return valid


if __name__ == "__main__":
    sid = json.loads(Path("lab.json").read_text())["sandbox_id"]
    events = records(logs(sid+"-radius"))
    results = []
    for t, users in enumerate([("market","procure"), ("finance","hr")], 1):
        agg = f"AGG{t}"
        table = query(agg, "display access-user")
        low = 20*t-9
        for host, start in [(f"AP{t}", None), (f"MAC{t}", low+10), (users[0], low), (users[1], low+10)]:
            results.append(check(agg, table, host, start, events, sid))
    sys.exit(0 if all(results) else 1)
