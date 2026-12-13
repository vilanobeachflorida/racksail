import json
import os
import types
import unittest

import racksail_addon
from racksail_addon.testing import FakePanel, Failure

from protocolcheck import SPEC, Protocol, check_calls
from quiet import quiet

PROTOCOL = Protocol()


def setUpModule():
    quiet()


class ProtocolTest(unittest.TestCase):
    def test_speaks_the_published_protocol_version(self):
        version = json.loads(SPEC.read_text())["info"]["version"]
        self.assertEqual(racksail_addon.API_VERSIONS[0], version)
        self.assertTrue(racksail_addon.supports(version))
        self.assertFalse(racksail_addon.supports("v0"))

    # The checks find what the document doesn't allow, or the round trip
    # below would pass whatever went over.
    def test_the_checks_find_what_the_document_doesnt_allow(self):
        cases = [
            ("a missing field", "HookCall", {"point": "web.site.create.validate"}, "kind is missing"),
            ("an unknown field", "HookReply", {"deny": True, "why": "x"}, "why isn't a field"),
            ("a wrong type", "HookReply", {"deny": "yes"}, "isn't of type"),
            ("a bool for a number", "AIUsage", {"input": True, "output": 1}, "isn't of type"),
            ("a value not listed", "HookCall", {"point": "a.b", "kind": "approve"}, "isn't one of"),
            ("a nested field", "KindPlan", {"steps": [{"op": 7}]}, "body.steps[0].op"),
            ("a pattern", "SSHEndpoint", {"host": "h", "user": "-oProxyCommand=x", "hostKey": "SHA256:x"}, "doesn't match"),
            ("a pattern's end", "SSHEndpoint", {"host": "h", "user": "deploy\n", "hostKey": "SHA256:x"}, "doesn't match"),
            ("a format", "BillingPeriod", {"start": "yesterday", "end": "2026-11-01T00:00:00Z"}, "isn't a date-time"),
            ("an address", "FailoverRoute", {"address": "198.51.100", "server": "1"}, "isn't a ip"),
            ("a length", "ImportWarning", {"message": ""}, "shorter than"),
            ("a referenced schema", "HookReply", {"changeSet": {"changes": "all"}}, "body.changeSet.changes"),
            ("a change's state", "ResourceChange", {"op": "update", "kind": "web.site", "id": "site_01", "scope": {"level": "server"},
                                                     "source": {"type": "request"}, "state": "planned"}, "isn't one of"),
        ]
        for name, schema, body, says in cases:
            found = PROTOCOL.check({"$ref": f"#/components/schemas/{schema}"}, body)
            self.assertIn(says, "; ".join(found), f"{name}: the checks found {found}")
        self.assertEqual(PROTOCOL.operation("POST", "/provide/notifier/send")["operationId"], "provide")
        self.assertEqual(PROTOCOL.operation("POST", "/provide/dns/zones")["operationId"], "provideDnsZones")
        self.assertEqual(PROTOCOL.operation("GET", "/ui/assets/app.js")["operationId"], "screen")

    # Everything the fake panel sends an add-on built with the SDK, and
    # everything the add-on answers, is what spec/addon-protocol.json says:
    # the SDK and the fake panel stay with the panel's protocol.
    def test_calls_and_answers_follow_the_protocol(self):
        addon = racksail_addon.Addon({
            "id": "roundtrip", "name": "Round trip", "version": "1.0.0", "license": "MIT", "source": "https://example.com/roundtrip",
            "author": "Example", "description": "Answers everything the panel calls.",
            "permissions": {
                "read": [{"kind": "web.site", "fields": ["domains"], "labels": True}, {"kind": "chat.room"}],
                "write": [{"kind": "backups.policy", "fields": ["retention.days"]}],
            },
        })

        @addon.validate("web.site.create.validate")
        def blocked(call):
            if "blocked.example.com" in (call.change.get("after") or {}).get("domains", []):
                raise racksail_addon.Deny("blocked.example.com may not be hosted here")

        @addon.validate("core.user.signin.validate")
        def signin(call):
            return None

        @addon.modify("backups.policy.*.plan")
        def retention(call):
            for change in call.changes:
                change["after"]["retention"] = {"days": 30}

        @addon.observe("web.site.*.applied")
        def applied(call):
            return None

        @addon.observe("core.user.signin")
        def signed_in(call):
            return None

        @addon.system("system.caddy.config")
        def admin(call):
            call.config["admin"] = {"disabled": True}

        class Zones:
            def __init__(self, settings):
                self.settings = settings

            def zones(self):
                return ["example.com"]

            def records(self, zone):
                return [{"name": "www." + zone, "type": "A", "ttl": 300, "value": "192.0.2.10"},
                        {"name": zone, "type": "TXT", "value": "v=spf1 -all"}]

            def set_records(self, zone, set):
                return None

        addon.provide_dns(Zones)
        addon.provide_ai(lambda settings: types.SimpleNamespace(chat=lambda round_: {
            "text": "Nothing is down.", "toolCalls": [{"id": "call_1", "name": "list_sites", "arguments": {}}],
            "usage": {"input": 9, "output": 4}, "stop": "end_turn"}))
        addon.provide_billing(lambda settings: types.SimpleNamespace(notify=lambda notice: None))
        addon.provide_failover_ips(lambda settings: types.SimpleNamespace(
            list=lambda: [{"address": "198.51.100.40", "target": "101", "id": "ip-1"}, {"address": "2001:db8:1::/64"}],
            route=lambda address, server: None))

        @addon.provide("importer", "scan")
        def scan(settings, input):
            raise racksail_addon.Failed("the source can't be reached")

        def plan(call):
            if call.get("action"):
                return {"spec": {"name": "ops", "topic": "renamed"}}
            resource = call["resource"]
            return {
                "steps": [racksail_addon.write_file("Write the room", os.path.join(call["dir"], resource["id"] + ".json"),
                                                    json.dumps(resource["spec"]), 0o600)],
                "effects": [{"type": "network", "action": "create", "target": "chat.example.com", "detail": "the room"}],
            }

        def apply(call):
            return {"output": {"renamed": True}} if call.get("action") else {"status": {"members": 3}}

        addon.kind({
            "name": "chat.room", "prefix": "room", "scope": "server", "title": "Room", "plural": "rooms", "description": "A chat room.",
            "schema": {"type": "object", "properties": {"name": {"type": "string"}, "topic": {"type": "string"}}},
            "status": {"type": "object", "properties": {"members": {"type": "integer"}}},
            "actions": [{"name": "rename", "summary": "Rename the room", "risk": "low"}],
        }, plan, apply)
        seen = check_calls(addon, PROTOCOL)

        with FakePanel(addon) as panel:
            self.assertEqual(panel.health()["status"], "ok")
            site = {"op": "create", "kind": "web.site", "id": "site_01", "after": {"domains": ["blocked.example.com"]}}
            self.assertTrue(panel.validate("web.site.create.validate", site)[0])
            self.assertFalse(panel.validate("web.site.create.validate", {**site, "after": {"domains": ["example.com"]}})[0])
            panel.check("core.user.signin.validate", {"user": "ada", "source": "ui"})
            policy = {"name": "nightly", "retention": {"days": 7}}
            panel.modify("backups.policy.update.plan", {"op": "update", "kind": "backups.policy", "id": "bpol_01", "before": policy, "after": policy})
            panel.observe("web.site.create.applied", site)
            panel.notify("core.user.signin", {"user": "ada"})
            panel.system("system.caddy.config", "caddy", {"apps": {}})
            panel.provide("dns", "zones", {"token": "t"})
            panel.provide("dns", "records", {"token": "t"}, {"zone": "example.com"})
            panel.provide("dns", "set-records", {"token": "t"},
                          {"zone": "example.com", "set": {"name": "www.example.com", "type": "A", "ttl": 300, "values": ["192.0.2.11"]}})
            panel.provide("ai", "chat", {"apiKey": "k"}, {
                "model": "large-2", "maxTokens": 256, "messages": [{"role": "user", "content": "Is anything down?"}],
                "tools": [{"name": "list_sites", "schema": {"type": "object"}}]})
            panel.provide("billing", "notify", {}, {
                "id": "evt_01", "event": "hosting.usage.monthly", "time": "2026-11-01T00:00:00Z", "account": {"id": "acct_01", "slug": "acme"},
                "usage": [{"meter": "hosting.bandwidth", "unit": "bytes", "value": 1073741824}],
                "period": {"start": "2026-10-01T00:00:00Z", "end": "2026-11-01T00:00:00Z"}})
            panel.provide("failover-ip", "list")
            panel.provide("failover-ip", "route", {}, {"address": "198.51.100.40", "server": "102"})
            # A failure is answered as problem details.
            with self.assertRaises(Failure) as failed:
                panel.provide("importer", "scan")
            self.assertEqual(failed.exception.status, 502)
            room = {"id": "room_01", "kind": "chat.room", "spec": {"name": "ops"}}
            panel.apply(room)
            panel.apply(room, {"name": "rename", "input": {"topic": "renamed"}})
            panel.plan({**room, "deleted": True})
        self.assertEqual(seen.problems, [])
        # Two validate calls, a check, a modify, two observe calls, a system
        # call, three dns calls, four of other capabilities, the scan, and
        # three plans and two applies, each with its answer, and health's
        # answer.
        self.assertGreaterEqual(seen.bodies, 2 * 20 + 1)


if __name__ == "__main__":
    unittest.main()
