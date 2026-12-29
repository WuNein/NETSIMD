"""Match RADIUS Start/Stop by user and session, including the server response."""
import re
from collections import defaultdict
from assisted import call, sid, pcs


def verify(log):
    records = defaultdict(dict)
    for line in log.splitlines():
        m = re.match(r'^\((\d+)\)   (User-Name|Acct-Session-Id|Acct-Status-Type) = "?([^" ]+)"?$', line)
        if m:
            records[m[1]][m[2]] = m[3]
        m = re.match(r'^\((\d+)\) Sent Accounting-Response ', line)
        if m:
            records[m[1]]["response"] = True
    sessions = defaultdict(list)
    for r in records.values():
        if r.get("response") and r.get("Acct-Status-Type") in ("Start", "Stop"):
            sessions[r["User-Name"],r["Acct-Session-Id"]].append(r["Acct-Status-Type"])
    for user in pcs.values():
        matches = [key for (name,key),events in sessions.items()
                   if name == user and events == ["Start","Stop"]]
        if not matches:
            raise RuntimeError(f"{user}: missing acknowledged accounting pair")
        print(user, matches[-1], "Start + Stop confirmed")


if __name__=="__main__":
    verify(call("docker","logs",sid+"-radius"))
