import unittest
from collections import Counter
from unittest.mock import patch
from automation import faulty, schedule


class Tests(unittest.TestCase):
    def test_fans(self):
        self.assertTrue(faulty("Fan1 Abnormal\nFan2 abnormal"))
        for text in ["", "FanID Status", "Fan1 Normal\nFan2 Abnormal", "1 Abnormal", "1 Normal\n2 Normal"]:
            self.assertFalse(faulty(text))

    def test_schedule(self):
        now = 0
        calls = []
        def sleep(seconds):
            nonlocal now
            now += seconds
            if now >= 86410:
                raise KeyboardInterrupt()
        def job(name):
            calls.append((now, name))
            sleep(3)
        with patch("automation.time.monotonic", side_effect=lambda:now), patch("automation.time.sleep", side_effect=sleep), patch("automation.run_task", side_effect=job), patch("builtins.print"):
            with self.assertRaises(KeyboardInterrupt):
                schedule()
        self.assertEqual(Counter(n for t,n in calls), {"monitor":289, "backup":2})
        self.assertEqual([t for t,n in calls if n=="monitor"], list(range(0,86401,300)))
        self.assertEqual([t for t,n in calls if n=="backup"],[3,86403])
