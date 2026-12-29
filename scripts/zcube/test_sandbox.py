import json, unittest
import sandbox as s
from live import topology, config
from agent import serve

class Tests(unittest.TestCase):
    def test_wiring(self):
        d=s.design()
        self.assertEqual(d['a'],list(range(4))*8)
        self.assertEqual(d['b'],[i//8 for i in range(32)])
        for i in range(32):
            for j in range(32):
                if i!=j:
                    paths=list(s.routes(d,i,j,4))
                    self.assertTrue(paths and all(len(p)<=2 for p in paths))
        for name in ('zcube','clos','roft'):
            r=s.evaluate(s.design(name),[[[0,31,5]]])
            self.assertEqual(r['fabric_links'],16 if name=='zcube' else 32)

    def test_progressive(self):
        rates=s.fair_rates({0:['a','b'],1:['a'],2:['a'],3:['b']})
        self.assertAlmostEqual(rates[3],2/3)
        times=s.transfer([(('a',),1),(('a',),3)],8*2**20/1e6)
        self.assertEqual(times,[2,4])
        self.assertEqual(s.transfer([(('a',),1),(('b',),1)],8*2**20/1e6),[1,1])

    def test_env(self):
        data=s.trace(7,4)
        env=s.Env(s.design(n=4,k=2),data)
        base=env.observe()
        obs,r=env.step(('a',0,1))
        self.assertAlmostEqual(r,base['metrics']['cost_ms']-obs['metrics']['cost_ms'])
        self.assertEqual(env.reset(),base)
        with self.assertRaises(ValueError):env.step(('a',0,-1))
        result=list(serve(['{"op":"reset","n":4,"k":2}', '{"op":"step","action":["b",0,3]}']))
        self.assertIn('reward',result[1])
        self.assertEqual(result[1]['design']['b'],[1,0,1,0])

    def test_design_replay(self):
        d=s.design(n=4,k=2)
        t=s.trace(42,4)
        winner,actions=s.search(d,t,10,42,25)
        self.assertLessEqual(s.evaluate(winner,t)['cost_ms'],s.evaluate(d,t)['cost_ms'])
        self.assertEqual((winner,actions),s.search(d,t,10,42,25))
        for candidate in (d,winner):
            topo=topology(candidate['a'],candidate['b'])
            ports=[(e['node_id'],e['interface']) for l in topo['links'] for e in l['endpoints']]
            self.assertEqual(len(set(ports)),24)
            self.assertEqual(len(config(topo)),8)

if __name__=='__main__':unittest.main()
