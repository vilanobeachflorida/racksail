"""A fake panel for an add-on's tests.

FakePanel checks the add-on's manifest as the panel does, serves the
add-on on a Unix socket and calls it there with only what its permissions
let it read, and serves the API the add-on's panel client calls back,
holding those calls to the same permissions:

    with FakePanel(addon) as panel:
        denied, reason = panel.validate("web.site.deploy.validate", change)
"""

import base64
import copy
import datetime
import http.server
import json
import os
import shutil
import socketserver
import tempfile
import threading
import urllib.parse

from . import _addon, _kinds
from ._panel import Panel, _UnixConnection

ACTOR = {"type": "user", "id": "user_test", "name": "ada", "source": "ui"}
TOKEN = "rsa_test_token"


class _Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


def _scope(scopes, kind):
    return [s for s in scopes if s.get("kind") == kind]


def _whole(s):
    return not s.get("fields") and not s.get("labels") and not s.get("delete") and not s.get("actions")


class FakePanel:
    """A panel that calls one add-on, and answers its API calls."""

    def __init__(self, addon, kind_dir=None):
        problems = addon.validate_manifest()
        if problems:
            raise AssertionError("the panel would refuse the manifest: " + "; ".join(problems))
        self.addon = addon
        self.manifest = addon.manifest()
        self.perms = self.manifest.get("permissions", {})
        self.dir = tempfile.mkdtemp(prefix="addontest", dir="/tmp")
        self.kind_dir = kind_dir or os.path.join(self.dir, "kinds")
        os.makedirs(self.kind_dir, exist_ok=True)
        self.objects = {}
        self.secrets = {}
        self.submitted = []
        self._serial = 0
        self._lock = threading.Lock()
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

    # What the add-on may read.

    def _reads(self, kind):
        scopes = _scope(self.perms.get("read", []), kind) + _scope(self.perms.get("write", []), kind)
        if not scopes:
            return False, [], False
        if any(_whole(s) for s in scopes):
            return True, None, True
        fields = [f for s in scopes for f in s.get("fields", [])]
        return True, fields, any(s.get("labels") for s in scopes)

    @staticmethod
    def _project(doc, fields):
        if fields is None or not isinstance(doc, dict):
            return doc
        out = {}
        for f in fields:
            cur, parts = doc, f.split(".")
            for p in parts:
                cur = cur.get(p) if isinstance(cur, dict) else None
            if cur is None:
                continue
            dst = out
            for p in parts[:-1]:
                dst = dst.setdefault(p, {})
            dst[parts[-1]] = copy.deepcopy(cur)
        return out

    def _filter(self, change):
        ok, fields, labels = self._reads(change.get("kind", ""))
        out = copy.deepcopy(change)
        if not ok:
            return {k: v for k, v in out.items() if k in ("op", "kind", "id", "action", "scope", "source")}
        for key in ("before", "after"):
            if key in out:
                out[key] = self._project(out[key], fields)
        out.pop("input", None)
        if not labels:
            out.pop("labels", None)
            out.pop("labelsBefore", None)
        return out

    def _declared(self, kind, point):
        if not any(h["kind"] == kind and _addon.match_point(h["point"], point) for h in self.manifest.get("hooks", [])):
            raise AssertionError(f"the manifest declares no {kind} hook at {point}, so the panel would never call it")

    def _call(self, path, body):
        conn = _UnixConnection(self._addon_sock)
        try:
            conn.request("POST", path, json.dumps(body).encode(), {"Content-Type": "application/json"})
            resp = conn.getresponse()
            raw = resp.read()
            out = json.loads(raw) if raw else {}
            if resp.status >= 400:
                raise _addon.Error(out.get("detail") or out.get("title") or f"the add-on answered {resp.status}")
            return out
        finally:
            conn.close()

    def _hook(self, kind, point, changes=None, data=None, **extra):
        body = {"point": point, "kind": kind, "actor": ACTOR, **extra}
        if changes is not None:
            body["changeSet"] = {"id": "chs_test", "changes": [self._filter(c) for c in changes]}
            body["changes"] = list(range(len(changes)))
        if data is not None:
            body["data"] = data
        return self._call("/hooks/" + urllib.parse.quote(point, safe=""), body)

    # The panel's calls.

    def health(self):
        """Ask the add-on how it is."""
        conn = _UnixConnection(self._addon_sock)
        try:
            conn.request("GET", "/health")
            return json.loads(conn.getresponse().read())
        finally:
            conn.close()

    def validate(self, point, change):
        """Run the validate hook at point on one change; return whether it
        refused it, and why."""
        self._declared("validate", point)
        body = {"point": point, "kind": "validate", "actor": ACTOR,
                "changeSet": {"id": "chs_test", "changes": [self._filter(change)]}, "change": 0}
        reply = self._call("/hooks/" + urllib.parse.quote(point, safe=""), body)
        return bool(reply.get("deny")), reply.get("reason", "")

    def check(self, point, data):
        """Run the validate hook at a point outside the change pipeline, such
        as auth.login.validate."""
        self._declared("validate", point)
        reply = self._hook("validate", point, data=data)
        return bool(reply.get("deny")), reply.get("reason", "")

    def modify(self, point, *changes):
        """Run the modify hook at point; return the change set, after checking
        the hook changed only the fields it may write."""
        self._declared("modify", point)
        sent = [self._filter(c) for c in changes]
        reply = self._hook("modify", point, changes=list(changes))
        got = (reply.get("changeSet") or {}).get("changes") or sent
        for before, after in zip(sent, got):
            if before.get("after") == after.get("after"):
                continue
            scopes = _scope(self.perms.get("write", []), after.get("kind", ""))
            if not scopes:
                raise AssertionError(f"the hook changed a {after.get('kind')}, which its permissions don't let it write")
            if not any(_whole(s) for s in scopes):
                fields = [f for s in scopes for f in s.get("fields", [])]
                old, new = before.get("after") or {}, after.get("after") or {}
                for key in set(old) | set(new):
                    if old.get(key) != new.get(key) and not any(f == key or f.startswith(key + ".") or key.startswith(f + ".") for f in fields):
                        raise AssertionError(f"the hook changed {key} of {after.get('kind')}, which its permissions don't let it write")
        for added in got[len(sent):]:
            if not _scope(self.perms.get("write", []), added.get("kind", "")):
                raise AssertionError(f"the hook added a change of {added.get('kind')}, which its permissions don't let it write")
        return reply.get("changeSet")

    def observe(self, point, *changes):
        """Run the observe hooks at point and wait for their work."""
        self._declared("observe", point)
        self._hook("observe", point, changes=list(changes))
        self.addon.wait()

    def notify(self, point, data):
        """Run the observe hooks at a point outside the change pipeline, such as
        backups.run.after, and wait for their work."""
        self._declared("observe", point)
        self._hook("observe", point, data=data)
        self.addon.wait()

    def system(self, point, service, config):
        """Run the system hook at point; return the patched configuration."""
        self._declared("system", point)
        reply = self._hook("system", point, config={"service": service, "config": config})
        if "config" not in reply:
            raise AssertionError("the hook returned no configuration")
        return reply["config"]

    def provide(self, capability, method, settings=None, input=None):
        """Call a method of a capability the add-on provides."""
        if capability not in self.manifest.get("provides", []):
            raise AssertionError(f"the manifest doesn't provide {capability}, so the panel would never call it")
        body = {"input": {"settings": settings or {}, "input": input or {}}}
        return self._call(f"/provide/{capability}/{method}", body)

    def plan(self, resource, action=None):
        """Ask for the plan of a resource of a kind the add-on adds, and check
        its steps as the panel does."""
        kind = resource.get("kind", "")
        if kind not in {k["name"] for k in self.manifest.get("kinds", [])}:
            raise AssertionError(f"the manifest adds no kind {kind}")
        body = {"resource": {"scope": {"level": "server"}, "generation": 1, "spec": {}, **resource}, "dir": self.kind_dir}
        if action:
            body["action"] = action
        plan = self._call(f"/kinds/{kind}/plan", body)
        problems = _kinds.check_steps(self.kind_dir, plan.get("steps") or [])
        if problems:
            raise AssertionError("the panel would refuse the plan: " + "; ".join(problems))
        return plan

    def apply(self, resource, action=None):
        """Plan a resource, carry out the plan's steps in kind_dir, and have the
        add-on apply it with what they returned."""
        plan = self.plan(resource, action)
        results = [{"step": s, **_run(s)} for s in plan.get("steps") or []]
        body = {"resource": {"scope": {"level": "server"}, "generation": 1, "spec": {}, **resource}, "dir": self.kind_dir, "results": results}
        if action:
            body["action"] = action
        return plan, self._call(f"/kinds/{resource['kind']}/apply", body)

    def request(self, method, path, body=None, actor=ACTOR):
        """Call one of the add-on's routes as the panel passes a request on;
        return the status and the body."""
        rest = "/" + path.lstrip("/")
        if self.addon._find_route(method.upper(), rest.split("?")[0])[0] is None:
            raise AssertionError(f"the manifest declares no route {method} {rest}")
        return self._raw(method.upper(), "/routes" + rest, body, actor)

    def screen(self, path, actor=ACTOR):
        """Ask for one of the add-on's screens; return the status and the body."""
        return self._raw("GET", "/ui/" + path.lstrip("/"), None, actor)

    def _raw(self, method, path, body, actor):
        conn = _UnixConnection(self._addon_sock)
        try:
            headers = {"Racksail-Request-Id": "req_test"}
            if actor:
                headers["Racksail-Actor"] = json.dumps(actor)
            data = body if isinstance(body, bytes) else (json.dumps(body).encode() if body is not None else None)
            conn.request(method, path, data, headers)
            resp = conn.getresponse()
            return resp.status, resp.read()
        finally:
            conn.close()

    # The API the add-on calls.

    def put(self, kind, resource):
        """Put a resource in the fake panel for the add-on to read; return its
        ID."""
        with self._lock:
            r = copy.deepcopy(resource)
            if not r.get("id"):
                self._serial += 1
                r["id"] = f"{kind.split('.')[-1].replace('_', '')}_test{self._serial:04d}"
            r["kind"] = kind
            r.setdefault("scope", {"level": "server"})
            r.setdefault("spec", {})
            r["revision"] = r.get("revision", 0) + 1
            self.objects[r["id"]] = r
            return r["id"]

    def put_secret(self, ref, value):
        """Keep a secret, <owner resource ID>/<name>, for the add-on to read."""
        self.secrets[ref] = value

    def _readable(self, r):
        _, fields, labels = self._reads(r["kind"])
        out = copy.deepcopy(r)
        out["spec"] = self._project(out.get("spec"), fields)
        if not labels:
            out.pop("labels", None)
        return out

    def _api_handler(self):
        panel = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *args):
                pass

            def _send(self, status, body):
                raw = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json" if status < 400 else "application/problem+json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def _problem(self, status, code, detail):
                self._send(status, {"status": status, "code": code, "title": detail, "detail": detail})

            def _body(self):
                n = int(self.headers.get("Content-Length") or 0)
                return json.loads(self.rfile.read(n)) if n else {}

            def _serve(self):
                if self.headers.get("Authorization") != "Bearer " + TOKEN:
                    return self._problem(401, "auth.unauthenticated", "The token isn't the add-on's.")
                url = urllib.parse.urlsplit(self.path)
                parts = [urllib.parse.unquote(p) for p in url.path.strip("/").split("/")]
                query = urllib.parse.parse_qs(url.query)
                dry = query.get("dryRun") == ["true"]
                if parts[:1] == ["secrets"]:
                    ref = "/".join(parts[1:])
                    owner = panel.objects.get(ref.split("/")[0])
                    if not panel.perms.get("secrets"):
                        return self._problem(403, "addons.no_secrets", "The add-on wasn't allowed to read secrets.")
                    if owner is None or not panel._reads(owner["kind"])[0] or ref not in panel.secrets:
                        return self._problem(404, "not_found", f"There is no {ref}.")
                    return self._send(200, {"ref": ref, "value": panel.secrets[ref]})
                if parts[:3] != ["api", "v1", "kinds"] or len(parts) < 4:
                    return self._problem(404, "not_found", "No such operation.")
                kind = parts[3]
                if len(parts) == 4 and self.command == "GET":
                    return self._send(200, {"name": kind, "path": f"/api/v1/kinds/{kind}/resources"})
                readable = panel._reads(kind)[0]
                writes = _scope(panel.perms.get("write", []), kind)
                if len(parts) == 5 and self.command == "GET":
                    if not readable:
                        return self._problem(403, "auth.forbidden", f"The add-on may not read {kind}.")
                    items = [panel._readable(r) for r in panel.objects.values() if r["kind"] == kind]
                    return self._send(200, {"items": items, "next": ""})
                rid = parts[5] if len(parts) > 5 else ""
                if self.command == "GET" and len(parts) == 6:
                    r = panel.objects.get(rid)
                    if not readable or r is None or r["kind"] != kind:
                        return self._problem(404, "not_found", f"There is no {rid}.")
                    return self._send(200, panel._readable(r))
                if not writes:
                    return self._problem(403, "auth.forbidden", f"The add-on may not change {kind}.")
                body = self._body()
                op = {"POST": "create", "PUT": "update", "DELETE": "delete"}.get(self.command, "")
                action = ""
                if len(parts) == 8 and parts[6] == "actions":
                    op, action = "action", parts[7]
                    if not any(_whole(s) or action in s.get("actions", []) for s in writes):
                        return self._problem(403, "addons.action_denied", f"The add-on may not run {action} of {kind}.")
                if op == "delete" and not any(_whole(s) or s.get("delete") for s in writes):
                    return self._problem(403, "addons.delete_denied", f"The add-on may not delete a {kind}.")
                with panel._lock:
                    panel.submitted.append({"op": op, "kind": kind, "id": rid or body.get("id", ""), "action": action,
                                            "spec": body.get("spec"), "input": body if op == "action" else None,
                                            "labels": body.get("labels"), "dryRun": dry})
                if not dry:
                    if op == "create":
                        rid = panel.put(kind, {"id": body.get("id", ""), "spec": body.get("spec", {}), "labels": body.get("labels") or {}})
                    elif op == "update" and rid in panel.objects:
                        merged = dict(panel.objects[rid])
                        if body.get("spec") is not None:
                            merged["spec"] = {**merged.get("spec", {}), **body["spec"]}
                        if body.get("labels") is not None:
                            merged["labels"] = body["labels"]
                        panel.put(kind, merged)
                    elif op == "delete":
                        panel.objects.pop(rid, None)
                return self._send(200, {"id": "chs_test", "changes": [{"op": op, "kind": kind, "id": rid, "action": action}]})

            do_GET = do_POST = do_PUT = do_DELETE = _serve

        return Handler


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
        if os.path.isdir(path) and inp.get("recursive"):
            shutil.rmtree(path)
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
    return {"path": path, "mode": st.st_mode & 0o7777, "owner": "", "group": "", "uid": st.st_uid, "gid": st.st_gid,
            "size": st.st_size, "modTime": modified.strftime("%Y-%m-%dT%H:%M:%SZ")}
