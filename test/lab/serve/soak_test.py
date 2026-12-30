"""Each check passes what is right, and catches a failure that is planted."""

import base64
import hmac
import threading
import types
import unittest

import checks
import hook

A, B = "10.242.0.31", "10.242.0.32"


def lines(*steps):
    return [f"{s} {w} {i}" for i, (s, w) in enumerate(steps)]


class Checks(unittest.TestCase):
    def bad(self, found, text):
        self.assertTrue(any(text in f for f in found), found)

    def test_ledger(self):
        good = lines((0, A), (1, A), (2, B))
        self.assertEqual(checks.ledger(good, 3, [], 2, True), [])
        self.bad(checks.ledger(good, 4, [], 2, True), "last step is 2 of 3")
        self.assertEqual(checks.ledger(good, 4, [], 2, False), [])
        self.bad(checks.ledger(good, 3, [], 1, True), "two had it at once")
        self.bad(checks.ledger(lines((0, A), (1, A), (1, B), (2, B)), 3, [], 2, True), "step 1 done twice")
        self.assertEqual(checks.ledger(lines((0, A), (1, A), (1, B), (2, B)), 3, [1], 2, True), [])
        self.bad(checks.ledger(lines((0, A), (1, A), (1, B), (1, B)), 3, [1], 2, False), "step 1 done twice")
        self.bad(checks.ledger(lines((0, A), (2, A)), 3, [], 1, True), "steps 1 to 1 lost")
        self.bad(checks.ledger(lines((0, A), (1, B), (2, A)), 3, [], 2, True), "two had it at once")
        self.bad(checks.ledger(["x"], 3, [], 2, False), "no step wrote")

    def test_ensured(self):
        self.assertEqual(checks.ensured(["0", "1"], 2, True), [])
        self.bad(checks.ensured(["0"], 2, True), "[1]")

    def test_events(self):
        self.assertEqual(checks.events([(1, 1, 10), (1, 2, 20), (2, 1, 21)]), [])
        self.bad(checks.events([(1, 1, 10), (1, 2, 25), (2, 1, 21)]), "part 1 goes on")

    def test_shown(self):
        self.assertEqual(checks.shown({"exec": 61, "script": 1, "request": 1}, 30, 2), [])
        self.bad(checks.shown({"exec": 59, "script": 1, "request": 1}, 30, 2), "59 commands are shown, of 60")
        self.bad(checks.shown({"exec": 60, "request": 1}, 30, 2), "no event 'script'")
        self.bad(checks.shown({"exec": 60, "script": 1}, 30, 2), "no event 'request'")

    def test_audit(self):
        self.assertEqual(checks.audit({"ok": 3, "denied": 1}, [1, 2, 3], [1, 2], 1, 1, 0), [])
        self.bad(checks.audit({"ok": 2}, [1, 2], [1, 3], 1, 0, 0), "gone: [3]")
        self.bad(checks.audit({"ok": 1}, [1, 2], [1, 2], 0, 0, 0), "1 entries of the audit log")
        self.bad(checks.audit({"ok": 3}, [1, 2, 3], [1], 1, 0, 0), "1 without an answer")
        self.bad(checks.audit({"ok": 1}, [1], [1], 0, 1, 0), "1 refused")

    def test_once(self):
        self.assertEqual(checks.once([(1, "a"), (2, "b")], {"a": [1, 1]}), [])
        self.bad(checks.once([(1, "a"), (2, "a")], {"a": [1]}), "as the runs [1, 2]")
        self.bad(checks.once([(1, "a")], {"a": [1, 2]}), "given the runs [1, 2]")
        self.bad(checks.once([], {"a": [1]}), "there as []")

    def test_came(self):
        good = [("a", 65, True), ("a", 121, False), ("a", 300, True), ("b", 65, False)]
        self.assertEqual(checks.came(good, 2, 0, 400), [])
        self.bad(checks.came([*good, ("a", 179, False)], 2, 0, 400), "a came twice")
        self.bad(checks.came(good, 3, 0, 400), "3 runs of schedules, and 2")
        self.bad(checks.came(good, 2, 0, 900), "b did not come for 835 s")
        self.bad(checks.came([], 0, 0, 100), "no schedule")

    def test_told(self):
        ended, held = {(1, "failed"): 5, (2, "succeeded"): 1}, {(1, "failed"): 1}
        good = [("a", 1, "failed", 0, "sent", 0), ("b", 1, "failed", 2, "sent", 0), ("c", 2, "succeeded", 0, "due", 90)]
        self.assertEqual(checks.told(ended, good, held, {}, {"a", "b"}, 100), [])
        self.assertEqual(checks.told({**ended, (1, "failed"): 7}, good, held, {(1, "failed"): 2}, {"a", "b"}, 100), [])
        self.bad(checks.told({**ended, (1, "failed"): 6}, good, held, {}, {"a", "b"}, 100), "1 runs more ended")
        self.bad(checks.told({**ended, (1, "failed"): 4}, good, held, {}, {"a", "b"}, 100), "-1 runs more ended")
        self.bad(checks.told(ended, good, held, {}, {"a"}, 100), "b was never taken")
        self.bad(checks.told(ended, good, held, {}, {"a", "b"}, 1000), "c is due since 910 s")
        self.bad(checks.told(ended, [*good[:2], ("c", 2, "succeeded", 0, "given up", 90)], held, {}, {"a", "b"}, 100), "c was given up")

    def test_hook(self):
        h = hook.Hook.__new__(hook.Hook)
        h.key, h.lock, h.got, h.refused, h.wrong = b"k", threading.Lock(), {}, 0, []
        h.dice = types.SimpleNamespace(random=lambda: luck)
        body = b'{"version": 1}'
        good = {"webhook-id": "a", "webhook-timestamp": "100", "webhook-signature": "v1," + base64.b64encode(hmac.new(b"k", b"a.100." + body, "sha256").digest()).decode()}
        luck = 0.9
        self.assertEqual([h.take(good, body, 100), h.take(good, body, 130), h.got, h.wrong], [204, 204, {"a": 2}, []])
        luck = 0.1
        self.assertEqual(h.take(good, body, 100), 503)
        luck = 0.01
        self.assertEqual([h.take(good, body, 100), h.refused], [0, 2])
        self.assertEqual([h.take(good, body + b" ", 100), h.take(good, body, 200), len(h.wrong)], [401, 401, 2])

    def test_taking(self):
        text = "host t8: cmd.ensure: another controller is taking the lease; if none is, remove /tmp/.sidera-lease"
        self.assertTrue(checks.taking(text, 100, [(None, 0), (100.05, 101)]))
        self.assertFalse(checks.taking(text, 100, [(None, 100), (200, 230), (10, 40)]))
        self.assertFalse(checks.taking(text, 100, []))
        self.assertFalse(checks.taking("no answer", 100, [(100, 101)]))

    def test_streamed(self):
        self.assertEqual(checks.streamed(["1.1", "1.2"], ["1.1", "1.2"]), [])
        self.bad(checks.streamed(["1.1"], ["1.1", "1.2"]), "missing ['1.2']")
        self.bad(checks.streamed(["1.1", "1.1"], ["1.1"]), "twice ['1.1']")
        self.bad(checks.streamed(["1.2", "1.1"], ["1.1", "1.2"]), "2 events")

    def test_stuck(self):
        self.assertEqual(checks.stuck([(1, "queued", 500)], 1000), [])
        self.bad(checks.stuck([(1, "queued", 300)], 1000), "run 1 is queued")

    def test_answers(self):
        self.assertEqual(checks.answers([(100, "500")], [(50, 60)]), [])
        self.assertEqual(checks.answers([(100, "500")], [(50, None)]), [])
        self.bad(checks.answers([(100, "500")], [(110, 120)]), "500")
        self.bad(checks.answers([(200, "500")], [(50, 60)]), "500")

    def test_secrets(self):
        self.assertEqual(checks.secrets("nothing", {"key": "hunter2", "none": ""}), [])
        self.bad(checks.secrets("a hunter2 b", {"key": "hunter2"}), "value of key")

    def test_leak(self):
        flat = [(t, 100) for t in range(0, 14400, 60)]
        self.assertEqual(checks.leak(flat), [])
        self.assertEqual(checks.leak([(t, t) for t in range(0, 3000, 60)]), [])
        self.bad(checks.leak([(t, 100 + t / 60) for t in range(0, 14400, 60)]), "grew")
        floor = checks.FLOORS["connections"]
        self.assertEqual(checks.leak([(t, 3 + t // 60 % 5) for t in range(0, 14400, 60)], floor=floor), [])
        self.bad(checks.leak([(t, 3 + t // 1200) for t in range(0, 14400, 60)], floor=floor), "grew")


if __name__ == "__main__":
    unittest.main()
