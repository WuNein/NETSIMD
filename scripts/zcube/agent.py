"""Line-oriented JSON environment for a subprocess agent. Only training info is exposed."""
import json
import sys
from sandbox import Env, design, trace

def serve(lines):
    env=None
    for line in lines:
        try:
            msg=json.loads(line)
            if msg['op']=='reset':
                n,k=msg.get('n',32),msg.get('k',8)
                if not (type(n)==type(k)==int and 4<=n<=128 and n%2==0 and 1<=k<=n and n%k==0):
                    raise ValueError('even n from 4 to 128, k must divide n')
                data=trace(msg.get('seed',42),n)
                init=design('zcube',n,k,msg.get('policy','spread'))
                env=Env(init,data,msg.get('gbps',25))
                result=dict(**env.observe(),traffic=data,reward=0)
            elif env is None:raise ValueError('reset first')
            elif msg['op']=='step':
                obs,reward=env.step(msg['action'])
                result=dict(**obs,reward=reward)
            elif msg['op']=='observe':result=env.observe()
            else:raise ValueError('unknown op')
            yield result
        except (ValueError,KeyError,TypeError,OverflowError) as exc:
            yield {'error':str(exc)}

if __name__=='__main__':
    for result in serve(sys.stdin):
        print(json.dumps(result,allow_nan=False),flush=True)
