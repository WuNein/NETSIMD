"""Compile an existing design and workload outside netsimd. No topology search."""
import argparse
import json
import os
from pathlib import Path
import urllib.request as u
from sandbox import assign, validate


def compile_request(design, traffic, gbps=25):
    n, m = validate(design)
    links = {}

    def connect(a, b):
        links[a + '>' + b] = links[b + '>' + a] = gbps

    for h in range(n):
        for group in 'ab':
            connect(f'H{h}', group.upper() + str(design[group][h]))
    for i in range(m):
        for j in range(m):
            if design['kind'] == 'zcube':
                connect(f'A{i}', f'B{j}')
            else:
                for group in 'AB':
                    connect(f'{group}{i}', f'S{j}')
    batches = []
    for burst in traffic:
        flows, _ = assign(design, burst, m)
        batch = []
        for edges, size in flows:
            path = [edges[0].split('>')[0]] + [e.split('>')[1] for e in edges]
            batch.append(dict(path=path, bytes=round(size * 2**20)))
        batches.append(batch)
    return dict(links_gbps=links, batches=batches)


def simulate(request):
    url = os.getenv('NETSIM_URL', 'http://127.0.0.1:18080').rstrip('/')
    client = u.build_opener(u.ProxyHandler({}))
    req = u.Request(url + '/api/v1/simulate/flows', json.dumps(request).encode(),
                    {'Content-Type': 'application/json'})
    with client.open(req, timeout=30) as response:
        return json.load(response)


if __name__ == '__main__':
    ap = argparse.ArgumentParser()
    ap.add_argument('design', type=Path)
    ap.add_argument('trace', type=Path)
    ap.add_argument('--gbps', type=float, default=25)
    ap.add_argument('--export', action='store_true', help='only emit request JSON')
    args = ap.parse_args()
    request = compile_request(json.loads(args.design.read_text()),
                              json.loads(args.trace.read_text()), args.gbps)
    print(json.dumps(request if args.export else simulate(request), indent=2))
