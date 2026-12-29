import time
from cli import ThreadPoolExecutor, nodes, run

def login(n):
    cmd=""
    for _ in range(600):
        try:
            tail=run(n,[cmd]).strip().splitlines()[-1:]
        except (TimeoutError, ConnectionError, EOFError):
            time.sleep(2)
            cmd=""
            continue
        prompt="".join(tail).strip()
        if prompt.startswith("<") and prompt.endswith(">"):
            print(n,prompt,flush=True)
            return
        if prompt.lower().endswith("password:"):
            cmd="Huawei@123"
        elif "[Y/N]" in prompt.upper():
            cmd="n"
        else:
            cmd=""
            time.sleep(2)
    raise RuntimeError(n)

if __name__=="__main__":
    import sys
    with ThreadPoolExecutor(6) as pool:
        list(pool.map(login,sys.argv[1:] or [n for n in nodes if "telnet" in nodes[n]["access"]]))
