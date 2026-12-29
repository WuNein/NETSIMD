import json,urllib.request as u
url='http://127.0.0.1:18080/api/v1/sandboxes'
nodes=[dict(id=n,template="x-usg6000v",worker="local",driver="qemu") for n in ["FW1","FW2"]]
links=[dict(id="pair",endpoints=[dict(node_id=n["id"],interface='GE1/0/0') for n in nodes])]
req=u.Request(url,json.dumps(dict(name="usgtest",nodes=nodes,links=links)).encode(),{'Content-Type':'application/json'})
try:
 lab=json.load(u.build_opener(u.ProxyHandler({})).open(req))
 print(lab["sandbox_id"])
 json.dump(lab,open('lab.json','w'))
except u.HTTPError as e:print(e.read()[:300])
