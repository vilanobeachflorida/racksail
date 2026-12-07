import datetime
import pathlib
import sys
import unittest
from unittest import mock

from racksail_addon import APIError
from racksail_addon.testing import ACTOR, FakePanel, Failure

from quiet import quiet

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1] / "examples"))

import chat_notifier  # noqa: E402
import deploy_guard  # noqa: E402

SLACK_ROOM = "https://hooks.slack.com/services/T000/B000/XXXX"
DISCORD_ROOM = "https://discord.com/api/webhooks/123/abc"


def setUpModule():
    quiet()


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


class Response:
    """What urlopen answers a webhook that took a post with."""

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False

    def read(self):
        return b""


class ChatNotifierTest(unittest.TestCase):
    def setUp(self):
        self.posted = []
        patch = mock.patch.object(chat_notifier, "send", lambda url, text: self.posted.append((url, text)))
        patch.start()
        self.addCleanup(patch.stop)
        self.panel = FakePanel(chat_notifier.addon)
        self.addCleanup(self.panel.close)
        # The panel keeps the rooms' webhooks as their secrets.
        self.panel.put(chat_notifier.ROOM_KIND, {"id": "room_01", "spec": {"events": ["deploys"]}})
        self.panel.put_secrets("room_01", {"url": SLACK_ROOM})
        self.panel.put(chat_notifier.ROOM_KIND, {"id": "room_02", "spec": {"events": ["backups", "deploys"]}})
        self.panel.put_secrets("room_02", {"url": DISCORD_ROOM})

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
        room = {"kind": chat_notifier.ROOM_KIND, "id": "room_03", "spec": {"url": "room_03/url.chg_01", "events": ["deploys"]}}
        self.assertEqual(self.panel.apply(room)[0], {})
        room["spec"] = {"events": ["deploys"]}
        with self.assertRaisesRegex(Failure, "has no webhook"):
            self.panel.plan(room)
        room["deleted"] = True
        self.assertEqual(self.panel.plan(room), {})

    def test_failures_never_name_a_webhook(self):
        mock.patch.stopall()
        self.panel.put(chat_notifier.ROOM_KIND, {"id": "room_03", "spec": {"events": ["backups"]}})
        self.panel.put_secrets("room_03", {"url": "https://example.com/hooks/s3cret"})
        sent = []

        def urlopen(req, timeout):
            sent.append(req.full_url)
            return Response()

        with mock.patch.object(chat_notifier.urllib.request, "urlopen", urlopen), \
                self.assertLogs("racksail_addon", "ERROR") as logs:
            self.panel.notify("backups.run.after", {"name": "nightly", "record": {"outcome": "failed"}})
        self.assertEqual(sent, [DISCORD_ROOM])
        said = "\n".join(logs.output)
        self.assertIn("posting to room_03: the webhook isn't a Slack or Discord incoming webhook", said)
        self.assertNotIn("s3cret", said)

        def unreachable(req, timeout):
            raise chat_notifier.urllib.error.URLError(f"no route to {req.full_url}")

        with mock.patch.object(chat_notifier.urllib.request, "urlopen", unreachable):
            with self.assertRaises(Exception) as caught:
                chat_notifier.send(SLACK_ROOM, "hi")
        self.assertEqual(str(caught.exception), "hooks.slack.com couldn't be reached")

    def test_webhooks_are_secret_fields(self):
        kind = next(k for k in self.panel.manifest["kinds"] if k["name"] == chat_notifier.ROOM_KIND)
        self.assertEqual(kind["secrets"], ["url"])
        self.assertIs(self.panel.perms["secrets"], True)
        ref = self.panel.resource("room_01")["spec"]["url"]
        self.assertRegex(ref, r"^room_01/url\.chg_test")
        self.assertEqual(self.panel.secrets[ref], SLACK_ROOM)
        # A change through the API keeps a webhook as the panel does, and a
        # webhook can't stand in the settings themselves.
        self.panel.perms["write"] = [{"kind": chat_notifier.ROOM_KIND}]
        client = chat_notifier.addon.panel
        cs = client.create(chat_notifier.ROOM_KIND, {"events": ["deploys"]}, secrets={"url": DISCORD_ROOM})
        rid = cs["changes"][0]["id"]
        ref = self.panel.resource(rid)["spec"]["url"]
        self.assertTrue(ref.startswith(f"{rid}/url.chg_api"), ref)
        self.assertEqual(client.secret(ref), DISCORD_ROOM)
        with self.assertRaisesRegex(APIError, "value is sent separately"):
            client.create(chat_notifier.ROOM_KIND, {"url": DISCORD_ROOM, "events": ["deploys"]})
        with self.assertRaisesRegex(APIError, "isn't a secret field"):
            client.create(chat_notifier.ROOM_KIND, {"events": ["deploys"]}, secrets={"events": "x"})
        # Clearing the field drops the reference, and a later change keeps
        # the one the field holds.
        client.update(chat_notifier.ROOM_KIND, rid, {"url": ref, "events": ["backups"]})
        self.assertEqual(self.panel.resource(rid)["spec"], {"url": ref, "events": ["backups"]})
        client.update(chat_notifier.ROOM_KIND, rid, {"url": ref, "events": ["backups"]}, secrets={"url": ""})
        self.assertEqual(self.panel.resource(rid)["spec"]["url"], "")

    def test_shapes(self):
        sent = []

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
