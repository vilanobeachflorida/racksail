import json
import os
import unittest

import racksail_addon
from racksail_addon.testing import FakePanel

MANIFEST = {
    "id": "site-helper",
    "name": "Site helper",
    "version": "1.0.0",
    "license": "AGPL-3.0-or-later",
    "source": "https://example.com/site-helper",
    "author": "Example Hosting",
    "description": "Helps with sites.",
    "permissions": {
        "read": [{"kind": "web.site", "fields": ["domains"], "labels": True}],
        "write": [{"kind": "backups.policy", "fields": ["destinations"]}],
        "resources": {"cpu": "5%", "memoryMB": 32},
    },
}


def helper():
    addon = racksail_addon.Addon(MANIFEST)
    seen = []

    @addon.validate("web.site.deploy.validate", security=True, deadline_ms=1500)
    def frozen(call):
        if call.change.get("labels", {}).get("deploy-freeze") == "true":
            raise racksail_addon.Deny("Deploys of this site are frozen.")

    @addon.modify("backups.policy.create.plan")
    def second_copy(call):
        for change in call.changes:
            change["after"].setdefault("destinations", []).append("bdst_offsite")

    @addon.observe("web.site.*.applied")
    def deployed(call):
        sites = addon.panel.all("web.site")
        seen.append((call.point, call.changes[0]["after"], [s["spec"] for s in sites]))

    @addon.observe("backups.run.after")
    def backed_up(call):
        seen.append((call.point, call.data))

    @addon.system("system.caddy.config")
    def header(call):
        call.config.setdefault("headers", {})["X-Helper"] = "1"

    class Zone:
        def __init__(self, settings):
            racksail_addon.decode_settings(settings, ["secret"])
            if not settings.get("secret"):
                raise racksail_addon.Invalid("the connection needs a token as its secret")

        def zones(self):
            return ["example.com"]

        def records(self, zone):
            return [{"name": "www." + zone, "type": "A", "value": "203.0.113.10"}]

        def set_records(self, zone, set):
            seen.append(("set", zone, set))

    addon.provide_dns(Zone)

    def plan(call):
        directory = call["dir"]
        spec = call["resource"]["spec"]
        return {"steps": [racksail_addon.write_file("Write the note", os.path.join(directory, "note.txt"), spec["text"])]}

    def apply(call):
        return {"status": {"written": len(call["results"])}}

    addon.kind({"name": "helper.note", "prefix": "hnote", "scope": "server", "title": "Note", "plural": "notes",
                "description": "A note the helper writes.", "schema": {"type": "object"}}, plan, apply)

    @addon.route("GET", "/sites/{id}/hello", summary="Say hello")
    def hello(request, id):
        return {"site": id, "to": request.actor["name"]}

    @addon.screens
    def screens(request, path):
        return 200, f"<p>{path}</p>", "text/html; charset=utf-8"

    return addon, seen


class AddonTest(unittest.TestCase):
    def setUp(self):
        self.addon, self.seen = helper()
        self.panel = FakePanel(self.addon)
        self.addCleanup(self.panel.close)

    def test_health(self):
        self.assertEqual(self.panel.health(), {"status": "ok", "version": "1.0.0", "apiVersion": "v1"})

    def test_validate(self):
        change = {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01", "labels": {"deploy-freeze": "true"}}
        self.assertEqual(self.panel.validate("web.site.deploy.validate", change), (True, "Deploys of this site are frozen."))
        change["labels"] = {}
        self.assertEqual(self.panel.validate("web.site.deploy.validate", change), (False, ""))

    def test_modify_within_its_permissions(self):
        change = {"op": "create", "kind": "backups.policy", "id": "bpol_01", "after": {"destinations": ["bdst_local"]}}
        cs = self.panel.modify("backups.policy.create.plan", change)
        self.assertEqual(cs["changes"][0]["after"]["destinations"], ["bdst_local", "bdst_offsite"])

    def test_modify_beyond_its_permissions(self):
        addon = racksail_addon.Addon(MANIFEST)

        @addon.modify("backups.policy.create.plan")
        def rename(call):
            call.changes[0]["after"] = {"name": "renamed"}

        with FakePanel(addon) as panel, self.assertRaises(AssertionError):
            panel.modify("backups.policy.create.plan", {"op": "create", "kind": "backups.policy", "id": "bpol_01", "after": {"name": "x"}})

    def test_observe_reads_only_what_it_may(self):
        self.panel.put("web.site", {"id": "site_01", "spec": {"domains": [{"name": "example.com"}], "repository": "secret"}})
        change = {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01",
                  "after": {"domains": [{"name": "example.com"}], "repository": "secret"}}
        self.panel.observe("web.site.deploy.applied", change)
        point, after, sites = self.seen[0]
        self.assertEqual(point, "web.site.deploy.applied")
        self.assertEqual(after, {"domains": [{"name": "example.com"}]})
        self.assertEqual(sites, [{"domains": [{"name": "example.com"}]}])
        self.panel.notify("backups.run.after", {"name": "nightly"})
        self.assertEqual(self.seen[1], ("backups.run.after", {"name": "nightly"}))

    def test_system(self):
        self.assertEqual(self.panel.system("system.caddy.config", "caddy", {}), {"headers": {"X-Helper": "1"}})

    def test_dns(self):
        settings = {"secret": "token"}
        self.assertEqual(self.panel.provide("dns", "zones", settings), {"zones": ["example.com"]})
        self.assertEqual(self.panel.provide("dns", "records", settings, {"zone": "example.com"})["records"][0]["name"], "www.example.com")
        rs = {"name": "www.example.com", "type": "A", "values": ["203.0.113.11"]}
        self.panel.provide("dns", "set-records", settings, {"zone": "example.com", "set": rs})
        self.assertEqual(self.seen[-1], ("set", "example.com", rs))
        with self.assertRaisesRegex(racksail_addon.Error, "token"):
            self.panel.provide("dns", "zones", {})
        with self.assertRaisesRegex(racksail_addon.Error, "doesn't know"):
            self.panel.provide("dns", "zones", {"secret": "token", "acount": "x"})

    def test_kinds(self):
        plan, applied = self.panel.apply({"kind": "helper.note", "id": "hnote_01", "spec": {"text": "hello"}})
        self.assertEqual(len(plan["steps"]), 1)
        self.assertEqual(applied, {"status": {"written": 1}})
        with open(os.path.join(self.panel.kind_dir, "note.txt")) as f:
            self.assertEqual(f.read(), "hello")
        self.assertEqual(racksail_addon.check_steps("/srv/a", [racksail_addon.remove_path("Escape", "/srv/b")]),
                         ["step 1 reaches '/srv/b', outside /srv/a"])

    def test_routes_and_screens(self):
        status, body = self.panel.request("GET", "/sites/site_01/hello")
        self.assertEqual((status, json.loads(body)), (200, {"site": "site_01", "to": "ada"}))
        status, body = self.panel.screen("overview.html")
        self.assertEqual((status, body), (200, b"<p>overview.html</p>"))

    def test_panel_client_is_held_to_permissions(self):
        panel = self.addon.panel
        panel.create("backups.policy", {"destinations": ["bdst_local"]}, dry_run=True)
        self.assertEqual(self.panel.submitted[-1]["dryRun"], True)
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.delete("backups.policy", "bpol_01")
        self.assertEqual(e.exception.code, "addons.delete_denied")
        with self.assertRaises(racksail_addon.APIError):
            panel.all("mail.mailbox")

    def test_manifest(self):
        m = self.addon.manifest()
        self.assertEqual(m["permissions"]["hooks"], ["observe", "validate", "modify", "system"])
        self.assertEqual(m["provides"], ["dns"])
        self.assertEqual(m["hooks"][0], {"point": "web.site.deploy.validate", "kind": "validate", "deadline": "1500ms", "security": True})
        text = self.addon.manifest_yaml()
        self.assertTrue(text.startswith("format: 1\nid: site-helper\nname: Site helper\nversion: 1.0.0\n"), text)
        self.assertIn("  - point: web.site.deploy.validate\n    kind: validate\n    deadline: 1500ms\n    security: true\n", text)
        self.assertIn("  hooks: [observe, validate, modify, system]\n", text)
        self.assertIn('      fields: [domains]\n', text)
        self.assertEqual(self.addon.validate_manifest(), [])
        self.assertTrue(racksail_addon.match_point("web.site.*.applied", "web.site.deploy.applied"))
        self.assertFalse(racksail_addon.match_point("web.site.*.applied", "web.site.deploy.validate"))


if __name__ == "__main__":
    unittest.main()
