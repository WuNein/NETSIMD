import json,urllib.request as u
from pathlib import Path
base='http://127.0.0.1:18080/api/v1/sandboxes'
api=u.build_opener(u.ProxyHandler({}))
def topology():
    nodes=[dict(id=n,worker='local',template='x-s6730-fast',driver='qemu') for n in ('S67','SRC','DST')]
    links=[]
    for name,i,n,j in [('normal',1,'DST',1),('redirect',2,'DST',2),('input',3,'SRC',1),('other',4,'SRC',2)]:
        links.append(dict(id=name,endpoints=[dict(node_id='S67',interface=f'GE1/0/{i}'),dict(node_id=n,interface=f'GE1/0/{j}')]))
    return dict(name='CoreRedirect',nodes=nodes,links=links)
if __name__=='__main__':
    p=Path('lab.json')
    if p.exists():raise SystemExit("lab.json exists")
    req=u.Request(base,json.dumps(topology()).encode(),{'Content-Type':'application/json'})
    with api.open(req,timeout=180) as r:lab=json.load(r)
    p.write_text(json.dumps(lab,indent=2))
    print(lab['sandbox_id'],flush=True)
