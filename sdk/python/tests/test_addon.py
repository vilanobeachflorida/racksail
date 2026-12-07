import base64
import contextlib
import copy
import datetime
import io
import json
import os
import pathlib
import socket
import subprocess
import sys
import tempfile
import textwrap
import threading
import time
import unittest

import racksail_addon
from racksail_addon import _yaml
from racksail_addon.testing import FakePanel, Failure, diff

from quiet import quiet


def setUpModule():
    quiet()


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
        "write": [{"kind": "backups.policy", "fields": ["destinations", "retention.days"]}],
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

    @addon.route("POST", "/notes", summary="Keep a note")
    def keep(request):
        note = request.json()
        seen.append(("note", note))
        return 201, {"kept": note["text"]}

    @addon.route("PUT", "/notes/{id}", summary="Replace a note")
    def replace(request, id):
        return {"id": id, "bytes": len(request.body()), "chunked": request.headers.get("Transfer-Encoding") == "chunked"}

    @addon.route("DELETE", "/notes/{id}", summary="Forget a note")
    def forget(request, id):
        return 204, b""

    @addon.screens
    def screens(request, path):
        return 200, f"<p>{path}</p>", "text/html; charset=utf-8"

    return addon, seen


def bare(**extra):
    m = copy.deepcopy(MANIFEST)
    m.update(extra)
    return racksail_addon.Addon(m)


class AddonTest(unittest.TestCase):
    def setUp(self):
        self.addon, self.seen = helper()
        self.panel = FakePanel(self.addon)
        self.addCleanup(self.panel.close)
        self.panel.kind_title("backups.policy", "Backup policy")

    def test_health(self):
        self.assertEqual(self.panel.health(), {"status": "ok", "version": "1.0.0", "apiVersion": "v1"})

    def test_validate(self):
        change = {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01", "labels": {"deploy-freeze": "true"}}
        self.assertEqual(self.panel.validate("web.site.deploy.validate", change), (True, "Deploys of this site are frozen."))
        change["labels"] = {}
        self.assertEqual(self.panel.validate("web.site.deploy.validate", change), (False, ""))

    def test_validate_sees_one_change_of_a_set(self):
        cs = self.panel.change_set(
            {"op": "update", "kind": "backups.policy", "id": "bpol_01", "before": {"destinations": []}, "after": {"destinations": ["bdst_a"]}},
            {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01", "labels": {"deploy-freeze": "true"}},
        )
        self.assertEqual(cs["title"], "Update backup policy and deploy site")
        self.assertEqual(cs["risk"], "medium")
        self.assertEqual(self.panel.validate_set("web.site.deploy.validate", cs, 1), (True, "Deploys of this site are frozen."))

    def test_modify_within_its_permissions(self):
        change = {"op": "create", "kind": "backups.policy", "id": "bpol_01", "after": {"destinations": ["bdst_local"]}}
        cs = self.panel.modify("backups.policy.create.plan", change)
        self.assertEqual(cs["changes"][0]["after"]["destinations"], ["bdst_local", "bdst_offsite"])
        self.assertEqual(cs["changes"][0]["diff"], [{"path": "destinations", "op": "add", "after": ["bdst_local", "bdst_offsite"]}])
        self.assertEqual(cs["contributions"][0]["changes"], [0])
        self.assertEqual(cs["contributions"][0]["source"], {"type": "addon", "name": "site-helper", "hook": "backups.policy.create.plan"})

    def test_modify_beyond_its_permissions(self):
        addon = bare()

        @addon.modify("backups.policy.*.plan")
        def rename(call):
            call.changes[0]["after"]["name"] = "renamed"

        with FakePanel(addon) as panel, self.assertRaisesRegex(AssertionError, "changed name"):
            panel.modify("backups.policy.create.plan", {"op": "create", "kind": "backups.policy", "id": "bpol_01", "after": {"name": "x"}})

    def test_modify_nested_fields(self):
        addon = bare()

        @addon.modify("backups.policy.update.plan")
        def keep(call):
            call.changes[0]["after"]["retention"]["days"] = 30
            if call.change_set["changes"][0]["id"] == "bpol_02":
                call.changes[0]["after"]["retention"]["copies"] = 9

        before = {"retention": {"days": 7, "copies": 2}, "name": "nightly"}
        with FakePanel(addon) as panel:
            cs = panel.modify("backups.policy.update.plan", {"op": "update", "kind": "backups.policy", "id": "bpol_01",
                                                              "before": before, "after": before})
            self.assertEqual(cs["changes"][0]["after"], {"retention": {"days": 30, "copies": 2}, "name": "nightly"})
            self.assertEqual(cs["changes"][0]["diff"], [{"path": "retention.days", "op": "replace", "before": 7, "after": 30}])
            with self.assertRaisesRegex(AssertionError, "retention.copies"):
                panel.modify("backups.policy.update.plan", {"op": "update", "kind": "backups.policy", "id": "bpol_02",
                                                            "before": before, "after": before})

    def test_modify_adds_changes_and_effects(self):
        addon = bare()

        @addon.modify("backups.policy.create.plan")
        def offsite(call):
            call.add({"op": "create", "kind": "backups.policy", "after": {"destinations": ["bdst_offsite"]}})
            call.add_effect({"type": "network", "action": "notify", "target": "offsite.example.com"})

        with FakePanel(addon) as panel:
            panel.defaults("backups.policy", {"retention": {"days": 7}})
            cs = panel.modify("backups.policy.create.plan", {"op": "create", "kind": "backups.policy", "id": "bpol_01",
                                                              "after": {"destinations": ["bdst_local"]}})
            added = cs["changes"][1]
            self.assertEqual(added["source"], {"type": "addon", "name": "site-helper", "hook": "backups.policy.create.plan"})
            self.assertEqual(added["after"], {"destinations": ["bdst_offsite"], "retention": {"days": 7}})
            self.assertTrue(added["id"])
            self.assertEqual(cs["effects"][0]["contributor"], "addon:site-helper")
            self.assertEqual(cs["contributions"][0]["changes"], [1])
            self.assertEqual(cs["contributions"][0]["effects"], [0])

    def test_modify_may_not_add_what_it_may_not_write(self):
        for added, refused in (
            ({"op": "create", "kind": "web.site", "after": {"domains": []}}, "web.site"),
            ({"op": "create", "kind": "backups.policy", "after": {"name": "x"}}, "name"),
            ({"op": "delete", "kind": "backups.policy", "id": "bpol_01"}, "delete"),
            ({"op": "create", "kind": "backups.policy", "labels": {"a": "b"}, "after": {}}, "labels"),
        ):
            addon = bare()

            @addon.modify("backups.policy.create.plan")
            def add(call, added=added):
                call.add(added)

            with self.subTest(added=added), FakePanel(addon) as panel, self.assertRaisesRegex(AssertionError, refused):
                panel.put("backups.policy", {"id": "bpol_01", "spec": {}})
                panel.modify("backups.policy.create.plan", {"op": "create", "kind": "backups.policy", "id": "bpol_09", "after": {}})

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

    def test_change_sets_hide_what_it_may_not_read(self):
        cs = self.panel.change_set({"op": "update", "kind": "mail.mailbox", "id": "mbox_01", "before": {"quota": 1},
                                    "after": {"quota": 2}, "labels": {"team": "a"}})
        sent = self.panel.grants.filter_set(cs)
        # A planned change hasn't started, so it has no state of its own.
        self.assertEqual(sent["changes"][0], {"op": "update", "kind": "mail.mailbox", "id": "mbox_01", "scope": {"level": "server"},
                                              "source": {"type": "request"}})
        self.assertEqual(diff({"a": [1, 2], "b": {"c": True}}, {"a": [1], "b": {"c": True}, "d e": 1}),
                         [{"path": "a[1]", "op": "remove", "before": 2}, {"path": '["d e"]', "op": "add", "after": 1}])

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
        with self.assertRaises(Failure) as e:
            self.panel.provide("dns", "records", settings, {"zone": "example.com", "type": "A"})
        self.assertEqual((e.exception.status, e.exception.code), (422, "addon.invalid"))

    def test_kinds(self):
        plan, applied = self.panel.apply({"kind": "helper.note", "id": "hnote_01", "spec": {"text": "hello"}})
        self.assertEqual(len(plan["steps"]), 1)
        self.assertEqual(applied, {"status": {"written": 1}})
        with open(os.path.join(self.panel.kind_dir, "note.txt")) as f:
            self.assertEqual(f.read(), "hello")

    def test_check_steps(self):
        write = racksail_addon.write_file
        self.assertEqual(racksail_addon.check_steps("/srv/a", [racksail_addon.remove_path("Escape", "/srv/b")]),
                         ["step 1 reaches '/srv/b', outside /srv/a"])
        self.assertEqual(racksail_addon.check_steps("/srv/a", [write("Note", "/srv/a/note/", "x")]),
                         ["step 1 reaches '/srv/a/note/', outside /srv/a"])
        self.assertEqual(racksail_addon.check_steps("/srv/a", [write("Note", "/srv/a/../a/note", "x")]),
                         ["step 1 reaches '/srv/a/../a/note', outside /srv/a"])
        owned = write("Note", "/srv/a/note", "x")
        owned["input"]["owner"] = "www-data"
        self.assertEqual(racksail_addon.check_steps("/srv/a", [owned]),
                         ["step 1 gives '/srv/a/note' an owner; what a kind's plan writes belongs to root"])
        self.assertEqual(racksail_addon.check_steps("/srv/a", [write("Note", "/srv/a/x/note", "x"), {"op": "RunCommand", "input": {}}]),
                         ["step 2 uses 'RunCommand', which a kind's plan may not"])

    def test_routes_and_screens(self):
        status, body = self.panel.request("GET", "/sites/site_01/hello")
        self.assertEqual((status, json.loads(body)), (200, {"site": "site_01", "to": "ada"}))
        status, body = self.panel.screen("overview.html")
        self.assertEqual((status, body), (200, b"<p>overview.html</p>"))

    def test_route_bodies_come_in_chunks(self):
        status, body = self.panel.request("POST", "/notes", {"text": "hello"})
        self.assertEqual((status, json.loads(body)), (201, {"kept": "hello"}))
        self.assertEqual(self.seen[-1], ("note", {"text": "hello"}))
        status, body = self.panel.request("PUT", "/notes/n1", "x" * 70000)
        self.assertEqual((status, json.loads(body)), (200, {"id": "n1", "bytes": 70000, "chunked": True}))
        self.assertEqual(self.panel.request("DELETE", "/notes/n1"), (204, b""))

    def test_route_problems(self):
        sock = self.panel._addon_sock
        for method, path, status, code in (("GET", "/routes/nowhere", 404, "addon.not_found"),
                                           ("PATCH", "/routes/notes/n1", 405, "addon.method_not_allowed"),
                                           ("POST", "/hooks/web.site.create.validate", 404, "addon.no_hook"),
                                           ("POST", "/provide/billing/charge", 404, "addon.no_method"),
                                           ("POST", "/kinds/helper.other/plan", 404, "addon.no_kind")):
            with self.subTest(path=path):
                got_status, raw = exchange(sock, [request(method, path, b'{"kind":"validate"}')])[0]
                problem = json.loads(raw)
                self.assertEqual((got_status, problem["status"], problem["code"]), (status, status, code))
                self.assertTrue(problem["detail"])
        status, raw = exchange(sock, [request("POST", "/routes/notes", b"{not json", chunked=True)])[0]
        self.assertEqual((status, json.loads(raw)["code"]), (400, "addon.bad_request"))

    def test_calls_the_protocol_doesnt_allow(self):
        # A call the add-on can't read is the panel's mistake, answered as
        # one, and not the add-on failing.
        for path, body, said in (
            ("/provide/dns/zones", b"[]", "it isn't an object"),
            ("/provide/dns/zones", b'{"input": "zones"}', "its input isn't an object"),
            ("/provide/dns/zones", b'{"input": {"settings": ["token"]}}', "its input.settings isn't an object"),
            ("/kinds/helper.note/plan", b'"note"', "it isn't an object"),
            ("/kinds/helper.note/plan", b'{"resource": []}', "its resource isn't an object"),
            ("/kinds/helper.note/apply", b'{"resource": {}, "results": {}}', "its results isn't a list"),
            ("/kinds/helper.note/plan", b'{"resource": {}, "dir": 1}', "its dir isn't a string"),
        ):
            with self.subTest(path=path, body=body):
                status, raw = exchange(self.panel._addon_sock, [request("POST", path, body)])[0]
                problem = json.loads(raw)
                self.assertEqual((status, problem["code"]), (400, "addon.bad_call"))
                self.assertIn(said, problem["detail"])

    def test_methods_take_any_input(self):
        # What a method takes is its capability's to say, which the protocol
        # leaves open, as the Go and TypeScript SDKs do; the typed helpers
        # refuse what isn't theirs as the add-on's own answer.
        addon = bare()
        got = []
        addon.provide("registrar", "check")(lambda settings, given: got.append(given) or {"checked": True})
        addon.provide_dns(lambda settings: None)
        with FakePanel(addon) as panel:
            for given in (1, "example.com", [1, 2], False, 0, {"domain": "example.com"}):
                self.assertEqual(panel.provide("registrar", "check", {}, given), {"checked": True})
            status, raw = exchange(panel._addon_sock, [request("POST", "/provide/registrar/check", b'{"input": {"settings": {}}}')])[0]
            self.assertEqual((status, json.loads(raw)), (200, {"checked": True}))
            with self.assertRaises(Failure) as refused:
                panel.provide("dns", "records", {}, 1)
            self.assertEqual((refused.exception.status, refused.exception.code), (422, "addon.invalid"))
        self.assertEqual(got, [1, "example.com", [1, 2], False, 0, {"domain": "example.com"}, {}])

    def test_keep_alive_after_a_chunked_body(self):
        # The first route never reads its body; what is left of it must not
        # be taken for the next request on the connection.
        body = json.dumps({"text": "x" * 5000}).encode()
        answers = exchange(self.panel._addon_sock, [
            request("PUT", "/routes/notes/n1", body, chunked=True, keep_alive=True),
            request("DELETE", "/routes/notes/n2", body, chunked=True, keep_alive=True),
            request("POST", "/routes/notes", body, chunked=True),
        ])
        self.assertEqual([a[0] for a in answers], [200, 204, 201])

    def test_bodies_beyond_the_limit(self):
        status, raw = exchange(self.panel._addon_sock, [request("POST", "/routes/notes", b"", chunked=True,
                                                                 chunks=[b"x" * (1 << 20)] * 9)])[0]
        self.assertEqual((status, json.loads(raw)["code"]), (413, "addon.too_large"))

    def test_panel_client_is_held_to_permissions(self):
        panel = self.addon.panel
        panel.create("backups.policy", {"destinations": ["bdst_local"]}, dry_run=True)
        self.assertEqual(self.panel.submitted[-1]["dryRun"], True)
        self.panel.put("backups.policy", {"id": "bpol_01", "spec": {"destinations": [], "name": "nightly"}})
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.delete("backups.policy", "bpol_01")
        self.assertEqual(e.exception.code, "core.forbidden")
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.update("backups.policy", "bpol_01", {"destinations": [], "name": "renamed"})
        self.assertEqual(e.exception.code, "addons.field_denied")
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.all("mail.mailbox")
        self.assertEqual(e.exception.code, "core.forbidden")
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.update("backups.policy", "bpol_01", None, labels={"a": "b"})
        self.assertEqual(e.exception.code, "core.invalid")

    def test_panel_client_changes(self):
        panel = self.addon.panel
        self.panel.defaults("backups.policy", {"schedule": "daily", "retention": {"days": 7}})
        cs = panel.create("backups.policy", {"destinations": ["bdst_local"]})
        created = cs["changes"][0]
        self.assertEqual((cs["state"], created["state"]), ("applied", "done"))
        self.assertEqual(cs["actor"]["type"], "addon")
        self.assertEqual(cs["title"], "Create backup policy")
        self.assertEqual(created["diff"][0], {"path": "destinations", "op": "add", "after": ["bdst_local"]})
        rid = created["id"]
        self.assertEqual(self.panel.resource(rid)["spec"], {"destinations": ["bdst_local"], "schedule": "daily", "retention": {"days": 7}})
        spec = {"destinations": ["bdst_a"], "schedule": "daily", "retention": {"days": 3}}
        cs = panel.update("backups.policy", rid, spec)
        self.assertEqual([d["path"] for d in cs["changes"][0]["diff"]], ["destinations[0]", "retention.days"])
        self.assertEqual(self.panel.resource(rid)["spec"]["retention"], {"days": 3})
        # An update replaces the whole spec, so leaving a field out takes it
        # away, which the add-on may not do to fields it may not write.
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.update("backups.policy", rid, {"destinations": []})
        self.assertEqual(e.exception.code, "addons.field_denied")
        spec["destinations"] = []
        again = panel.update("backups.policy", rid, spec, idempotency_key="k1")
        self.assertEqual(panel.update("backups.policy", rid, spec, idempotency_key="k1"), again)
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.update("backups.policy", rid, spec, revision=1)
        self.assertEqual(e.exception.code, "core.conflict")
        with self.assertRaises(racksail_addon.APIError) as e:
            panel.create("backups.policy", {"destinations": []}, id=rid)
        self.assertEqual(e.exception.code, "core.already_exists")

    def test_panel_shapes_change_sets(self):
        @self.panel.on_change
        def effects(cs):
            cs["effects"].append({"type": "network", "action": "open", "target": "tcp/873"})
            cs["risk"] = "high"

        cs = self.addon.panel.create("backups.policy", {"destinations": ["bdst_local"]}, dry_run=True)
        self.assertEqual((cs["state"], cs["risk"], cs["effects"][0]["target"]), ("planned", "high", "tcp/873"))

    def test_panel_client_reads(self):
        for i in range(3):
            self.panel.put("web.site", {"id": f"site_0{i}", "labels": {"team": "web" if i else "mail"},
                                        "spec": {"domains": [{"name": f"{i}.example.com"}], "repository": "secret"}})
        page = self.addon.panel.list("web.site", limit=2)
        self.assertEqual([s["id"] for s in page["items"]], ["site_00", "site_01"])
        self.assertEqual(page["items"][0]["spec"], {"domains": [{"name": "0.example.com"}]})
        self.assertEqual(len(self.addon.panel.all("web.site")), 3)
        self.assertEqual([s["id"] for s in self.addon.panel.all("web.site", label="team=web")], ["site_01", "site_02"])
        with self.assertRaises(racksail_addon.APIError) as e:
            self.addon.panel.list("web.site", q="shop")
        self.assertEqual(e.exception.code, "addons.query_denied")
        with self.assertRaises(racksail_addon.APIError) as e:
            self.addon.panel.secret("site_01/deploy-key")
        self.assertEqual(e.exception.code, "addons.no_secrets")

    def test_panel_client_reads_the_secrets_its_fields_hold(self):
        # One that may read some fields of a kind reads only the secrets
        # those fields hold.
        self.panel.perms["secrets"] = True
        self.panel.put("web.site", {"id": "site_01", "spec": {"domains": [{"name": "example.com", "key": "site_01/tls-key"}]}})
        self.panel.put_secret("site_01/tls-key", "pem")
        refs = self.panel.put_secrets("site_01", {"deployKey": "k"})
        self.assertRegex(refs["deployKey"], r"^site_01/deploy-key\.chg_test\d+$")
        self.assertEqual(self.panel.resource("site_01")["spec"]["deployKey"], refs["deployKey"])
        self.assertEqual(self.addon.panel.secret("site_01/tls-key"), "pem")
        with self.assertRaises(racksail_addon.APIError) as e:
            self.addon.panel.secret(refs["deployKey"])
        self.assertEqual(e.exception.code, "core.not_found")
        self.assertEqual(self.panel.put_secrets("site_09", {"deployKey": "k"}), {})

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
        self.assertTrue(racksail_addon.match_point("web.*s.*.applied", "web.sites.deploy.applied"))
        self.assertFalse(racksail_addon.match_point("web.site.*.applied", "web.site.deploy.validate"))
        self.assertFalse(racksail_addon.match_point("web.*", "web.site.deploy"))


class DeadlineTest(unittest.TestCase):
    def test_stops_waiting_for_an_observe_hook_once_its_time_is_up(self):
        addon = bare()
        self.assertEqual(addon.observe_timeout, 60)
        addon.observe_timeout = 0.05
        release = threading.Event()
        self.addCleanup(release.set)
        left = []

        @addon.observe("backups.run.after")
        def stuck(call):
            left.append(call.time_left())
            # Waits on something that answers late, looking at nothing else.
            release.wait(10)

        with FakePanel(addon) as panel, self.assertLogs("racksail_addon", "WARNING") as logs:
            started = time.monotonic()
            panel.notify("backups.run.after", {"name": "nightly"})
            self.assertLess(time.monotonic() - started, 5, "the add-on waited for the hook past its time")
        self.assertTrue(0 < left[0] <= 0.05, left)
        self.assertEqual(logs.output, ["WARNING:racksail_addon:an observe hook at backups.run.after ran for 0.05 s, "
                                       "as long as observe hooks may, so the add-on stopped waiting for it"])

    def test_hooks_know_when_the_panel_stops_waiting(self):
        addon = bare()
        left = {}
        addon.validate("web.site.deploy.validate", deadline_ms=1500)(lambda call: left.setdefault("validate", call.time_left()))
        addon.modify("backups.policy.create.plan")(lambda call: left.setdefault("modify", call.time_left()))
        with FakePanel(addon) as panel:
            panel.validate("web.site.deploy.validate", {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01"})
            panel.modify("backups.policy.create.plan", {"op": "create", "kind": "backups.policy", "id": "bpol_01", "after": {}})
        self.assertTrue(1 < left["validate"] <= 1.5, left)
        self.assertTrue(1 < left["modify"] <= 2, left)
        self.assertIsNone(racksail_addon.Call({}).time_left())


class QuietTest(unittest.TestCase):
    # The tests make the add-on refuse calls, and it logs each refusal as a
    # warning: those stay out of make check's output, which keeps to what
    # went wrong, while an error the add-on logs still shows there.
    def test_refusals_stay_out_of_the_output_and_errors_dont(self):
        addon = bare()
        addon.provide_dns(lambda settings: None)

        @addon.route("POST", "/fail", summary="Fail")
        def fail(request):
            raise RuntimeError("the disk is full")

        with FakePanel(addon) as panel:
            with contextlib.redirect_stderr(io.StringIO()) as output, self.assertRaises(Failure):
                panel.provide("dns", "records", {}, 1)
            self.assertEqual(output.getvalue(), "")
            # The add-on still logs the refusal, for whoever runs it.
            with self.assertLogs("racksail_addon", "WARNING") as logs, self.assertRaises(Failure):
                panel.provide("dns", "records", {}, 1)
            self.assertEqual(logs.output, ["WARNING:racksail_addon:answering POST /provide/dns/records: "
                                           "the records call can't be read: it isn't an object"])
            with contextlib.redirect_stderr(io.StringIO()) as output:
                status, _ = panel.request("POST", "/fail")
            self.assertEqual(status, 500)
            self.assertIn("answering POST /routes/fail", output.getvalue())
            self.assertIn("RuntimeError: the disk is full", output.getvalue())


class ListenTest(unittest.TestCase):
    def test_serves_the_socket_systemd_passed(self):
        # systemd passes the listening socket as the process's descriptor 3.
        # The server takes it, and closes the socket it made of its own,
        # which would otherwise be left for the collector.
        child = textwrap.dedent("""
            import json, os, socket, sys, threading, warnings
            import racksail_addon
            os.dup2(int(sys.argv[1]), 3)
            os.environ.update(LISTEN_FDS="1", LISTEN_PID=str(os.getpid()))
            addon = racksail_addon.Addon(json.loads(sys.argv[2]))
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always")
                server = addon.listen()
            t = threading.Thread(target=server.handle_request)
            t.start()
            with socket.socket(socket.AF_UNIX) as s:
                s.connect(sys.argv[3])
                s.sendall(b"GET /ui/home HTTP/1.1\\r\\nHost: addon\\r\\nConnection: close\\r\\n\\r\\n")
                status = s.makefile("rb").readline().split()[1].decode()
            t.join()
            print(json.dumps({"fd": server.socket.fileno(), "status": status, "warnings": [str(w.message) for w in caught]}))
        """)
        env = dict(os.environ, PYTHONPATH=str(pathlib.Path(racksail_addon.__file__).resolve().parents[1]))
        with tempfile.TemporaryDirectory(dir="/tmp") as d, socket.socket(socket.AF_UNIX) as listener:
            path = os.path.join(d, "addon.sock")
            listener.bind(path)
            listener.listen()
            out = subprocess.run([sys.executable, "-B", "-c", child, str(listener.fileno()), json.dumps(MANIFEST), path],
                                 pass_fds=(listener.fileno(),), env=env, capture_output=True, text=True, timeout=30)
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertEqual(json.loads(out.stdout), {"fd": 3, "status": "404", "warnings": []})


class ManifestTest(unittest.TestCase):
    def problems(self, addon):
        return "\n".join(addon.validate_manifest())

    def test_overlapping_hooks(self):
        addon = bare()
        addon.validate("web.site.*.validate")(lambda call: None)
        addon.validate("web.*.deploy.validate")(lambda call: None)
        addon.observe("web.site.*.applied")(lambda call: None)
        addon.validate("web.site.*.applied")(lambda call: None)
        self.assertIn("the validate hooks on web.site.*.validate and web.*.deploy.validate cover the same points", self.problems(addon))
        self.assertNotIn("applied", self.problems(addon))
        with FakePanel(bare()) as panel:
            self.assertIsNotNone(panel)
        with self.assertRaisesRegex(AssertionError, "cover the same points"):
            FakePanel(addon)

    def test_routes_need_a_summary(self):
        addon = bare(routes=[{"method": "GET", "path": "/a"}])
        self.assertIn("summary", self.problems(addon))
        addon = bare(routes=[{"method": "GET", "path": "/a", "summary": "A", "auth": "none"}])
        self.assertIn("auth", self.problems(addon))

    def test_what_the_panel_refuses(self):
        for extra, problem in (
            ({"hooks": [{"point": "web.site.deploy.validate", "kind": "validate", "deadline": "90s"}]}, "deadline"),
            ({"hooks": [{"point": "web.site.deploy.validate", "kind": "validate", "deadline": "soon"}]}, "deadline"),
            ({"hooks": [{"point": "web.site.?.validate", "kind": "validate"}]}, "point"),
            ({"provides": ["teleport"]}, "teleport"),
            ({"permissions": {"read": [{"kind": "web.site", "fields": "domains"}]}}, "fields"),
            ({"permissions": {"network": "example.com"}}, "network"),
            ({"colour": "blue"}, "colour"),
            ({"version": "one"}, "version"),
            ({"source": "ftp://example.com"}, "source"),
            ({"apiVersions": ["v0"]}, "v0"),
            ({"ui": [{"type": "column", "label": "B", "kind": "web.site", "path": "/b"}]}, "GET routes"),
            ({"ui": [{"type": "popup", "label": "B"}]}, "popup"),
        ):
            with self.subTest(extra=extra):
                self.assertIn(problem, self.problems(bare(**extra)))

    def test_kinds(self):
        addon = bare()
        addon.kind({"name": "core.extra", "prefix": "wx", "scope": "server", "title": "Extra", "plural": "extras",
                    "description": "x", "schema": {"type": "object"}}, lambda c: {}, lambda c: {})
        self.assertIn("core.extra", self.problems(addon))
        addon = bare()
        addon.kind({"name": "helper.note", "prefix": "hnote", "scope": "everywhere", "title": "Note", "plural": "notes",
                    "description": "x", "schema": {"type": "object"},
                    "actions": [{"name": "Print", "summary": "Print it", "risk": "huge"}]}, lambda c: {}, lambda c: {})
        problems = self.problems(addon)
        for part in ("everywhere", "Print", "risk"):
            self.assertIn(part, problems)

    def test_secret_fields(self):
        schema = {"type": "object", "properties": {
            "token": {"type": "string"}, "port": {"type": "integer"},
            "auth": {"type": "object", "properties": {"apiKey": {"type": "string"}}}}}

        def problems(secrets, reads=True):
            addon = bare(permissions={"secrets": True} if reads else {})
            addon.kind({"name": "helper.note", "prefix": "hnote", "scope": "server", "title": "Note", "plural": "notes",
                        "description": "x", "schema": schema, "secrets": secrets}, lambda c: {}, lambda c: {})
            return self.problems(addon)

        self.assertEqual(problems(["token", "auth.apiKey"]), "")
        for secrets, reads, problem in (
            (["token"], False, "reads with secrets under permissions"),
            (["Token"], True, "camelCase names joined by dots"),
            (["a" * 49], True, "at most 48 characters"),
            (["token", "token"], True, "names the secret field token twice"),
            (["auth.secret"], True, "isn't a property of the schema"),
            (["port"], True, "must have type string"),
            ("token", True, "must be a list of fields"),
        ):
            with self.subTest(secrets=secrets):
                self.assertIn(problem, problems(secrets, reads))

    def test_yaml(self):
        self.assertEqual(_yaml.dump({"a": "1:30", "b": "on", "c": "0x1F", "d": "1_000", "e": "plain text", "f": "- x",
                                     "g": "a: b", "h": ["1.5", "x"], "i": "line break", "j": {}, "k": []}),
                         'a: "1:30"\nb: "on"\nc: "0x1F"\nd: "1_000"\ne: plain text\nf: "- x"\ng: "a: b"\n'
                         'h: ["1.5", x]\ni: "line\\u2028break"\nj: {}\nk: []\n')


class ProvideTest(unittest.TestCase):
    def test_sign_in_with_a_password(self):
        addon = racksail_addon.Addon(MANIFEST)

        class Directory:
            def __init__(self, settings):
                racksail_addon.decode_settings(settings, ["url"])

            def check_password(self, username, password):
                if password != "right":
                    return racksail_addon.refuse("The password is wrong.")
                return racksail_addon.sign_in("uid=" + username, username=username, groups=["admins"])

        addon.provide_sign_in(Directory)
        with FakePanel(addon) as panel:
            self.assertEqual(panel.provide("auth-provider", "describe", {"url": "ldaps://x"}), {"method": "password"})
            self.assertEqual(panel.provide("auth-provider", "check-password", {}, {"username": "ada", "password": "right"}),
                             {"identity": {"subject": "uid=ada", "username": "ada", "groups": ["admins"]}})
            self.assertEqual(panel.provide("auth-provider", "check-password", {}, {"username": "ada", "password": "wrong"}),
                             {"refused": True, "reason": "The password is wrong."})
            with self.assertRaisesRegex(Failure, "signs in on its own page|checks passwords"):
                panel.provide("auth-provider", "begin", {}, {"callback": "https://panel.test/cb"})
            with self.assertRaisesRegex(Failure, "doesn't take"):
                panel.provide("auth-provider", "check-password", {}, {"user": "ada"})

    def test_sign_in_on_the_providers_page(self):
        addon = racksail_addon.Addon(MANIFEST)

        class Provider:
            def __init__(self, settings):
                pass

            def begin(self, callback):
                return "https://idp.test/authorize?redirect_uri=" + callback, b"\x00state"

            def complete(self, state, callback, query):
                if state != b"\x00state" or query.get("code") != ["c1"]:
                    return racksail_addon.refuse("The sign-in didn't come back as it left.")
                return racksail_addon.sign_in("sub-1", email="ada@example.com")

        addon.provide_sign_in(Provider)
        with FakePanel(addon) as panel:
            self.assertEqual(panel.provide("auth-provider", "describe"), {"method": "redirect"})
            began = panel.provide("auth-provider", "begin", {}, {"callback": "https://panel.test/cb"})
            self.assertEqual(began["redirect"], "https://idp.test/authorize?redirect_uri=https://panel.test/cb")
            self.assertEqual(base64.b64decode(began["state"]), b"\x00state")
            done = panel.provide("auth-provider", "complete", {}, {"state": began["state"], "callback": "https://panel.test/cb",
                                                                   "query": {"code": ["c1"]}})
            self.assertEqual(done, {"identity": {"subject": "sub-1", "email": "ada@example.com"}})
            with self.assertRaisesRegex(Failure, "base64"):
                panel.provide("auth-provider", "complete", {}, {"state": "%%%", "callback": "x", "query": {}})

    def test_sign_in_again(self):
        addon = racksail_addon.Addon(MANIFEST)

        class Provider:
            def __init__(self, settings):
                pass

            def begin(self, callback):
                return "https://idp.test/authorize?redirect_uri=" + callback, b"usual"

            def begin_fresh(self, callback):
                return "https://idp.test/authorize?prompt=login&redirect_uri=" + callback, b"fresh"

            def complete(self, state, callback, query):
                return racksail_addon.sign_in("sub-1", signed_in_at=1796551200)

        addon.provide_sign_in(Provider)
        with FakePanel(addon) as panel:
            self.assertEqual(panel.provide("auth-provider", "describe"), {"method": "redirect", "fresh": True})
            fresh = panel.provide("auth-provider", "begin", {}, {"callback": "https://panel.test/cb", "fresh": True})
            self.assertIn("prompt=login", fresh["redirect"])
            self.assertEqual(base64.b64decode(fresh["state"]), b"fresh")
            usual = panel.provide("auth-provider", "begin", {}, {"callback": "https://panel.test/cb"})
            self.assertNotIn("prompt", usual["redirect"])
            self.assertEqual(base64.b64decode(usual["state"]), b"usual")
            with self.assertRaisesRegex(Failure, "fresh isn't true or false"):
                panel.provide("auth-provider", "begin", {}, {"callback": "https://panel.test/cb", "fresh": "yes"})
            done = panel.provide("auth-provider", "complete", {}, {"state": fresh["state"], "callback": "https://panel.test/cb",
                                                                   "query": {}})
            self.assertEqual(done, {"identity": {"subject": "sub-1", "signedInAt": "2026-12-06T10:00:00Z"}})

        plain = racksail_addon.Addon(MANIFEST)

        class Plain:
            def __init__(self, settings):
                pass

            def begin(self, callback):
                return "https://idp.test/authorize", b"usual"

            def complete(self, state, callback, query):
                return racksail_addon.sign_in("sub-1")

        plain.provide_sign_in(Plain)
        with FakePanel(plain) as panel:
            self.assertEqual(panel.provide("auth-provider", "describe"), {"method": "redirect"})
            with self.assertRaisesRegex(Failure, "can't ask people to sign in again"):
                panel.provide("auth-provider", "begin", {}, {"callback": "https://panel.test/cb", "fresh": True})

    def test_signed_in_at(self):
        at = datetime.datetime(2026, 12, 6, 10, 0, tzinfo=datetime.timezone.utc)
        for when in (at, at.replace(tzinfo=None), at.astimezone(datetime.timezone(datetime.timedelta(hours=-3))), 1796551200):
            self.assertEqual(racksail_addon.sign_in("sub-1", signed_in_at=when)["identity"]["signedInAt"], "2026-12-06T10:00:00Z")
        with self.assertRaises(TypeError):
            racksail_addon.sign_in("sub-1", signed_in_at="yesterday")

    def test_second_step(self):
        addon = racksail_addon.Addon(MANIFEST)

        class Push:
            def __init__(self, settings):
                pass

            def challenge(self, user):
                return {"prompt": f"Approve the sign-in on {user['username']}'s phone.", "input": False, "state": b"push-1"}

            def verify(self, user, state, response):
                return racksail_addon.MFA_PASSED if state == b"push-1" else "maybe"

        addon.provide_second_step(Push)
        with FakePanel(addon) as panel:
            out = panel.provide("mfa", "challenge", {}, {"user": {"id": "user_01", "username": "ada"}})
            self.assertEqual(out["prompt"], "Approve the sign-in on ada's phone.")
            self.assertEqual(base64.b64decode(out["state"]), b"push-1")
            self.assertEqual(panel.provide("mfa", "verify", {}, {"user": {}, "state": out["state"], "response": ""}), {"result": "passed"})
            with self.assertRaisesRegex(Failure, "neither passed"):
                panel.provide("mfa", "verify", {}, {"user": {}, "state": "", "response": ""})

    def test_notifier(self):
        addon = racksail_addon.Addon(MANIFEST)
        sent = []

        class Pager:
            def __init__(self, settings):
                self.settings = settings

            def send(self, message):
                sent.append((self.settings["service"], message["title"], message["id"]))

        addon.provide_notifier(Pager)
        with FakePanel(addon) as panel:
            self.assertEqual(panel.provide("notifier", "send", {"service": "ops"},
                                           {"id": "ntf_01", "title": "Disk full", "body": "x", "severity": "critical"}), {})
            with self.assertRaises(AssertionError):
                panel.provide("dns", "zones")
        self.assertEqual(sent, [("ops", "Disk full", "ntf_01")])

    def test_a_helper_for_each_capability_the_protocol_describes(self):
        # Importer, whose inventories hold the archive's items, takes provide
        # and the bodies the document describes.
        spec = pathlib.Path(__file__).resolve().parents[3] / "spec" / "addon-protocol.json"
        described = {}
        for path in json.loads(spec.read_text())["paths"]:
            parts = path.split("/")
            if len(parts) == 4 and parts[1] == "provide" and not parts[2].startswith("{") and parts[2] != "importer":
                described.setdefault(parts[2], set()).add(parts[3])
        self.assertTrue(described, "the protocol document describes no capability's methods")
        addon = racksail_addon.Addon(MANIFEST)
        for helper in (addon.provide_dns, addon.provide_sign_in, addon.provide_second_step, addon.provide_notifier,
                       addon.provide_ai, addon.provide_billing, addon.provide_failover_ips):
            helper(lambda settings: None)
        for capability, methods in described.items():
            self.assertEqual(set(addon._provides.get(capability, {})), methods, capability)

    def test_ai(self):
        addon = racksail_addon.Addon(MANIFEST)
        rounds = []

        class Model:
            def __init__(self, settings):
                if not racksail_addon.decode_settings(settings, ["apiKey"]).get("apiKey"):
                    raise racksail_addon.Invalid("give the provider's API key")

            def chat(self, round_):
                rounds.append(round_)
                last = round_["messages"][-1]
                if last["role"] == "tool":
                    return {"text": f"The tool said {last['content']}", "usage": {"input": 20, "output": 5}, "stop": "end_turn"}
                # No arguments at all go out as an empty object.
                return {"toolCalls": [{"id": "call_1", "name": round_["tools"][0]["name"]}], "usage": {"input": 12, "output": 4}}

        addon.provide_ai(Model)
        round_ = {"model": "large-2", "system": "Be brief.", "maxTokens": 512,
                  "messages": [{"role": "user", "content": "Which sites are down?"}],
                  "tools": [{"name": "list_sites", "description": "Lists the sites", "schema": {"type": "object"}}],
                  # What a later panel adds to a round doesn't stop the model.
                  "temperature": 0.2}
        with FakePanel(addon) as panel:
            answer = panel.provide("ai", "chat", {"apiKey": "k-123"}, round_)
            self.assertEqual(answer, {"toolCalls": [{"id": "call_1", "name": "list_sites", "arguments": {}}],
                                      "usage": {"input": 12, "output": 4}})
            following = {**round_, "messages": round_["messages"] + [
                {"role": "assistant", "toolCalls": answer["toolCalls"]},
                {"role": "tool", "toolCallId": "call_1", "name": "list_sites", "content": "none"}]}
            self.assertEqual(panel.provide("ai", "chat", {"apiKey": "k-123"}, following),
                             {"text": "The tool said none", "usage": {"input": 20, "output": 5}, "stop": "end_turn"})
            with self.assertRaisesRegex(Failure, "API key") as caught:
                panel.provide("ai", "chat", {}, round_)
            self.assertEqual(caught.exception.status, 422)
            with self.assertRaisesRegex(Failure, "messages isn't a list"):
                panel.provide("ai", "chat", {"apiKey": "k"}, {**round_, "messages": "hi"})
            with self.assertRaisesRegex(Failure, "maxTokens isn't a number"):
                panel.provide("ai", "chat", {"apiKey": "k"}, {**round_, "maxTokens": True})
        self.assertEqual(rounds[0]["model"], "large-2")

    def test_billing(self):
        addon = racksail_addon.Addon(MANIFEST)
        notices = {}

        class Ledger:
            def __init__(self, settings):
                pass

            def notify(self, notice):
                if notice["account"]["slug"] == "unknown":
                    raise racksail_addon.Failed(f"the billing system doesn't know {notice['account']['slug']}")
                notices.setdefault(notice["id"], notice)

        addon.provide_billing(Ledger)
        notice = {"id": "evt_01", "event": "hosting.usage.monthly", "time": "2026-11-01T00:00:00Z", "plan": "starter",
                  "account": {"id": "acct_01", "slug": "acme", "customer": "C-7", "service": "S-9"},
                  "usage": [{"meter": "hosting.bandwidth", "unit": "bytes", "value": 5 << 30, "limit": 100 << 30}],
                  "period": {"start": "2026-10-01T00:00:00Z", "end": "2026-11-01T00:00:00Z"}}
        with FakePanel(addon) as panel:
            self.assertEqual(panel.provide("billing", "notify", {}, notice), {})
            # A notice sent again after a failure keeps its id.
            self.assertEqual(panel.provide("billing", "notify", {}, notice), {})
            with self.assertRaises(Failure) as caught:
                panel.provide("billing", "notify", {}, {**notice, "id": "evt_02", "account": {"id": "acct_02", "slug": "unknown"}})
            self.assertEqual(caught.exception.status, 502)
            with self.assertRaisesRegex(Failure, "id isn't a string"):
                panel.provide("billing", "notify", {}, {**notice, "id": 7})
            with self.assertRaisesRegex(Failure, "account isn't an object"):
                panel.provide("billing", "notify", {}, {**notice, "account": "acme"})
        self.assertEqual(list(notices), ["evt_01"])
        self.assertEqual(notices["evt_01"]["usage"][0]["value"], 5 << 30)

    def test_failover_ips(self):
        addon = racksail_addon.Addon(MANIFEST)
        routes = {"198.51.100.40": "101", "2001:db8::1": ""}

        class Floating:
            def __init__(self, settings):
                pass

            def list(self):
                return [{"address": a, "id": f"ip-{a}", **({"target": t} if t else {})} for a, t in routes.items()]

            def route(self, address, server):
                if address not in routes:
                    raise racksail_addon.Error(f"the account has no address {address}", "floating.unknown_address", 404)
                routes[address] = server

        addon.provide_failover_ips(Floating)
        with FakePanel(addon) as panel:
            self.assertEqual(panel.provide("failover-ip", "list"), {"addresses": [
                {"address": "198.51.100.40", "id": "ip-198.51.100.40", "target": "101"},
                {"address": "2001:db8::1", "id": "ip-2001:db8::1"}]})
            self.assertEqual(panel.provide("failover-ip", "route", {}, {"address": "2001:db8::1", "server": "102"}), {})
            self.assertEqual(routes["2001:db8::1"], "102")
            with self.assertRaises(Failure) as caught:
                panel.provide("failover-ip", "route", {}, {"address": "203.0.113.9", "server": "102"})
            self.assertEqual(caught.exception.status, 404)
            for bad in ({"address": "not-an-address", "server": "102"}, {"address": 3325256745, "server": "102"},
                        {"address": "198.51.100.40"}):
                with self.assertRaisesRegex(Failure, "needs an address and a server"):
                    panel.provide("failover-ip", "route", {}, bad)
            with self.assertRaisesRegex(Failure, "doesn't take"):
                panel.provide("failover-ip", "route", {}, {"address": "198.51.100.40", "server": "102", "zone": "x"})


def request(method, path, body=b"", chunked=False, keep_alive=False, chunks=None):
    head = f"{method} {path} HTTP/1.1\r\nHost: addon\r\nContent-Type: application/json\r\n"
    if not keep_alive:
        head += "Connection: close\r\n"
    if chunked:
        parts = chunks if chunks is not None else [body[i:i + 1000] for i in range(0, len(body), 1000)]
        raw = b"".join(f"{len(p):x};ext=1\r\n".encode() + p + b"\r\n" for p in parts) + b"0\r\nTrailer: x\r\n\r\n"
        return (head + "Transfer-Encoding: chunked\r\n\r\n").encode() + raw
    return (head + f"Content-Length: {len(body)}\r\n\r\n").encode() + body


def exchange(path, requests):
    """Send requests on one connection, and return each answer's status and
    body."""
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
        s.settimeout(10)
        s.connect(path)
        reader = s.makefile("rb")
        out = []
        for raw in requests:
            # The add-on may answer before it has read all of a body it
            # refuses, and close the connection.
            sender = threading.Thread(target=send, args=(s, raw))
            sender.start()
            status_line = reader.readline()
            status = int(status_line.split()[1])
            length = 0
            while True:
                line = reader.readline()
                if line in (b"\r\n", b""):
                    break
                name, _, value = line.decode().partition(":")
                if name.lower() == "content-length":
                    length = int(value)
            out.append((status, reader.read(length)))
            sender.join()
        return out


def send(s, raw):
    try:
        s.sendall(raw)
    except OSError:
        pass


if __name__ == "__main__":
    unittest.main()
