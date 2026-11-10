import datetime
import pathlib
import sys
import unittest
from unittest import mock

from racksail_addon.testing import FakePanel

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1] / "examples"))

import chat_notifier  # noqa: E402
import deploy_guard  # noqa: E402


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
    def test_posts_deploys_and_failed_backups(self):
        posted = []
        with mock.patch.object(chat_notifier, "post", posted.append), FakePanel(chat_notifier.addon) as panel:
            panel.observe("web.site.deploy.applied", {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01",
                                                      "after": {"domains": [{"name": "example.com"}]}})
            panel.notify("backups.run.after", {"name": "nightly", "record": {"outcome": "succeeded"}})
            panel.notify("backups.run.after", {"name": "nightly", "record": {"outcome": "failed", "message": "The disk is full."}})
        self.assertEqual(posted, ["example.com was deployed by ada.", "The backup nightly failed. The disk is full."])


if __name__ == "__main__":
    unittest.main()
