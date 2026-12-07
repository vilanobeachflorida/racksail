"""A fake panel for an add-on's tests.

FakePanel checks the add-on's manifest as the panel does, serves the
add-on on a Unix socket and calls it there as the panel does: its health,
its hooks with only what its permissions let it read, the capabilities it
provides, the plans and applies of its kinds, with the plans' steps carried
out in a directory of the test's own, and its routes and screens, whose
bodies it sends in chunks as the panel passes them on. It checks the
answers as the panel would: a modify hook's answer is taken into the change
set by the panel's rules, so what the add-on may not write fails the test
and what the panel would ignore is left out.

It also serves the API the add-on's panel client calls back, from resources
and secrets the test puts there, holding every call to the add-on's
permissions as the panel does and answering changes with change sets like
the panel's:

    with FakePanel(addon) as panel:
        denied, reason = panel.validate("web.site.deploy.validate", change)
"""

import base64
import copy
import datetime
import http.server
import json
import os
import re
import shutil
import socketserver
import tempfile
import threading
import urllib.parse

from . import _addon, _kinds, _manifest
from ._panel import Panel, _UnixConnection

#: Who the fake panel says makes the changes it sends hooks, and asks for
#: routes and screens.
ACTOR = {"type": "user", "id": "user_test", "name": "ada", "source": "ui"}
TOKEN = "rsa_test_token"

_RISKS = ("read", "low", "medium", "high", "critical")
_IDENT = re.compile(r"[A-Za-z_][A-Za-z0-9_-]*")


class Failure(_addon.Error):
    """A problem the add-on answered a call with."""

    def __init__(self, status, problem):
        super().__init__(problem.get("detail") or problem.get("title") or f"the add-on answered {status}",
                         problem.get("code") or "addon.failed", status)
        self.problem = problem


class _Refused(Exception):
    def __init__(self, status, code, detail):
        super().__init__(detail)
        self.status, self.code, self.detail = status, code, detail


class _Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


# JSON values as the panel compares them: true is no number, and 1 is 1.0.

def _same(a, b):
    if isinstance(a, bool) or isinstance(b, bool):
        return isinstance(a, bool) and isinstance(b, bool) and a == b
    if isinstance(a, (int, float)) and isinstance(b, (int, float)):
        return a == b
    if isinstance(a, dict) and isinstance(b, dict):
        return a.keys() == b.keys() and all(_same(a[k], b[k]) for k in a)
    if isinstance(a, list) and isinstance(b, list):
        return len(a) == len(b) and all(_same(x, y) for x, y in zip(a, b))
    return type(a) is type(b) and a == b


def _join(path, key):
    if not _IDENT.fullmatch(key):
        return f"{path}[{json.dumps(key, ensure_ascii=False)}]"
    return key if not path else f"{path}.{key}"


def diff(before, after):
    """Return how after differs from before, field by field, as the panel's
    change sets say it: paths with dots and indexes, such as domains[0], and
    whether each field was added, removed or replaced."""
    a, b = copy.deepcopy(before), copy.deepcopy(after)
    if isinstance(b, dict) and a is None:
        a = {}
    if isinstance(a, dict) and b is None:
        b = {}
    out = []
    _diff_value("", a, b, out)
    return out


def _diff_value(path, a, b, out):
    if a is None and b is None:
        return
    if a is None:
        out.append({"path": path, "op": "add", "after": b})
    elif b is None:
        out.append({"path": path, "op": "remove", "before": a})
    elif isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b)):
            _diff_value(_join(path, k), a.get(k), b.get(k), out)
    elif isinstance(a, list) and isinstance(b, list):
        for i in range(max(len(a), len(b))):
            _diff_value(f"{path}[{i}]", a[i] if i < len(a) else None, b[i] if i < len(b) else None, out)
    elif not _same(a, b):
        out.append({"path": path, "op": "replace", "before": a, "after": b})


def path_allowed(path, fields):
    """Report whether a diff's path lies within fields; None allows every
    path."""
    if fields is None:
        return True
    return any(path == f or path.startswith(f + ".") or path.startswith(f + "[") for f in fields)


def project(doc, fields):
    """Return the fields of a document that fields name, by their dotted
    paths; None keeps everything."""
    if fields is None or doc is None:
        return copy.deepcopy(doc)
    if not isinstance(doc, dict):
        return None
    out = {}
    for f in fields:
        parts, cur = f.split("."), doc
        for p in parts:
            cur = cur.get(p) if isinstance(cur, dict) else None
        if cur is None:
            continue
        dst = out
        for p in parts[:-1]:
            nxt = dst.get(p)
            if not isinstance(nxt, dict):
                nxt = dst[p] = {}
            dst = nxt
        dst[parts[-1]] = copy.deepcopy(cur)
    return out


def _lookup(doc, path):
    cur = doc
    for p in path.split("."):
        if not isinstance(cur, dict) or p not in cur:
            return None, False
        cur = cur[p]
    return cur, True


def _write_path(doc, path, value, present):
    parts, cur = path.split("."), doc
    for p in parts[:-1]:
        nxt = cur.get(p)
        if not isinstance(nxt, dict):
            if not present:
                return
            nxt = cur[p] = {}
        cur = nxt
    if present:
        cur[parts[-1]] = copy.deepcopy(value)
    else:
        cur.pop(parts[-1], None)


def _apply_diffs(full, returned, diffs, fields):
    # Takes the fields an add-on changed from its answer into the full spec,
    # each whole, refusing a change outside the fields it may write.
    doc = copy.deepcopy(full) if isinstance(full, dict) else {}
    if not isinstance(returned, dict):
        raise _Refused(422, "addons.bad_answer", "the add-on's spec isn't a JSON object")
    roots = []
    for d in diffs:
        if fields is None:
            root = re.split(r"[.\[]", d["path"], maxsplit=1)[0]
        else:
            root = next((f for f in fields if path_allowed(d["path"], [f])), "")
        if not root:
            raise _Refused(403, "addons.field_denied", f"the add-on changed {d['path']}, which it may not change")
        if root not in roots:
            roots.append(root)
    for root in roots:
        value, present = _lookup(returned, root)
        _write_path(doc, root, value, present)
    return doc


def _merge_defaults(spec, defaults):
    out = copy.deepcopy(spec) if isinstance(spec, dict) else {}
    for k, v in (defaults or {}).items():
        if k not in out or out[k] is None:
            out[k] = copy.deepcopy(v)
        elif isinstance(out[k], dict) and isinstance(v, dict):
            out[k] = _merge_defaults(out[k], v)
    return out


class _Grants:
    """What an add-on's manifest lets it read and change, held as the panel
    holds approved permissions."""

    def __init__(self, perms):
        self.perms = perms

    def access(self, which, kind):
        a = {"granted": False, "whole": False, "fields": [], "labels": False, "delete": False, "actions": []}
        for s in self.perms.get(which) or []:
            if s.get("kind") != kind:
                continue
            a["granted"] = True
            if not s.get("fields") and not s.get("labels") and not s.get("delete") and not s.get("actions"):
                a["whole"] = True
                continue
            a["fields"] += s.get("fields") or []
            a["labels"] = a["labels"] or bool(s.get("labels"))
            a["delete"] = a["delete"] or bool(s.get("delete"))
            a["actions"] += [x for x in s.get("actions") or [] if x not in a["actions"]]
        return a

    def writes(self, kind):
        return self.access("write", kind)

    def permits(self, op, kind, action=""):
        """Report whether the add-on's token carries the permission for an
        operation on a kind, which the panel checks before anything else:
        create and update take fields to write, or labels for an update;
        delete and actions take scopes that name them."""
        a = self.writes(kind)
        if op == "create":
            return a["whole"] or bool(a["fields"])
        if op == "update":
            return a["whole"] or bool(a["fields"]) or a["labels"]
        if op == "delete":
            return a["whole"] or a["delete"]
        return a["whole"] or action in a["actions"]

    def can_read(self, kind):
        read, write = self.access("read", kind), self.access("write", kind)
        if read["whole"] or write["whole"]:
            return None, True
        return read["fields"] + write["fields"], read["granted"] or write["granted"]

    def can_write(self, kind):
        a = self.writes(kind)
        return (None if a["whole"] else list(a["fields"])), a["granted"]

    def can_read_labels(self, kind):
        read, write = self.access("read", kind), self.access("write", kind)
        return any(x["whole"] or x["labels"] for x in (read, write))

    def filter_change(self, ch):
        """Return what the add-on may see of a change: of a kind it may read,
        the fields it may read; of any other, what happens to which
        resource."""
        out = copy.deepcopy(ch)
        fields, ok = self.can_read(ch.get("kind", ""))
        if not ok:
            for key in ("before", "after", "input", "output", "diff", "steps", "checks", "labels", "labelsBefore"):
                out.pop(key, None)
            return out
        for key in ("before", "after"):
            if key in out:
                out[key] = project(out[key], fields)
        out.pop("input", None)
        out.pop("output", None)
        if fields is not None and "diff" in out:
            out["diff"] = [d for d in out["diff"] if path_allowed(d["path"], fields)]
        if not self.can_read_labels(ch.get("kind", "")):
            out.pop("labels", None)
            out.pop("labelsBefore", None)
        out.pop("steps", None)
        out.pop("checks", None)
        return out

    def filter_set(self, cs):
        out = copy.deepcopy(cs)
        if out.get("actor"):
            out["actor"] = {k: v for k, v in out["actor"].items() if k in ("type", "id", "name", "user", "source")}
        out["changes"] = [self.filter_change(c) for c in cs.get("changes") or []]
        return out

    def readable(self, r):
        fields, _ = self.can_read(r["kind"])
        out = copy.deepcopy(r)
        out["spec"] = project(out.get("spec"), fields)
        if fields is not None and isinstance(out.get("status"), dict):
            out["status"] = {k: v for k, v in out["status"].items() if k == "phase"}
        if not self.can_read_labels(r["kind"]):
            out.pop("labels", None)
        return out


def _relabels(ch):
    if ch["op"] == "create":
        return bool(ch.get("labels"))
    if ch["op"] in ("update", "action"):
        return (ch.get("labels") or {}) != (ch.get("labelsBefore") or {})
    return False


class FakePanel:
    """A panel that calls one add-on, and answers its API calls."""

    def __init__(self, addon, kind_dir=None):
        problems = addon.validate_manifest()
        if problems:
            raise AssertionError("the panel would refuse the manifest:\n- " + "\n- ".join(problems))
        self.addon = addon
        self.manifest = addon.manifest()
        self.perms = self.manifest.get("permissions", {})
        self.grants = _Grants(self.perms)
        # The add-on's name in the pipeline: what labels its contributions.
        self.instance = self.manifest["id"]
        self.dir = tempfile.mkdtemp(prefix="addontest", dir="/tmp")
        self.kind_dir = kind_dir or os.path.join(self.dir, "kinds")
        os.makedirs(self.kind_dir, exist_ok=True)
        self.objects = {}
        self.secrets = {}
        self.submitted = []
        self._defaults = {}
        self._titles = {}
        self._planners = []
        self._keys = {}
        self._serial = 0
        self._lock = threading.RLock()
        self._addon_sock = os.path.join(self.dir, "addon.sock")
        self._api_sock = os.path.join(self.dir, "panel.sock")
        self._servers = [addon.listen(self._addon_sock), _Server(self._api_sock, self._api_handler())]
        for s in self._servers:
            threading.Thread(target=s.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True).start()
        # The add-on calls this panel while the test runs, and what it called
        # before once the test is done.
        self._previous_panel = addon.panel
        addon.panel = Panel(self._api_sock, TOKEN)

    def close(self):
        """Stop serving and remove the sockets."""
        self.addon.wait()
        for s in self._servers:
            s.shutdown()
            s.server_close()
        self.addon.panel = self._previous_panel
        shutil.rmtree(self.dir, ignore_errors=True)

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()

    # Shaping what the panel holds and plans.

    def defaults(self, kind, spec):
        """Say what a kind fills in by itself for a new resource's fields
        that are left out, as the panel's kinds do. The panel holds an
        add-on to the fields it may set only beyond these."""
        self._defaults[kind] = copy.deepcopy(spec)

    def kind_title(self, kind, title):
        """Say what a kind is called, as the panel's kinds say, for the titles
        of change sets: Create backup policy. A kind of the add-on's own is
        called what its manifest says, and any other by the last part of its
        name until a test says otherwise."""
        self._titles[kind] = title

    def on_change(self, fn):
        """Have fn(change_set) shape the change sets the panel plans for the
        add-on's requests before it answers them, as the panel's modules
        and hooks would: add effects, add changes, raise the risk. It can be
        used as a decorator."""
        self._planners.append(fn)
        return fn

    def _next(self, prefix):
        with self._lock:
            self._serial += 1
            return f"{prefix}{self._serial:04d}"

    def _kind_title(self, kind):
        if kind in self._titles:
            return self._titles[kind].lower()
        for k in self.manifest.get("kinds") or []:
            if k.get("name") == kind and k.get("title"):
                return k["title"].lower()
        return kind.split(".")[-1].replace("_", " ")

    def _action_risk(self, kind, action):
        for k in self.manifest.get("kinds") or []:
            if k.get("name") == kind:
                for a in k.get("actions") or []:
                    if a.get("name") == action:
                        return a.get("risk", "medium")
        return "medium"

    def _title(self, ch):
        if ch["op"] == "action":
            name = ch.get("action", "") or "act"
            verb = name[:1].upper() + name[1:].replace("_", " ")
        else:
            verb = {"create": "Create", "update": "Update", "delete": "Delete"}.get(ch["op"], ch["op"])
        return f"{verb} {self._kind_title(ch.get('kind', ''))}"

    def _risk(self, ch):
        if ch["op"] == "action":
            return self._action_risk(ch.get("kind", ""), ch.get("action", ""))
        return {"create": "low", "update": "low", "delete": "high"}.get(ch["op"], "low")

    def _complete(self, ch, state):
        out = copy.deepcopy(ch)
        out.setdefault("op", "update")
        out.setdefault("scope", {"level": "server"})
        out.setdefault("source", {"type": "request"})
        if out["op"] in ("create", "update") and "diff" not in out:
            before = None if out["op"] == "create" else out.get("before")
            out["diff"] = diff(before, out.get("after"))
        # A change's state is how far carrying it out got, which only an
        # applied change set's changes have: all of them are in place.
        if state == "applied" and "state" not in out:
            out["state"] = "done"
        return out

    def change_set(self, *changes, effects=(), title="", state="planned", actor=None):
        """Return a change set as the panel plans one, with changes filled in
        as it fills them: a scope, a source, and a diff of their settings,
        and a title and risk from what they do. Hooks are sent what the
        add-on may read of it."""
        completed = [self._complete(c, state) for c in changes]
        if not title and completed:
            titles = [self._title(c) for c in completed]
            title = titles[0]
            if len(titles) == 2:
                title += " and " + titles[1][:1].lower() + titles[1][1:]
            elif len(titles) > 2:
                title += f" and {len(titles) - 1} more changes"
        risk = max((self._risk(c) for c in completed), key=_RISKS.index, default="low")
        now = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0)
        cs = {"id": self._next("chg_test"), "title": title, "actor": copy.deepcopy(actor or ACTOR),
              "changes": completed, "effects": [copy.deepcopy(e) for e in effects], "risk": risk,
              "estimate": {"downloadBytes": 0, "diskBytes": 0, "memoryBytes": 0}, "state": state,
              "createdAt": now.strftime("%Y-%m-%dT%H:%M:%SZ")}
        if state == "applied":
            cs["appliedAt"] = cs["createdAt"]
        return cs

    # Calling the add-on.

    def _declared(self, kind, point):
        hooks = self.manifest.get("hooks", [])
        if kind == "system":
            found = any(h["kind"] == kind and h["point"] == point for h in hooks)
        else:
            found = any(h["kind"] == kind and _manifest.match_point(h["point"], point) for h in hooks)
        if not found:
            raise AssertionError(f"the manifest declares no {kind} hook at {point}, so the panel would never call it")

    def _call(self, path, body):
        conn = _UnixConnection(self._addon_sock)
        try:
            conn.request("POST", path, json.dumps(body).encode(), {"Content-Type": "application/json",
                                                                   "Racksail-Hook-API": _addon.API_VERSIONS[0]})
            resp = conn.getresponse()
            raw = resp.read()
            try:
                out = json.loads(raw) if raw else {}
            except ValueError:
                raise AssertionError(f"the add-on's answer isn't JSON: {raw[:200]!r}") from None
            if resp.status >= 300:
                raise Failure(resp.status, out if isinstance(out, dict) else {})
            return out
        finally:
            conn.close()

    def _hook(self, kind, point, body):
        return self._call("/hooks/" + urllib.parse.quote(point, safe=""), {"point": point, "kind": kind, "actor": ACTOR, **body})

    def health(self):
        """Ask the add-on how it is, and check the answer."""
        conn = _UnixConnection(self._addon_sock)
        try:
            conn.request("GET", "/health")
            h = json.loads(conn.getresponse().read())
        finally:
            conn.close()
        if h.get("status") not in ("ok", "degraded") or h.get("version") != self.manifest.get("version") or \
                h.get("apiVersion") not in _addon.API_VERSIONS:
            raise AssertionError(f"the health check answered {h}; the manifest says version {self.manifest.get('version')}")
        return h

    def validate(self, point, change):
        """Run the validate hook at point on one change, as the panel does:
        with only what the add-on may read of it. Return whether it refused
        the change, and why."""
        return self.validate_set(point, self.change_set(change), 0)

    def validate_set(self, point, change_set, index):
        """Run the validate hook at point on the change at index of a change
        set, such as one change_set made."""
        self._declared("validate", point)
        reply = self._hook("validate", point, {"changeSet": self.grants.filter_set(change_set), "change": index})
        if "changeSet" in reply or "config" in reply:
            raise AssertionError("a validate hook answered with a change set or configuration, which the panel ignores")
        return bool(reply.get("deny")), reply.get("reason", "")

    def check(self, point, data):
        """Run the validate hook at a point outside the change pipeline, such
        as auth.login.validate, with data describing what is checked."""
        self._declared("validate", point)
        reply = self._hook("validate", point, {"data": data})
        return bool(reply.get("deny")), reply.get("reason", "")

    def modify(self, point, *changes):
        """Run the modify hook at point on changes, and return the change set
        as the panel takes the hook's answer into it."""
        return self.modify_set(point, self.change_set(*changes), *range(len(changes)))

    def modify_set(self, point, change_set, *indexes):
        """Run the modify hook at point on the changes at indexes of a change
        set, and return the change set as the panel takes the hook's answer
        into it: new settings for those changes in the fields the add-on may
        write, and the creates, updates, deletes and effects it added, as far
        as its permissions allow. What it may not write fails with an
        AssertionError; what the panel ignores, such as anything else it
        changed, is left out."""
        self._declared("modify", point)
        work = copy.deepcopy(change_set)
        sent = self.grants.filter_set(work)
        reply = self._hook("modify", point, {"changeSet": sent, "changes": list(indexes)})
        answer = reply.get("changeSet")
        if answer is None:
            return work
        try:
            self._merge(work, sent, answer, list(indexes), point)
        except _Refused as r:
            raise AssertionError(f"the panel would refuse the hook's answer: {r.detail}") from None
        return work

    def _merge(self, work, sent, answer, mine, point):
        got = answer.get("changes") or []
        n = len(work.get("changes") or [])
        if len(got) < n:
            raise _Refused(422, "addons.bad_answer", f"the add-on's answer has {len(got)} changes, fewer than the {n} it was sent")
        source = {"type": "addon", "name": self.instance, "hook": point}
        contribution = {"source": source, "summary": f"{self.manifest['name']} {self.manifest['version']} changed the plan",
                        "changes": [], "effects": []}
        for i in mine:
            ch = work["changes"][i]
            fields, ok = self.grants.can_write(ch["kind"])
            if not ok:
                continue
            readable, _ = self.grants.can_read(ch["kind"])
            seen, returned = project(ch.get("after"), readable), got[i].get("after")
            if _same(seen, returned):
                continue
            if ch["op"] == "delete":
                raise _Refused(422, "addons.bad_answer", f"the add-on changed the spec of {ch['id']}, which is being deleted")
            ch["after"] = _apply_diffs(ch.get("after"), returned, diff(seen, returned), fields)
            ch["diff"] = diff(ch.get("before"), ch["after"]) if ch["op"] == "update" else diff(None, ch["after"])
            contribution["changes"].append(i)
        for added in got[n:]:
            added = self._take_added(work["changes"], n, copy.deepcopy(added))
            added["source"] = source
            contribution["changes"].append(len(work["changes"]))
            work["changes"].append(added)
        effects = work.setdefault("effects", [])
        for e in (answer.get("effects") or [])[len(effects):]:
            e = dict(e, contributor="addon:" + self.instance)
            contribution["effects"].append(len(effects))
            effects.append(e)
        if contribution["changes"] or contribution["effects"]:
            work.setdefault("contributions", []).append({k: v for k, v in contribution.items() if v})
        work["risk"] = max([work.get("risk", "low")] + [self._risk(c) for c in work["changes"][n:]], key=_RISKS.index)

    def _planned(self, changes, n, rid):
        # A resource as the change set leaves it before what the hook added:
        # as the panel holds it, then as each change before plans it.
        r = copy.deepcopy(self.objects.get(rid))
        if r is not None and r.get("deleted"):
            r = None
        for i, c in enumerate(changes):
            if c.get("id") != rid:
                continue
            if c["op"] == "create" or (i < n and c.get("source", {}).get("type") == "request"):
                r = {"id": rid, "kind": c["kind"], "scope": c.get("scope", {"level": "server"}),
                     "labels": copy.deepcopy(c.get("labels") or {}), "spec": copy.deepcopy(c.get("after"))}
                if c["op"] == "delete":
                    r["deleted"] = True
            elif r is not None and c["op"] == "update":
                if c.get("after") is not None:
                    r["spec"] = copy.deepcopy(c["after"])
                if c.get("labels") is not None:
                    r["labels"] = copy.deepcopy(c["labels"])
            elif r is not None and c["op"] == "delete":
                r["deleted"] = True
        return r

    def _take_added(self, changes, n, added):
        kind, op = added.get("kind", ""), added.get("op", "")
        a = self.grants.writes(kind)
        if not a["granted"]:
            raise _Refused(403, "addons.field_denied", f"the add-on added a change to a {kind}, which it may not change")
        if op not in ("create", "update", "delete"):
            if not (a["whole"] or added.get("action") in a["actions"]):
                raise _Refused(403, "addons.action_denied",
                               f"the add-on added the {added.get('action')} action of a {kind}, which it may not run")
            raise _Refused(422, "changes.bad_contribution", "hooks can add creates, updates and deletes, not actions")
        if added.get("action") or added.get("input") or added.get("steps") or added.get("checks"):
            raise _Refused(422, "changes.bad_contribution", "a change the hook added carries an action's input, steps or checks")
        added.setdefault("scope", {"level": "server"})
        if op == "create":
            if added.get("id") and self._planned(changes, n, added["id"]) is not None:
                raise _Refused(409, "core.already_exists", f"the add-on added a create of {added['id']}, which exists already")
            if not added.get("id"):
                added["id"] = self._next(kind.split(".")[-1].replace("_", "")[:6] + "_test")
            if not a["whole"]:
                if added.get("labels") and not a["labels"]:
                    raise _Refused(403, "addons.labels_denied", f"the add-on set the labels of a {kind}, which it may not change")
                for d in diff(None, added.get("after")):
                    if not path_allowed(d["path"], a["fields"]):
                        raise _Refused(403, "addons.field_denied", f"the add-on set {d['path']} of a {kind}, which it may not change")
            added["after"] = _merge_defaults(added.get("after"), self._defaults.get(kind))
            added["diff"] = diff(None, added["after"])
            return added
        current = self._planned(changes, n, added.get("id", ""))
        if current is None or current.get("kind") != kind or current.get("deleted"):
            raise _Refused(404, "core.not_found", f"the add-on added a change to {added.get('id')}, which isn't a {kind} it can change")
        added["scope"], added["before"] = current["scope"], copy.deepcopy(current.get("spec"))
        if op == "delete":
            if not (a["whole"] or a["delete"]):
                raise _Refused(403, "addons.delete_denied", f"the add-on added a delete of a {kind}, which it may not delete")
            added.pop("after", None)
            return added
        if added.get("labels") is not None and added["labels"] != (current.get("labels") or {}) and not (a["whole"] or a["labels"]):
            raise _Refused(403, "addons.labels_denied", f"the add-on set the labels of a {kind}, which it may not change")
        added["labelsBefore"] = copy.deepcopy(current.get("labels") or {})
        if added.get("after") is None:
            added["after"] = copy.deepcopy(current.get("spec"))
        elif not a["whole"]:
            readable, _ = self.grants.can_read(kind)
            seen = project(current.get("spec"), readable)
            added["after"] = _apply_diffs(current.get("spec"), added["after"], diff(seen, added["after"]), a["fields"])
        added["diff"] = diff(added["before"], added["after"])
        return added

    def observe(self, point, *changes):
        """Run the observe hooks at point on changes once they are applied,
        and wait for their work."""
        self.observe_set(point, self.change_set(*changes, state="applied"), *range(len(changes)))

    def observe_set(self, point, change_set, *indexes):
        """Run the observe hooks at point on the changes at indexes of a
        change set, and wait for their work."""
        self._declared("observe", point)
        self._hook("observe", point, {"changeSet": self.grants.filter_set(change_set), "changes": list(indexes)})
        self.addon.wait()

    def notify(self, point, data):
        """Run the observe hooks at a point outside the change pipeline, such as
        backups.run.after, with data describing what happened, and wait for
        their work."""
        self._declared("observe", point)
        self._hook("observe", point, {"data": data})
        self.addon.wait()

    def system(self, point, service, config):
        """Run the system hook at point; return the patched configuration."""
        self._declared("system", point)
        reply = self._call("/hooks/" + urllib.parse.quote(point, safe=""),
                           {"point": point, "kind": "system", "config": {"service": service, "config": config}})
        if not isinstance(reply.get("config"), dict):
            raise AssertionError("the hook returned no configuration")
        return reply["config"]

    def provide(self, capability, method, settings=None, input=None):
        """Call a method of a capability the add-on provides, with the
        settings an admin saved and what the method takes."""
        if capability not in self.manifest.get("provides", []):
            raise AssertionError(f"the manifest doesn't provide {capability}, so the panel would never call it")
        body = {"input": {"settings": settings or {}, "input": input if input is not None else {}}}
        return self._call(f"/provide/{capability}/{method}", body)

    def _kind_call(self, resource, action, results=None):
        kind = resource.get("kind", "")
        if kind not in {k["name"] for k in self.manifest.get("kinds", [])}:
            raise AssertionError(f"the manifest adds no kind {kind}")
        body = {"resource": {"scope": {"level": "server"}, "generation": 1, "spec": {}, **resource}, "dir": self.kind_dir}
        if action:
            body["action"] = action
        if results is not None:
            body["results"] = results
        return body

    def plan(self, resource, action=None):
        """Ask for the plan of a resource of a kind the add-on adds, and check
        its steps as the panel does."""
        plan = self._call(f"/kinds/{resource.get('kind', '')}/plan", self._kind_call(resource, action))
        problems = _kinds.check_steps(self.kind_dir, plan.get("steps") or [])
        if problems:
            raise AssertionError("the panel would refuse the plan: " + "; ".join(problems))
        return plan

    def apply(self, resource, action=None):
        """Plan a resource, carry out the plan's steps in kind_dir, and have the
        add-on apply it with what they returned."""
        plan = self.plan(resource, action)
        results = [{"step": s, **_run(s)} for s in plan.get("steps") or []]
        return plan, self._call(f"/kinds/{resource['kind']}/apply", self._kind_call(resource, action, results))

    def request(self, method, path, body=None, actor=ACTOR):
        """Call one of the add-on's routes as the panel passes a request for
        /api/v1/addons/<id>/<path> on, with who asks and the body in chunks;
        return the status and the body."""
        rest = "/" + path.lstrip("/")
        want = rest.split("?")[0]
        if not any(r["method"] == method.upper() and _addon._match_route(r["path"], want) is not None
                   for r in self.manifest.get("routes", [])):
            raise AssertionError(f"the manifest declares no route {method} {rest}, so the panel would refuse the request")
        return self._raw(method.upper(), "/routes" + rest, body, actor)

    def screen(self, path, actor=ACTOR):
        """Ask for one of the add-on's screens, as the panel does for the frame
        it shows it in; return the status and the body."""
        headers = {"Racksail-Frame-Base": f"https://panel.test/api/v1/addons/{self.manifest['id']}/frames/frame_test/",
                   "Racksail-Nonce": "nonce-test"}
        return self._raw("GET", "/ui/" + path.lstrip("/"), None, actor, headers)

    def _raw(self, method, path, body, actor, extra=None):
        conn = _UnixConnection(self._addon_sock)
        try:
            headers = {"Racksail-Request-Id": "req_test", "Racksail-Hook-API": _addon.API_VERSIONS[0],
                       "Racksail-Actor": json.dumps(actor) if actor else "{}", **(extra or {})}
            data = None
            if body is not None:
                raw = body if isinstance(body, bytes) else body.encode() if isinstance(body, str) else json.dumps(body).encode()
                if not isinstance(body, (bytes, str)):
                    headers["Content-Type"] = "application/json"
                # The panel passes a body on without its length, so it goes in
                # chunks.
                data = iter([raw]) if raw else iter([])
            conn.request(method, path, data, headers)
            resp = conn.getresponse()
            return resp.status, resp.read()
        finally:
            conn.close()

    # The API the add-on calls.

    def put(self, kind, resource):
        """Put a resource in the fake panel for the add-on to read and change
        through its panel client; return its ID. A resource without an ID gets
        one made from its kind, and one without a scope belongs to the
        server."""
        with self._lock:
            r = copy.deepcopy(resource)
            if not r.get("id"):
                r["id"] = self._next(kind.split(".")[-1].replace("_", "") + "_test")
            r["kind"] = kind
            r.setdefault("scope", {"level": "server"})
            r.setdefault("spec", {})
            r.setdefault("labels", {})
            now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
            r.setdefault("createdAt", now)
            r["updatedAt"] = now
            r["generation"] = r.get("generation", 0) + 1
            r["revision"] = r.get("revision", 0) + 1
            self.objects[r["id"]] = r
            return r["id"]

    def resource(self, rid):
        """Return a resource the fake panel holds, as the add-on's changes
        left it, or None."""
        with self._lock:
            return copy.deepcopy(self.objects.get(rid))

    def put_secret(self, ref, value):
        """Keep a secret, <owner resource ID>/<name>, for the add-on to read."""
        self.secrets[ref] = value

    def put_secrets(self, rid, values):
        """Set secret fields of a resource the fake panel holds as a change
        that brought their values would: each value is kept as one of the
        resource's secrets and the field holds its reference, which it
        returns by field. The fields are dotted paths, such as a kind's
        secret fields."""
        with self._lock:
            r = self.objects.get(rid)
            if r is None:
                return {}
            cs = self._next("chg_test")
            refs = {}
            for path, value in values.items():
                ref = _secret_ref(rid, path, cs)
                self.secrets[ref] = value
                _set_path(r["spec"], path, ref)
                refs[path] = ref
            return refs

    def _keep_secrets(self, change, cs, values):
        # Does with the values a change brings what the panel does. For a
        # kind the add-on adds, each is the value of one of its secret
        # fields, kept as a secret named for the field and the change set,
        # whose reference the field then holds; a secret field never holds a
        # value itself. Other kinds' values are kept by the name they came
        # with. It returns the values by reference.
        decl = next((k for k in self.manifest.get("kinds") or [] if k.get("name") == change["kind"]), None)
        if decl is None or change["op"] in ("delete", "action"):
            return {f"{change['id']}/{name}": str(v) for name, v in values.items()}
        fields = decl.get("secrets") or []
        doc = change.get("after")
        if not isinstance(doc, dict):
            raise _Refused(422, "core.invalid", f"The settings of a {change['kind']} must be an object.")
        for path in fields:
            v = _path_value(doc, path)
            if isinstance(v, str) and v and not v.startswith(change["id"] + "/"):
                raise _Refused(422, "core.invalid", f"{path} of a {change['kind']} holds a reference to one of the resource's own "
                                                    "secrets, and its value is sent separately, in secrets.")
        kept = {}
        for path, value in values.items():
            if path not in fields:
                raise _Refused(422, "core.invalid", f"{path} isn't a secret field of {change['kind']}.")
            field = ""
            if value != "":
                field = _secret_ref(change["id"], path, cs)
                kept[field] = str(value)
            _set_path(doc, path, field)
        return kept

    def _addon_actor(self):
        return {"type": "addon", "id": "addon_test", "name": self.manifest["id"], "source": "addon"}

    def check_write(self, change):
        """Refuse a change the add-on asked for that its permissions don't
        allow, as the panel does: a scope covering the whole kind allows
        anything; one with limits allows its fields, beyond what the kind
        fills in by itself for a new resource, and deleting, actions and
        labels only as far as it names them. Without the permission for the
        operation at all, the panel refuses it as forbidden."""
        kind, name, op = change["kind"], self.manifest["name"], change["op"]
        if not self.grants.permits(op, kind, change.get("action", "")):
            what = {"create": "create", "update": "change", "delete": "delete"}.get(op, f"run the {change.get('action')} action of")
            raise _Refused(403, "core.forbidden", f"{name} may not {what} a {kind}.")
        a = self.grants.writes(kind)
        # Deleting and running an action carry no change of a field to
        # check: what an action does is its kind's to say.
        if a["whole"] or op in ("delete", "action"):
            return
        if _relabels(change) and not a["labels"]:
            raise _Refused(403, "addons.labels_denied", f"{name} may not change the labels of a {kind}.")
        if op == "create":
            base = _merge_defaults(project(change.get("after"), a["fields"]), self._defaults.get(kind))
            diffs = diff(base, change.get("after"))
        else:
            diffs = diff(change.get("before"), change.get("after"))
        for d in diffs:
            if not path_allowed(d["path"], a["fields"]):
                raise _Refused(403, "addons.field_denied", f"{name} may not change {d['path']} of a {kind}.")

    def _answer(self, change, dry_run, key, secrets=None):
        # Records a change the add-on asked for, plans its change set as the
        # panel would, and applies it, with the secrets it keeps, unless it
        # is a dry run.
        with self._lock:
            if key and key in self._keys:
                return self._keys[key]
            self.check_write(change)
            csid = self._next("chg_api")
            values = self._keep_secrets(change, csid, secrets if isinstance(secrets, dict) else {})
            self.submitted.append({"op": change["op"], "kind": change["kind"], "id": change.get("id", ""),
                                   "action": change.get("action", ""), "spec": copy.deepcopy(change.get("after")),
                                   "input": copy.deepcopy(change.get("input")), "labels": copy.deepcopy(change.get("labels")),
                                   "dryRun": dry_run})
            cs = self.change_set(change, state="planned" if dry_run else "applied", actor=self._addon_actor())
            cs["id"] = csid
            if dry_run:
                cs["dryRun"] = True
            for fn in self._planners:
                fn(cs)
            if not dry_run:
                self._apply(cs)
                self.secrets.update(values)
            answer = (200 if dry_run else 202, self.grants.filter_set(cs))
            if key:
                self._keys[key] = answer
            return answer

    def _apply(self, cs):
        for ch in cs["changes"]:
            rid = ch.get("id", "")
            if ch["op"] == "create":
                r = {"id": rid, "spec": ch.get("after") or {}, "labels": ch.get("labels") or {}, "scope": ch.get("scope")}
                ch["id"] = self.put(ch["kind"], r)
                ch["revision"] = 1
            elif ch["op"] == "update" and rid in self.objects:
                r = self.objects[rid]
                r["spec"] = copy.deepcopy(ch.get("after"))
                if ch.get("labels") is not None:
                    r["labels"] = copy.deepcopy(ch["labels"])
                self.put(ch["kind"], r)
            elif ch["op"] == "delete" and rid in self.objects:
                self.objects[rid]["deleted"] = True
        self.submitted[-1]["id"] = cs["changes"][0].get("id", "")

    def _api_handler(self):
        panel = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *args):
                pass

            def _send(self, status, body, headers=None):
                raw = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json" if status < 400 else "application/problem+json")
                self.send_header("Content-Length", str(len(raw)))
                for k, v in (headers or {}).items():
                    self.send_header(k, v)
                self.end_headers()
                self.wfile.write(raw)

            def _problem(self, status, code, detail):
                self._send(status, _addon.problem(status, code, detail))

            def _serve(self):
                try:
                    raw = _addon.read_body(self.rfile, self.headers)
                    body = json.loads(raw) if raw else {}
                except (_addon.Error, ValueError) as e:
                    self.close_connection = True
                    return self._problem(400, "core.bad_request", f"The request couldn't be read: {e}.")
                try:
                    return self._route(body)
                except _Refused as r:
                    return self._problem(r.status, r.code, r.detail)

            def _route(self, body):
                if self.headers.get("Authorization") != "Bearer " + TOKEN:
                    return self._problem(401, "addons.bad_token", "The request doesn't carry the token of a running add-on.")
                url = urllib.parse.urlsplit(self.path)
                parts = [urllib.parse.unquote(p) for p in url.path.strip("/").split("/")]
                query = urllib.parse.parse_qs(url.query)
                if self.command == "GET" and parts[:1] == ["secrets"]:
                    return self._secret("/".join(parts[1:]))
                if self.command == "GET" and parts[:3] == ["api", "v1", "resources"] and len(parts) == 4:
                    r = panel.objects.get(parts[3])
                    if r is None or r.get("deleted") or not panel.grants.can_read(r["kind"])[1]:
                        return self._problem(404, "core.not_found", f"{parts[3]} doesn't exist or was deleted.")
                    return self._send(200, panel.grants.readable(r))
                if parts[:3] != ["api", "v1", "kinds"] or len(parts) < 4:
                    return self._problem(404, "core.not_found", f"The path {url.path} doesn't exist or was deleted.")
                kind = parts[3]
                if len(parts) == 4 and self.command == "GET":
                    return self._send(200, {"name": kind, "path": f"/api/v1/kinds/{kind}/resources"})
                if len(parts) < 5 or parts[4] != "resources":
                    return self._problem(404, "core.not_found", f"The path {url.path} doesn't exist or was deleted.")
                rid = parts[5] if len(parts) > 5 else ""
                dry_run = query.get("dryRun") == ["true"]
                key = self.headers.get("Idempotency-Key", "")
                # The pipeline looks up an idempotency key before it reads
                # anything, so a retry gets the first answer even once the
                # resource is gone.
                with panel._lock:
                    if key and key in panel._keys and self.command != "GET":
                        return self._send(*panel._keys[key])
                if len(parts) == 5 and self.command == "GET":
                    return self._list(kind, query)
                if len(parts) == 6 and self.command == "GET":
                    return self._send(200, panel.grants.readable(self._find(kind, rid, "read")))
                if len(parts) == 5 and self.command == "POST":
                    return self._create(kind, body, dry_run, key)
                if len(parts) == 6 and self.command == "PUT":
                    return self._update(kind, rid, body, dry_run, key)
                if len(parts) == 6 and self.command == "DELETE":
                    r = self._find(kind, rid, "delete")
                    return self._send(*panel._answer({"op": "delete", "kind": kind, "id": rid, "scope": r["scope"],
                                                      "before": r.get("spec"), "revision": r["revision"]}, dry_run, key))
                if len(parts) == 8 and parts[6] == "actions" and self.command == "POST":
                    r = self._find(kind, rid, "action", parts[7])
                    change = {"op": "action", "kind": kind, "id": rid, "action": parts[7], "scope": r["scope"],
                              "input": body, "before": r.get("spec"), "after": r.get("spec"), "revision": r["revision"],
                              "labels": r.get("labels") or {}, "labelsBefore": r.get("labels") or {}}
                    return self._send(*panel._answer(change, dry_run, key))
                return self._problem(405, "core.method_not_allowed", f"{url.path} doesn't accept {self.command}.")

            def _find(self, kind, rid, op, action=""):
                # The permission for the operation comes before the resource,
                # as the panel checks it.
                name = panel.manifest["name"]
                if op == "read" and not panel.grants.can_read(kind)[1]:
                    raise _Refused(403, "core.forbidden", f"{name} may not read a {kind}.")
                if op != "read" and not panel.grants.permits(op, kind, action):
                    what = {"update": "change", "delete": "delete"}.get(op, f"run the {action} action of")
                    raise _Refused(403, "core.forbidden", f"{name} may not {what} a {kind}.")
                r = panel.objects.get(rid)
                if r is None or r["kind"] != kind or r.get("deleted"):
                    raise _Refused(404, "core.not_found", f"The {kind} {rid} doesn't exist or was deleted.")
                return copy.deepcopy(r)

            def _secret(self, ref):
                if not panel.perms.get("secrets"):
                    return self._problem(403, "addons.no_secrets", f"{panel.manifest['name']} wasn't allowed to read secrets.")
                owner = panel.objects.get(ref.split("/")[0])
                # One that may see some fields of a kind reads only the
                # secrets those fields hold.
                fields, readable = panel.grants.can_read(owner["kind"]) if owner else (None, False)
                if (owner is None or owner.get("deleted") or not readable or ref not in panel.secrets
                        or (fields is not None and not _holds_ref(project(owner.get("spec"), fields), ref))):
                    return self._problem(404, "core.not_found", f"{ref} doesn't exist or was deleted.")
                return self._send(200, {"ref": ref, "value": panel.secrets[ref]}, {"Cache-Control": "no-store"})

            def _list(self, kind, query):
                fields, ok = panel.grants.can_read(kind)
                if not ok:
                    return self._problem(403, "core.forbidden", f"{panel.manifest['name']} may not read a {kind}.")
                if fields is not None and "q" in query:
                    return self._problem(403, "addons.query_denied", f"{panel.manifest['name']} may only search, filter and sort a {kind} list by what it may read, not by q.")
                selectors = query.get("label", [])
                if selectors and not panel.grants.can_read_labels(kind):
                    return self._problem(403, "addons.query_denied", f"{panel.manifest['name']} may only search, filter and sort a {kind} list by what it may read, not by label.")

                def labelled(r):
                    for sel in selectors:
                        k, has_value, v = sel.partition("=")
                        if k not in (r.get("labels") or {}) or (has_value and r["labels"][k] != v):
                            return False
                    return True

                with panel._lock:
                    items = sorted((r for r in panel.objects.values() if r["kind"] == kind and not r.get("deleted") and labelled(r)),
                                   key=lambda r: r["id"])
                cursor = (query.get("cursor") or [""])[0]
                if cursor:
                    items = [r for r in items if r["id"] > cursor]
                try:
                    limit = max(1, min(int((query.get("limit") or ["50"])[0]), 500))
                except ValueError:
                    return self._problem(422, "core.invalid", "limit must be a number from 1 to 500.")
                page = items[:limit]
                nxt = page[-1]["id"] if len(items) > limit else ""
                return self._send(200, {"items": [panel.grants.readable(r) for r in page], "next": nxt})

            def _create(self, kind, body, dry_run, key):
                if not isinstance(body, dict) or not isinstance(body.get("spec"), dict):
                    return self._problem(422, "core.invalid", "A new resource needs its settings as spec.")
                if not panel.grants.permits("create", kind):
                    return self._problem(403, "core.forbidden", f"{panel.manifest['name']} may not create a {kind}.")
                rid = body.get("id") or ""
                if rid and rid in panel.objects and not panel.objects[rid].get("deleted"):
                    return self._problem(409, "core.already_exists", f"{rid} already exists.")
                change = {"op": "create", "kind": kind, "id": rid or panel._next(kind.split(".")[-1].replace("_", "") + "_test"),
                          "after": _merge_defaults(body["spec"], panel._defaults.get(kind)),
                          "scope": {"level": "server"}, "labels": body.get("labels") or {}}
                if panel.grants.writes(kind)["whole"] or not panel._defaults.get(kind):
                    change["after"] = body["spec"]
                status, cs = panel._answer(change, dry_run, key, body.get("secrets"))
                return self._send(status, cs)

            def _update(self, kind, rid, body, dry_run, key):
                if not isinstance(body, dict) or not isinstance(body.get("spec"), dict):
                    return self._problem(422, "core.invalid", "New settings need the whole spec.")
                r = self._find(kind, rid, "update")
                if body.get("revision") and body["revision"] != r["revision"]:
                    return self._problem(409, "core.conflict", f"The {kind} {rid} was changed by someone else. Reload it and try again.")
                labels = body.get("labels")
                change = {"op": "update", "kind": kind, "id": rid, "scope": r["scope"], "revision": r["revision"],
                          "before": r.get("spec"), "after": body["spec"],
                          "labels": labels if labels is not None else r.get("labels") or {}, "labelsBefore": r.get("labels") or {}}
                status, cs = panel._answer(change, dry_run, key, body.get("secrets"))
                return self._send(status, cs)

            do_GET = do_POST = do_PUT = do_DELETE = _serve

        return Handler


def _secret_ref(rid, path, cs):
    """Name the secret holding a field's value as a change set set it, as the
    panel names them: <resource ID>/<field>.<change set ID>, with the field's
    capitals as a hyphen and the letter."""
    return f"{rid}/" + "".join("-" + c.lower() if c.isupper() else c for c in path) + f".{cs}"


def _path_value(doc, path):
    at = doc
    for name in path.split("."):
        if not isinstance(at, dict):
            return None
        at = at.get(name)
    return at


def _set_path(doc, path, value):
    """Set the value at a dotted path of a mapping, making the mappings on
    the way."""
    names = path.split(".")
    for name in names[:-1]:
        if not isinstance(doc.get(name), dict):
            doc[name] = {}
        doc = doc[name]
    doc[names[-1]] = value


def _holds_ref(doc, ref):
    """Report whether a document holds a secret's reference as one of its
    values."""
    if isinstance(doc, str):
        return doc == ref
    if isinstance(doc, list):
        return any(_holds_ref(x, ref) for x in doc)
    if isinstance(doc, dict):
        return any(_holds_ref(x, ref) for x in doc.values())
    return False


def _run(step):
    """Carry out one step of a plan, as the panel's agent does."""
    inp = step.get("input") or {}
    path = inp.get("path", "")
    op = step["op"]
    if op == "WriteFile":
        data = base64.b64decode(inp.get("content", ""))
        changed = not os.path.exists(path) or open(path, "rb").read() != data
        with open(path, "wb") as f:
            f.write(data)
        os.chmod(path, int(inp.get("mode", "0644"), 8))
        return {"result": {"changed": changed}}
    if op == "EnsureDir":
        changed = not os.path.isdir(path)
        if inp.get("parents"):
            os.makedirs(path, exist_ok=True)
        elif changed:
            os.mkdir(path)
        return {"result": {"changed": changed}}
    if op == "RemovePath":
        changed = os.path.lexists(path)
        if os.path.isdir(path) and not os.path.islink(path):
            if inp.get("recursive"):
                shutil.rmtree(path)
            elif changed:
                os.rmdir(path)
        elif changed:
            os.remove(path)
        return {"result": {"changed": changed}}
    if op == "ReadFile":
        with open(path, "rb") as f:
            return {"output": {"content": base64.b64encode(f.read()).decode()}}
    if op == "StatPath":
        if not os.path.lexists(path):
            return {"output": {"exists": False}}
        return {"output": {"exists": True, "info": _info(path)}}
    return {"output": {"entries": [_info(os.path.join(path, n)) for n in sorted(os.listdir(path))]}}


def _info(path):
    st = os.lstat(path)
    modified = datetime.datetime.fromtimestamp(st.st_mtime, datetime.timezone.utc)
    info = {"path": path, "mode": st.st_mode & 0o7777, "owner": "", "group": "", "uid": st.st_uid, "gid": st.st_gid,
            "size": st.st_size, "modTime": modified.strftime("%Y-%m-%dT%H:%M:%SZ")}
    if os.path.islink(path):
        info["target"] = os.readlink(path)
    return info
