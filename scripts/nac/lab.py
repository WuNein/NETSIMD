import os
import json
import urllib.request
from pathlib import Path

def topology():
    nodes, links = [], []
    def node(name, switch=False):
        nodes.append(dict(id=name, name=name, template="huaweis6700" if switch else "alpine-host",
                          worker=os.getenv("NAC_AGG_WORKER", os.getenv("NETSIM_REMOTE_WORKER", "worker1")) if name.startswith("AGG") else (os.getenv("NETSIM_REMOTE_WORKER", "worker1") if switch else "local")))
        if switch:
            if os.getenv("NAC_POD") == "1":
                nodes[-1].update(driver="ensp-pod", worker="local", fast_boot=False)
            else:
                nodes[-1]["driver"]="qemu"
    def wire(a,i,b,j=None):
        def endpoint(name,port):
            return dict(node_id=name,interface=f"GE1/0/{port}" if port else "eth0")
        links.append(dict(id=f"{a}-{b}",endpoints=[endpoint(a,i),endpoint(b,j)]))
    node("RAD")
    for t, users in enumerate([("market","procure"),("finance","hr")],1):
        agg=f"AGG{t}"
        node(agg,True)
        for p,user in enumerate(users,2):
            acc=f"ACC{t}{p}"
            node(acc,True)
            wire(agg,p,acc,1)
            node(user)
            wire(acc,2,user)
            host=("AP" if p==2 else "MAC")+str(t)
            node(host)
            wire(acc,3,host)
    wire("AGG1",1,"RAD")
    wire("AGG1",4,"AGG2",4)
    return dict(name="Employee",nodes=nodes,links=links)

def create(spec):
    if Path("lab.json").exists():
        raise SystemExit("lab.json 已存在，请先检查原实验")
    opener=urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open(os.getenv("NETSIM_URL","http://127.0.0.1:18080")+"/api/v1/sandboxes",json.dumps(spec).encode(),timeout=420) as r:
        data=json.load(r)
    Path("lab.json").write_text(json.dumps(data,indent=2))
    print(data["sandbox_id"])

if __name__=="__main__":
    create(topology())
