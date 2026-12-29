"""4-host routed ZCube smoke test. Runs eight Debian VMs in a new sandbox.

Hosts use RXE and leaves use Linux IPv4 forwarding. No physical VF or NOS
is configured here. See HARDWARE.md for the proposed mlx5 path."""
import concurrent.futures as cf
import json, os, socket, time, urllib.request as u
from pathlib import Path

BASE='http://127.0.0.1:18080/api/v1/sandboxes'
api=u.build_opener(u.ProxyHandler({}))
hosts=[f'H{i}' for i in range(4)]
leaves=['A0','A1','B0','B1']
def topology(a=(0,1,0,1),b=(0,0,1,1)):
    links=[]
    def wire(x,i,y,j):
        links.append(dict(id=x+'-'+y,endpoints=[dict(node_id=n,interface=f'eth{k}') for n,k in [(x,i),(y,j)]]))
    for r,group in enumerate((a,b)):
        if sorted(group)!=[0,0,1,1]:raise ValueError('unbalanced rail')
        for h,g in enumerate(group):
            wire(hosts[h],r,'AB'[r]+str(g),group[:h].count(g))
    for i in range(2):
        for j in range(2):wire(f'A{i}',2+j,f'B{j}',2+i)
    return dict(name='ZCube-4',nodes=[dict(id=n,template='rdma-host',worker='local',driver='qemu',cpu=1,ram=640) for n in hosts+leaves],links=links)

def config(t):
    """Use topology order as the third IP octet: A access 0–3, B access
    4–7, then fabric 8–11. Reordering links changes the route plan.
    """
    cmds={n:[] for n in hosts+leaves}
    for i,l in enumerate(t['links']):
        x,y=l['endpoints']
        for z,num in [(x,1),(y,2)]:
            dev=z['interface']
            cmds[z['node_id']].append(f'ip link set {dev} up && ip addr replace 10.81.{i}.{num}/30 dev {dev}')
    for n in leaves:cmds[n].append('sysctl -qw net.ipv4.ip_forward=1')
    for i,l in enumerate(t['links'][:8]):
        h,leaf=l['id'].split('-')
        rail=0 if leaf.startswith('A') else 1
        cmds[h].append(f'ip route replace 10.81.{4*(1-rail)}.0/22 via 10.81.{i}.2 src 10.81.{i}.1')
        for j,f in enumerate(t['links'][8:],8):
            ends=f['id'].split('-')
            if leaf in ends:
                cmds[ends[1-rail]].append(f'ip route replace 10.81.{i}.0/30 via 10.81.{j}.{rail+1}')
    for h in hosts:
        cmds[h].extend(['modprobe rdma_rxe','rdma link add rxe0 type rxe netdev eth0','rdma link add rxe1 type rxe netdev eth1'])
    return cmds

class Console:
    def __init__(self,node):
        host,port=node['access']['telnet'].rsplit(':',1)
        self.s=socket.create_connection((host,int(port)),5)
        self.s.settimeout(.5)
        self.send('')
        out=self.read('login:',70)
        self.send('root')
        self.read('Password:',8)
        self.send(os.environ['ZCUBE_LAB_PASSWORD'])
        self.read('# ',15)
        self.run('stty -echo; export TERM=dumb')
    def send(self,x):self.s.sendall((x+'\r').encode())
    def read(self,token,timeout):
        end=time.monotonic()+timeout
        data=b''
        while time.monotonic()<end:
            try:b=self.s.recv(65536)
            except socket.timeout:continue
            if not b:break
            data+=b
            if token.encode() in data.replace(b'\r',b''):return data.decode(errors='replace').replace('\r','')
        raise RuntimeError('waiting for '+token+' '+repr(data[-220:]))
    def run(self,cmd):
        self.send(cmd+"; printf '\\nRC%sEND\\n' $?")
        out=self.read('END\n',35)
        if 'RC0END' not in out:raise RuntimeError(cmd+' '+out[-450:])
        return out.split('RC0END')[0].strip()

def create(t):
    with api.open(u.Request(BASE,json.dumps(t).encode(),{'Content-Type':'application/json'}),timeout=120) as res:return json.load(res)
def remove(lab):
    api.open(u.Request(BASE+'/'+lab['sandbox_id'],method='DELETE'),timeout=60).close()

def configure(lab,t):
    cmds=config(t)
    def setup(node):
        c=Console(node)
        c.run(' && '.join(cmds[node['id']]))
        return node['id'],c
    with cf.ThreadPoolExecutor(8) as pool:return dict(pool.map(setup,lab['nodes']))

def capture(sid,link):
    import subprocess
    url=f'{BASE}/{sid}/links/{link}/capture?duration_ms=1800&max_packets=1500&format=pcap'
    with api.open(url,timeout=10) as r:
        return len(subprocess.run(['tcpdump','-nnr','-','udp port 4791'],input=r.read(),capture_output=True,check=True).stdout.splitlines())

def verify(lab,cs,t):
    # Each probe checks RC completion and UDP 4791 on one fabric edge.
    # Hardware validation also needs endpoint counters and a link-down test.
    import re
    results={}
    for link in t['links'][8:]:
        left,right=link['id'].split('-')
        src=next(i for i,l in enumerate(t['links'][:4]) if l['id'].endswith(left))
        dst=next(i for i,l in enumerate(t['links'][4:8]) if l['id'].endswith(right) and i!=src)
        a,b=cs[hosts[src]],cs[hosts[dst]]
        opts='-g 1 -n 64 -s 4096'
        b.run(f'timeout 20 ibv_rc_pingpong -d rxe1 {opts} >/tmp/rc.log 2>&1 & echo $!')
        time.sleep(.45)
        with cf.ThreadPoolExecutor(1) as executor:
            pending=executor.submit(capture,lab['sandbox_id'],link['id'])
            time.sleep(.3)
            out=a.run(f'timeout 15 ibv_rc_pingpong -d rxe0 {opts} 10.81.{4+dst}.1')
        packets=pending.result()
        if packets<1:raise RuntimeError('no UDP 4791 on '+link['id'])
        match=re.search(r'64 iters .* = ([0-9.]+) usec/iter',out)
        if not match:raise RuntimeError(out)
        results[link['id']]=dict(udp4791_packets=packets,src=hosts[src],dst=hosts[dst],iters=64,usec_per_iter=float(match[1]))
    return results

if __name__=='__main__':
    import argparse
    ap=argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--keep',action='store_true')
    ap.add_argument('--design',help='4-host ZCube design JSON')
    args=ap.parse_args()
    if not os.environ.get('ZCUBE_LAB_PASSWORD'):ap.error('set ZCUBE_LAB_PASSWORD')
    if args.design:
        design=json.loads(Path(args.design).read_text())
        if design['kind']!='zcube' or design['k']!=2:ap.error('expected 4-host ZCube k=2')
        t=topology(design['a'],design['b'])
    else:t=topology()
    lab=create(t)
    try:
        print(lab['sandbox_id'],flush=True)
        print(json.dumps(verify(lab,configure(lab,t),t),indent=2))
    finally:
        if not args.keep:remove(lab)
