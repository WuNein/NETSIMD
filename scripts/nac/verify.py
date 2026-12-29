from config import push
from concurrent.futures import ThreadPoolExecutor

def check(t):
    users = ("market", "procure") if t == 1 else ("finance", "hr")
    return push(f"AGG{t}", [
        "screen-length 0 temporary", "system-view",
        *(f"test-aaa {user} Huawei@123 radius-template Employee" for user in users),
        "return", "display dot1x", "display mac-authen", "display access-user"
    ])

with ThreadPoolExecutor(2) as pool:
    results=list(pool.map(check,[1,2]))
raise SystemExit(0 if all(results) else 1)
