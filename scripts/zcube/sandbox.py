"""Dependency-free topology evaluation for synchronized KV-transfer bursts."""
import random, math, json, argparse, statistics
from collections import Counter, defaultdict
from pathlib import Path

def design(kind='zcube', n=32, k=8, policy='spread'):
    if k<1 or n%k: raise ValueError('k must divide n')
    m=n//k
    a=[i%m for i in range(n)]
    b=[i//k for i in range(n)]
    if kind=='roft': b=a[:]
    if kind=='clos': a=b[:]
    return dict(kind=kind,k=k,a=a,b=b,policy=policy)

def validate(d):
    n,k=len(d['a']),d['k']
    if type(k)!=int or k<1 or n<4 or n%k or n%2:raise ValueError('invalid dimensions')
    m=n//k
    if d['kind'] not in ('zcube','clos','roft') or d['policy'] not in ('spread','hash'):raise ValueError('invalid fabric or policy')
    for r in ('a','b'):
        if any(type(x)!=int for x in d[r]) or sorted(d[r])!=sorted(list(range(m))*k):
            raise ValueError('each leaf needs exactly k hosts')
    return n,m

def trace(seed,n=32,waves=12):
    rng=random.Random(seed)
    result=[]
    for w in range(waves):
        # First half prefill, second half decode. Repeat popular decode groups.
        burst=[]
        for i in range(n):
            src=rng.randrange(n//2)
            dst=rng.randrange(n//2,n)
            if w%3==1 and rng.random()<.65:dst=n//2+rng.randrange(max(1,n//8))
            if w%3==2:src=i%(n//2);dst=n//2+src
            burst.append([src,dst,rng.choice([4,8,16,32,64,128,256])])
        result.append(burst)
    return result

def routes(d,s,t,m):
    for rail in 'ab':
        x=rail.upper()+str(d[rail][s])
        y=rail.upper()+str(d[rail][t])
        if d['kind']=='zcube':
            if x==y:yield (x,)
            other='b' if rail=='a' else 'a'
            yield (x,other.upper()+str(d[other][t]))
        elif x==y:yield (x,)
        else:
            for i in range(m):yield (x,'S'+str(i),y)

def assign(d,burst,m):
    loads=Counter()
    flows=[]
    for i,(s,t,size) in enumerate(burst):
        if not (0<=s<len(d['a']) and 0<=t<len(d['a']) and s!=t and math.isfinite(size) and size>0):raise ValueError('bad request')
        choices=[]
        for path in routes(d,s,t,m):
            nodes=(f'H{s}',)+path+(f'H{t}',)
            choices.append(tuple(x+'>'+y for x,y in zip(nodes,nodes[1:])))
        if d['policy']=='spread':
            edges=min(choices,key=lambda p:(max(loads[e] for e in p),len(p),sum(loads[e] for e in p)))
        else:
            edges=random.Random(f'{s}-{t}-{i}').choice(choices)
        for e in edges:loads[e]+=size
        flows.append((edges,size))
    return flows,loads

def fair_rates(paths):
    # Progressive filling, capacity 1 per directed link.
    users=defaultdict(set)
    for i,path in paths.items():
        for e in path:users[e].add(i)
    free={e:1. for e in users}
    rates={}
    while users:
        bottleneck=min(users,key=lambda e:free[e]/len(users[e]))
        rate=free[bottleneck]/len(users[bottleneck])
        for i in tuple(users[bottleneck]):
            rates[i]=rate
            for e in paths[i]:
                users[e].remove(i)
                free[e]-=rate
                if not users[e]:del users[e]
    return rates

def transfer(flows,gbps):
    paths={i:p for i,(p,_) in enumerate(flows)}
    remaining=[size*8*2**20/(gbps*1e6) for _,size in flows] # ms at full link capacity
    done=[0.]*len(flows)
    now=0.
    while paths:
        rates=fair_rates(paths)
        dt=min(remaining[i]/r for i,r in rates.items())
        now+=dt
        for i,r in rates.items():
            remaining[i]-=dt*r
            if remaining[i]<1e-9:
                done[i]=now
                del paths[i]
    return done

def evaluate(d,traffic,gbps=25):
    n,m=validate(d)
    if not math.isfinite(gbps) or gbps<=0 or not traffic:raise ValueError('bad workload or capacity')
    fct=[]; elapsed=volume=0.
    worst=Counter(); fabric=Counter()
    for burst in traffic:
        if not burst:raise ValueError('empty burst')
        flows,loads=assign(d,burst,m)
        times=transfer(flows,gbps)
        elapsed+=max(times); fct.extend(times)
        volume+=sum(v for _,v in flows)
        for e,v in loads.items():
            worst[e]=max(worst[e],v)
            if 'H' not in e:fabric[e]=max(fabric[e],v)
    def quantile(q):return sorted(fct)[math.ceil(len(fct)*q)-1]
    p99=quantile(.99)
    # Cost in ms, lower is better. Keep the three components inspectable.
    cost=.6*p99+.25*statistics.mean(fct)+.15*elapsed/len(traffic)
    flat=d['kind']=='zcube'
    return dict(cost_ms=cost,p50_ms=quantile(.5),p99_ms=p99,mean_ms=statistics.mean(fct),
                goodput_gbps=volume*8*2**20/(elapsed*1e6),switches=(2 if flat else 3)*m,
                fabric_links=(1 if flat else 2)*m*m,access_links=2*n,
                hot_fabric_MiB=dict(fabric.most_common(5)),peak_MiB=dict(worst.most_common(5)))

class Env:
    """Fixed-budget port-swap environment. Action = (rail, host i, host j)."""
    def __init__(self,initial,traffic,gbps=25):
        self.initial,self.traffic,self.gbps=initial,traffic,gbps
        self.reset()
    def reset(self):
        self.d={**self.initial,'a':self.initial['a'][:],'b':self.initial['b'][:]}
        self.metrics=evaluate(self.d,self.traffic,self.gbps)
        return self.observe()
    def observe(self):
        return json.loads(json.dumps(dict(design=self.d,metrics=self.metrics,gbps=self.gbps)))
    def step(self,action):
        r,i,j=action
        if r not in ('a','b') or not all(type(h)==int and 0<=h<len(self.d['a']) for h in (i,j)):raise ValueError('invalid swap')
        row=self.d[r]
        row[i],row[j]=row[j],row[i]
        old=self.metrics['cost_ms']
        self.metrics=evaluate(self.d,self.traffic,self.gbps)
        return self.observe(),old-self.metrics['cost_ms']

def search(initial,train,steps,seed,gbps):
    rng=random.Random(seed)
    env=Env(initial,train,gbps)
    history=[]
    for _ in range(steps):
        r=rng.choice('ab')
        i,j=rng.sample(range(len(env.d[r])),2)
        if env.d[r][i]==env.d[r][j]:continue
        old=env.metrics
        obs,reward=env.step((r,i,j))
        if reward>1e-9:history.append([r,i,j,reward])
        else:
            row=env.d[r]
            row[i],row[j]=row[j],row[i]
            env.metrics=old
    return env.d,history

def main():
    p=argparse.ArgumentParser()
    p.add_argument('--seed',type=int,default=42)
    p.add_argument('--steps',type=int,default=80)
    p.add_argument('--n',type=int,default=32)
    p.add_argument('--k',type=int,default=8)
    p.add_argument('--gbps',type=float,default=25)
    p.add_argument('--policy',choices=['spread','hash'],default='spread')
    p.add_argument('--out',type=Path,default=Path('run'))
    p.add_argument('--design',type=Path,help='score a single candidate, prints JSON')
    p.add_argument('--trace',type=Path,help='custom workload with --design')
    a=p.parse_args()
    if a.design:
        d=json.loads(a.design.read_text())
        traffic=json.loads(a.trace.read_text()) if a.trace else trace(a.seed,len(d['a']))
        print(json.dumps(evaluate(d,traffic,a.gbps),indent=2))
        return
    if a.trace:p.error('--trace requires --design')
    options={kind:design(kind,a.n,a.k,a.policy) for kind in ['clos','roft','zcube']}
    train=trace(a.seed,a.n)
    test=sum((trace(a.seed+i,a.n) for i in range(1,6)),[])
    options['candidate'],history=search(options['zcube'],train,a.steps,a.seed,a.gbps)
    a.out.mkdir(parents=True,exist_ok=True)
    def save(name,obj):
        (a.out/(name+'.json')).write_text(json.dumps(obj,indent=2)+'\n')
    result=dict(seed=a.seed,steps=a.steps,gbps=a.gbps,policy=a.policy,accepted=history)
    for name,traffic in [('train',train),('test',test)]:
        result[name]={k:evaluate(d,traffic,a.gbps) for k,d in options.items()}
        print(name,'cost_ms p99_ms Gbit/s switches fabric_links')
        for k,v in result[name].items():
            print(f"{k:10} {v['cost_ms']:8.2f} {v['p99_ms']:8.2f} {v['goodput_gbps']:8.2f} {v['switches']:3} {v['fabric_links']:3}")
    for k,d in options.items():save(k,d)
    save('report',result)
    for k,t in [('train',train),('test',test)]:
        (a.out/(k+'.json')).write_text(json.dumps(t)+'\n')
if __name__=='__main__':main()
