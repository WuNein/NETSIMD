"""Validate FreeRADIUS authorization and accounting against lab endpoints."""
from collections import defaultdict
import re


def records(log):
    requests = defaultdict(dict)
    for line in log.splitlines():
        match = re.match(r'^\((\d+)\)\s+(User-Name|Acct-Session-Id|Acct-Status-Type|Tunnel-Private-Group-Id)(?::\d+)? = "?([^" ]+)"?$', line)
        if match:
            requests[match[1]][match[2]] = match[3].lower()
        sent = re.match(r'^\((\d+)\) Sent (Access-Accept|Accounting-Response) .* to ([0-9.]+):', line)
        if sent:
            requests[sent[1]].update(reply=sent[2], destination=sent[3])
    return list(requests.values())


def acknowledged(events, user, pool, nas):
    matching = [e for e in events if e.get("User-Name") == user and e.get("destination") == nas]
    accepted = {e.get("Acct-Session-Id") for e in matching
                if e["reply"] == "Access-Accept" and e.get("Tunnel-Private-Group-Id") == pool}
    starts = {e.get("Acct-Session-Id") for e in matching
              if e["reply"] == "Accounting-Response" and e.get("Acct-Status-Type") == "start"}
    return bool(accepted & starts)
