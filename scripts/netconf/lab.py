"""Create a two-node, local netsimd sandbox for the automation exercise."""
import json
from pathlib import Path
import urllib.request


def create(template="huaweis6700", interface="GE1/0/1"):
    path = Path("lab.json")
    if path.exists():
        raise SystemExit("Check the existing lab.json before creating another sandbox")
    data = dict(
        name="netconf",
        nodes=[
            dict(id="AGG1", name="AGG1", template=template, worker="local", driver="qemu"),
            dict(id="terminal01", name="terminal01", template="alpine-host", worker="local"),
        ],
        links=[dict(id="mgmt", endpoints=[
            dict(node_id="AGG1", interface=interface),
            dict(node_id="terminal01", interface="eth0"),
        ])],
    )
    api = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with api.open("http://127.0.0.1:18080/api/v1/sandboxes",
                  json.dumps(data).encode(), timeout=180) as response:
        lab = json.load(response)
    path.write_text(json.dumps(lab,indent=2))
    print(lab["sandbox_id"],flush=True)


if __name__ == "__main__":
    create()
