"""Report the local S6700 Pod once per VM (all values in MiB)."""
import argparse
import json
import time
from pathlib import Path


def mib(path):
    return {line.split(':')[0]: int(line.split()[1]) // 1024
            for line in path.read_text().splitlines() if line.endswith(' kB')}


def locate(pod):
    name = ('netsim-pod-' + pod).encode()
    for f in Path('/proc').glob('[0-9]*/cmdline'):
        try:
            args = f.read_bytes().split(b'\0')
        except (FileNotFoundError, PermissionError, ProcessLookupError):
            continue
        if args[1:3] == [b'-name', name] and b'qemu-system-' in args[0]:
            return f.parent
    raise SystemExit('Local QEMU process missing: ' + pod)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('lab', nargs='?', type=Path, default=Path('lab.json'))
    parser.add_argument('--interval', type=float, default=0, help='sample every N seconds until exit')
    args = parser.parse_args()
    nodes = json.loads(args.lab.read_text())['nodes']
    pods = {n['meta']['pod_id'] for n in nodes
            if n['driver'] == 'ensp-pod' and n['template'] == 'huaweis6700' and n['worker'] == 'local'}
    if not pods:
        raise SystemExit('No local S6700 Pod in ' + str(args.lab))
    processes = {name: locate(name) for name in pods}
    while True:
        host = mib(Path('/proc/meminfo'))
        for name, proc in processes.items():
            try:
                d = mib(proc / 'smaps_rollup')
            except (FileNotFoundError, ProcessLookupError):
                return
            print(json.dumps(dict(time=time.strftime('%T'), pod=name, pss=d['Pss'],
                                  swap=d['Swap'], available=host['MemAvailable'],
                                  host_swap=host['SwapTotal'] - host['SwapFree'])), flush=True)
        if args.interval <= 0:
            break
        time.sleep(args.interval)


if __name__ == '__main__':
    main()
