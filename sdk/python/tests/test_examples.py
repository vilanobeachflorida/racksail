import datetime
import pathlib
import sys
import unittest
from unittest import mock

from racksail_addon.testing import ACTOR, FakePanel, Failure

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1] / "examples"))

import chat_notifier  # noqa: E402
import deploy_guard  # noqa: E402

SLACK_ROOM = "https://hooks.slack.com/services/T000/B000/XXXX"
DISCORD_ROOM = "https://discord.com/api/webhooks/123/abc"


class DeployGuardTest(unittest.TestCase):
    def test_frozen_sites_wait(self):
        with FakePanel(deploy_guard.addon) as panel:
            change = {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01", "labels": {"deploy-freeze": "true"}}
            denied, reason = panel.validate("web.site.deploy.validate", change)
            self.assertTrue(denied)
            self.assertIn("Take the label off", reason)
            change["labels"] = {"team": "web"}
            self.assertEqual(panel.validate("web.site.deploy.validate", change), (False, ""))

    def test_dates(self):
        now = datetime.datetime(2026, 12, 24, 23, 30, tzinfo=datetime.timezone.utc)
        self.assertIn("until the end of 24 December 2026", deploy_guard.frozen("2026-12-24", now))
        self.assertIsNone(deploy_guard.frozen("2026-12-23", now))
        self.assertIsNone(deploy_guard.frozen("false", now))
        self.assertIn("neither true nor a date", deploy_guard.frozen("christmas", now))


class ChatNotifierTest(unittest.TestCase):
    def setUp(self):
        self.posted = []
        patch = mock.patch.object(chat_notifier, "send", lambda url, text: self.posted.append((url, text)))
        patch.start()
        self.addCleanup(patch.stop)
        self.panel = FakePanel(chat_notifier.addon)
        self.addCleanup(self.panel.close)
        self.panel.put(chat_notifier.ROOM_KIND, {"id": "room_01", "spec": {"url": SLACK_ROOM, "events": ["deploys"]}})
        self.panel.put(chat_notifier.ROOM_KIND, {"id": "room_02", "spec": {"url": DISCORD_ROOM, "events": ["backups", "deploys"]}})

    def test_deploys_go_to_every_room_that_asked(self):
        self.panel.observe("web.site.deploy.applied", {
            "op": "action", "action": "deploy", "kind": "web.site", "id": "site_01",
            "after": {"domains": [{"name": "example.com"}], "repository": "git@example.com:shop.git"}})
        text = f"example.com was deployed by {ACTOR['name']}."
        self.assertEqual(sorted(self.posted), [(DISCORD_ROOM, text), (SLACK_ROOM, text)])

    def test_failed_backups_go_to_the_rooms_that_asked(self):
        self.panel.notify("backups.run.after", {"name": "nightly", "record": {"outcome": "succeeded"}})
        self.panel.notify("backups.run.after", {"name": "nightly", "record": {"outcome": "failed", "message": "The disk is full."}})
        self.assertEqual(self.posted, [(DISCORD_ROOM, "The backup nightly failed. The disk is full.")])

    def test_rooms(self):
        room = {"kind": chat_notifier.ROOM_KIND, "id": "room_03", "spec": {"url": SLACK_ROOM, "events": ["deploys"]}}
        self.assertEqual(self.panel.apply(room)[0], {})
        room["spec"]["url"] = "https://example.com/hook"
        with self.assertRaisesRegex(Failure, "isn't a Slack or Discord"):
            self.panel.plan(room)
        room["deleted"] = True
        self.assertEqual(self.panel.plan(room), {})

    def test_shapes(self):
        sent = []

        class Response:
            def __enter__(self):
                return self

            def __exit__(self, *exc):
                return False

            def read(self):
                return b""

        def urlopen(req, timeout):
            sent.append((req.full_url, req.data))
            return Response()

        with mock.patch.object(chat_notifier.urllib.request, "urlopen", urlopen):
            mock.patch.stopall()
            chat_notifier.send(SLACK_ROOM, "hi")
            chat_notifier.send(DISCORD_ROOM, "hi")
        self.assertEqual(sent, [(SLACK_ROOM, b'{"text": "hi"}'),
                                (DISCORD_ROOM, b'{"content": "hi", "allowed_mentions": {"parse": []}}')])


if __name__ == "__main__":
    unittest.main()
