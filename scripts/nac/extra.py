import os
"""Add two lab-only wired authenticator hosts to the existing topology."""
import json
import urllib.request
from pathlib import Path

sid=json.loads(Path("lab.json").read_text())["sandbox_id"]
base=os.getenv("NETSIM_URL","http://127.0.0.1:18080")+f"/api/v1/sandboxes/{sid}"
api=urllib.request.build_opener(urllib.request.ProxyHandler({}))

def post(path,body):
    req=urllib.request.Request(base+path,data=json.dumps(body).encode(),headers={"Content-Type":"application/json"})
    with api.open(req,timeout=60) as r:
        return json.load(r)

if __name__=="__main__":
    with api.open(base) as r:
        state=json.load(r)
    for t in (1,2):
        name=f"AUTH{t}"
        if not any(n["id"]==name for n in state["nodes"]):
            post("/nodes",dict(id=name,name=name,worker="local",template="alpine-host",ethernet=5))
        ports=[(f"AGG{t}",6)]+[(f"ACC{t}{p}",k) for p in (2,3) for k in (4,5)]
        for i,(sw,p) in enumerate(ports):
            link=f"{name}-{i}"
            if not any(l["id"]==link for l in state["links"]):
                post("/links",dict(id=link,endpoints=[dict(node_id=name,interface=f"eth{i}"),
                    dict(node_id=sw,interface=f"GE1/0/{p}")]))
        print(name,ports)
