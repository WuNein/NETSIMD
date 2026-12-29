from pathlib import Path
import sys
sys.path.insert(0,str(Path(__file__).resolve().parents[1]/'nac'))
from config import push,ThreadPoolExecutor

def config(n):
    cmds=['screen-length 0 temporary','system-view']
    if n=='S67':
        ips=[1,13,17,21]
    elif n=='SRC':
        ips=[18,22]
    else:
        ips=[2,14]
    for i,ip in enumerate(ips,1):
        cmds += [f'interface GE1/0/{i}','undo portswitch',f'ip address 10.1.200.{ip} 30','quit']
    if n=='S67':
        cmds += ['ip route-static 10.1.60.0 24 10.1.200.2','ip route-static 10.1.61.0 24 10.1.200.2']
        cmds += [f'ip route-static 10.1.{i}.0 24 10.1.200.18' for i in range(51,57)]
        cmds += ['acl number 3000']+[f'rule {5*(i-50)} permit ip source 10.1.{i}.0 0.0.0.255 destination 10.1.60.0 0.0.0.255' for i in range(51,56)]+['quit']
    else:
        for i in (range(51,57) if n=='SRC' else [60,61]):
            cmds += [f'interface LoopBack{i}',f'ip address 10.1.{i}.1 32','quit']
        cmds += ['ip route-static 10.1.0.0 16 10.1.200.'+('17' if n=='SRC' else '1')]
    return cmds+['return']

def apply(n):
    return push(n,config(n))

if __name__=='__main__':
    with ThreadPoolExecutor(3) as pool:
        sys.exit(0 if all(pool.map(apply,sys.argv[1:] or ['S67','SRC','DST'])) else 1)
