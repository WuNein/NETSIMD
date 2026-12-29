"""Regression checks using a saved, isolated switch run."""
import unittest
from pathlib import Path

from session_log import acknowledged, records


class RadiusTest(unittest.TestCase):
    def setUp(self):
        self.events = records((Path(__file__).parent/"evidence/native-retest.txt").read_text())

    def test_assigned_pools(self):
        self.assertTrue(acknowledged(self.events, "525400010400", "procure", "10.1.60.1"))
        self.assertTrue(acknowledged(self.events, "525400010000", "hr", "10.1.60.3"))

    def test_wrong_nas_or_pool(self):
        self.assertFalse(acknowledged(self.events, "525400010400", "procure", "10.1.60.3"))
        self.assertFalse(acknowledged(self.events, "525400010400", "hr", "10.1.60.1"))

    def test_rejected_fallback(self):
        self.assertFalse(acknowledged(self.events, "525400010800", "market", "10.1.60.1"))

    def test_missing_start(self):
        no_start = [e for e in self.events if "Acct-Status-Type" not in e]
        self.assertFalse(acknowledged(no_start, "525400010000", "hr", "10.1.60.3"))

    def test_different_session(self):
        events = records((Path(__file__).parent/"evidence/direct-reject.txt").read_text())
        self.assertTrue(acknowledged(events, "market", "market", "10.1.60.1"))
        for event in events:
            if event.get("Acct-Status-Type") == "start":
                event["Acct-Session-Id"] = "another-session"
        self.assertFalse(acknowledged(events, "market", "market", "10.1.60.1"))

    def test_full_topology_accounting(self):
        events = records((Path(__file__).parent/"evidence/native-accounting.txt").read_text())
        sessions = {}
        for event in events:
            if event.get("reply") == "Accounting-Response":
                key = event["User-Name"], event["Acct-Session-Id"]
                sessions.setdefault(key, []).append(event["Acct-Status-Type"])
        self.assertEqual(len(sessions), 6)
        self.assertEqual({name for name, _ in sessions},
                         {"market","procure","finance","hr","525400010600","525400010100"})
        for statuses in sessions.values():
            self.assertEqual(statuses, ["start","stop"])
