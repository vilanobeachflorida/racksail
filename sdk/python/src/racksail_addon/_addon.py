"""Serves the add-on protocol on a Unix socket: health, hooks of every
kind, the methods of capabilities, the plans and applies of kinds, and
routes and screens."""

import argparse
import copy
import http.server
import json
import logging
import os
import re
import signal
import socket
import socketserver
import sys
import threading
import urllib.parse

from . import _yaml
from ._panel import NoPanel, Panel

API_VERSIONS = ("v1",)

MAX_CALL = 8 << 20

log = logging.getLogger("racksail_addon")


class Error(Exception):
    """An error the panel shows as the add-on's answer."""

    status = 502
    code = "addon.failed"

    def __init__(self, detail):
        super().__init__(detail)
        self.detail = detail


class Failed(Error):
    """Something the add-on depends on didn't work, such as a service that
    doesn't answer."""


class Invalid(Error):
    """Settings or input that can't work."""

    status = 422
    code = "addon.invalid"


class Deny(Exception):
    """A validate hook's refusal, with the reason shown to the person making
    the change."""

    def __init__(self, reason):
        super().__init__(reason)
        self.reason = reason


_LEVELS = ("observe", "validate", "modify", "system")


def match_point(declared, point):
    """Report whether a point is one a declared point covers, where * stands
    for one part of the name."""
    want, got = declared.split("."), point.split(".")
    return len(want) == len(got) and all(w in ("*", g) for w, g in zip(want, got))


class Call:
    """A hook call: the point, who makes the change, the change set with only
    what the add-on may read, and data at points outside the pipeline."""

    def __init__(self, body):
        self.point = body.get("point", "")
        self.actor = body.get("actor")
        self.change_set = body.get("changeSet")
        self.data = body.get("data")
        changes = (self.change_set or {}).get("changes") or []
        self.changes = [changes[i] for i in body.get("changes") or [] if 0 <= i < len(changes)]
        index = body.get("change")
        self.change = changes[index] if isinstance(index, int) and 0 <= index < len(changes) else None
        config = body.get("config") or {}
        self.service = config.get("service", "")
        self.config = config.get("config") or {}

    def add(self, change):
        """Add a change to the change set, from a modify hook."""
        self.change_set.setdefault("changes", []).append(change)

    def add_effect(self, effect):
        """Add an effect to the change set, from a modify hook."""
        self.change_set.setdefault("effects", []).append(effect)


class Addon:
    """An add-on: its manifest, and what it answers on its socket. Each
    registration adds itself to the manifest with the hook level it needs."""

    def __init__(self, manifest):
        self._manifest = dict(manifest)
        self._manifest.setdefault("format", 1)
        self._manifest.setdefault("apiVersions", list(API_VERSIONS))
        self._hooks = []
        self._provides = {}
        self._kinds = {}
        self._routes = []
        self._screens = None
        self._threads = []
        self._lock = threading.Lock()
        self.panel = None
        self.check = None

    def _hook(self, kind, point, fn, priority=0, deadline_ms=0, failure="", security=False):
        decl = {"point": point, "kind": kind}
        if priority:
            decl["priority"] = priority
        if deadline_ms:
            decl["deadline"] = f"{deadline_ms // 1000}s" if deadline_ms % 1000 == 0 else f"{deadline_ms}ms"
        if failure:
            decl["failureMode"] = failure
        if security:
            decl["security"] = True
        self._hooks.append((decl, fn))
        return fn

    def validate(self, point, **opts):
        """Register a validate hook: it returns to allow the change, and raises
        Deny to refuse it."""
        return lambda fn: self._hook("validate", point, fn, **opts)

    def modify(self, point, **opts):
        """Register a modify hook: it changes the settings of call.changes in
        place, or adds changes and effects with call.add and call.add_effect."""
        return lambda fn: self._hook("modify", point, fn, **opts)

    def observe(self, point, **opts):
        """Register an observe hook, which the add-on answers at once and runs
        in the background."""
        return lambda fn: self._hook("observe", point, fn, **opts)

    def system(self, point):
        """Register a system hook, which patches call.config in place."""
        return lambda fn: self._hook("system", point, fn)

    def provide(self, capability, method):
        """Register a method of a capability, called with the settings an
        admin saved and what the method takes."""

        def register(fn):
            self._provides.setdefault(capability, {})[method] = fn
            return fn

        return register

    def provide_dns(self, open_provider):
        """Provide dns: open_provider(settings) returns an object with
        zones(), records(zone) and set_records(zone, set)."""
        self.provide("dns", "zones")(lambda s, _: {"zones": list(open_provider(s).zones())})
        self.provide("dns", "records")(lambda s, i: {"records": list(open_provider(s).records(i["zone"]))})
        self.provide("dns", "set-records")(lambda s, i: open_provider(s).set_records(i["zone"], i["set"]) or {})

    def kind(self, decl, plan, apply):
        """Add a kind: plan(call) returns its plan, and apply(call) what
        applying it gave once the plan's steps ran."""
        self._kinds[decl["name"]] = (dict(decl), plan, apply)

    def route(self, method, path, summary=""):
        """Register an API route, where {name} stands for one part of the
        path; the handler gets the request and the parts by name."""

        def register(fn):
            decl = {"method": method.upper(), "path": path}
            if summary:
                decl["summary"] = summary
            self._routes.append((decl, fn))
            return fn

        return register

    def screens(self, fn):
        """Register what serves the add-on's screens: fn(request, path)."""
        self._screens = fn
        return fn

    def manifest(self):
        """Return the manifest with what the add-on registered."""
        m = copy.deepcopy(self._manifest)
        if self._hooks:
            m["hooks"] = [decl for decl, _ in self._hooks]
        if self._provides:
            m["provides"] = sorted(set(m.get("provides", [])) | set(self._provides))
        levels = {decl["kind"] for decl, _ in self._hooks}
        if self._kinds:
            levels.add("system")
        if levels:
            perms = m.setdefault("permissions", {})
            perms["hooks"] = [lv for lv in _LEVELS if lv in levels or lv in perms.get("hooks", [])]
        if self._routes:
            m["routes"] = [decl for decl, _ in self._routes]
        if self._kinds:
            m["kinds"] = [decl for decl, _, _ in self._kinds.values()]
        order = ["format", "id", "name", "version", "license", "source", "author", "description", "apiVersions",
                 "hooks", "provides", "permissions", "ui", "routes", "kinds"]
        out = {k: m[k] for k in order if k in m}
        out.update({k: v for k, v in m.items() if k not in out})
        if "permissions" in out:
            p = out["permissions"]
            porder = ["hooks", "read", "write", "secrets", "network", "resources", "override"]
            out["permissions"] = {k: p[k] for k in porder if k in p} | {k: v for k, v in p.items() if k not in porder}
        return out

    def manifest_yaml(self):
        """Return the manifest as addon.yaml."""
        return _yaml.dump(self.manifest())

    def validate_manifest(self):
        """Return the problems the panel would find with the manifest."""
        m, problems = self.manifest(), []
        if not re.fullmatch(r"[a-z0-9][a-z0-9-]{1,62}", m.get("id", "")):
            problems.append("the id must be lowercase letters, digits and hyphens")
        if not re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?", m.get("version", "")):
            problems.append("the version must be semantic, such as 1.0.0")
        for key in ("name", "license", "source", "author", "description"):
            if not str(m.get(key, "")).strip():
                problems.append(f"the manifest needs {key}")
        if not set(m.get("apiVersions", [])) & set(API_VERSIONS):
            problems.append("the manifest shares no hook API version with the SDK")
        for decl in m.get("hooks", []):
            if not re.fullmatch(r"[a-z][a-z0-9-]*(\.[a-z0-9*][a-z0-9_*-]*)+", decl["point"]):
                problems.append(f"the hook point {decl['point']} isn't a point's name")
            if decl["kind"] == "system" and "*" in decl["point"]:
                problems.append(f"the system hook at {decl['point']} names one point, without *")
        return problems

    def wait(self):
        """Wait for observe hooks still at work."""
        with self._lock:
            threads, self._threads = self._threads, []
        for t in threads:
            t.join()

    # Answering calls.

    def _answer_hook(self, point, body):
        kind = body.get("kind", "")
        hooks = [(d, fn) for d, fn in self._hooks if d["kind"] == kind and match_point(d["point"], point)]
        if not hooks:
            return 404, {"title": f"No {kind} hook at {point}", "status": 404}
        call = Call(body)
        if kind == "observe":
            for _, fn in hooks:
                t = threading.Thread(target=self._observe, args=(fn, call), daemon=True)
                with self._lock:
                    self._threads.append(t)
                t.start()
            return 200, {}
        if kind == "validate":
            for _, fn in hooks:
                try:
                    fn(call)
                except Deny as d:
                    return 200, {"deny": True, "reason": d.reason}
            return 200, {}
        for _, fn in hooks:
            fn(call)
        if kind == "system":
            return 200, {"config": call.config}
        return 200, {"changeSet": call.change_set}

    def _observe(self, fn, call):
        try:
            fn(call)
        except Exception:
            log.exception("an observe hook at %s failed", call.point)

    def _answer_provide(self, capability, method, body):
        fn = self._provides.get(capability, {}).get(method)
        if fn is None:
            return 404, {"title": f"The add-on doesn't provide {capability} {method}", "status": 404}
        call = body.get("input") or {}
        out = fn(call.get("settings") or {}, call.get("input") or {})
        return 200, out if out is not None else {}

    def _answer_kind(self, kind, stage, body):
        entry = self._kinds.get(kind)
        if entry is None or stage not in ("plan", "apply"):
            return 404, {"title": f"The add-on doesn't add {kind}", "status": 404}
        out = (entry[1] if stage == "plan" else entry[2])(body)
        return 200, out or {}

    def _find_route(self, method, path):
        for decl, fn in self._routes:
            if decl["method"] != method:
                continue
            want, got = decl["path"].strip("/").split("/"), path.strip("/").split("/")
            if len(want) != len(got):
                continue
            params = {}
            for w, g in zip(want, got):
                if w.startswith("{") and w.endswith("}") and g:
                    params[w[1:-1]] = urllib.parse.unquote(g)
                elif w != g:
                    break
            else:
                return fn, params
        return None, None

    def handler(self):
        """Return the request handler class that serves the add-on."""
        addon = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, fmt, *args):
                log.debug(fmt, *args)

            def _send(self, status, body, content_type="application/json"):
                raw = body if isinstance(body, bytes) else json.dumps(body).encode()
                if status >= 400 and content_type == "application/json":
                    content_type = "application/problem+json"
                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def body(self):
                n = int(self.headers.get("Content-Length") or 0)
                if n > MAX_CALL:
                    raise Invalid("the call is too large")
                raw = self.rfile.read(n) if n else b""
                return raw

            def _serve(self):
                url = urllib.parse.urlsplit(self.path)
                parts = url.path.strip("/").split("/")
                try:
                    if self.command == "GET" and url.path == "/health":
                        status = "ok"
                        if addon.check is not None:
                            try:
                                addon.check()
                            except Exception as e:
                                log.warning("the add-on can't take calls: %s", e)
                                status = "degraded"
                        m = addon.manifest()
                        return self._send(200, {"status": status, "version": m.get("version", ""), "apiVersion": API_VERSIONS[0]})
                    if self.command == "POST" and len(parts) == 2 and parts[0] == "hooks":
                        return self._send(*addon._answer_hook(urllib.parse.unquote(parts[1]), self.json()))
                    if self.command == "POST" and len(parts) == 3 and parts[0] == "provide":
                        return self._send(*addon._answer_provide(parts[1], parts[2], self.json()))
                    if self.command == "POST" and len(parts) == 3 and parts[0] == "kinds":
                        return self._send(*addon._answer_kind(parts[1], parts[2], self.json()))
                    if parts[0] == "routes":
                        fn, params = addon._find_route(self.command, "/" + "/".join(parts[1:]))
                        if fn is None:
                            return self._send(404, {"title": "No such route", "status": 404})
                        return self._reply(fn(Request(self, url, "/" + "/".join(parts[1:])), **params))
                    if self.command == "GET" and parts[0] == "ui" and addon._screens is not None:
                        return self._reply(addon._screens(Request(self, url, "/" + "/".join(parts[1:])), "/".join(parts[1:])))
                    return self._send(404, {"title": "Not found", "status": 404})
                except Error as e:
                    return self._send(e.status, {"type": "https://racksail.dev/errors/" + e.code, "title": e.detail,
                                                 "status": e.status, "detail": e.detail, "code": e.code})
                except Deny as d:
                    return self._send(422, {"title": d.reason, "status": 422, "detail": d.reason, "code": "addon.denied"})
                except Exception as e:
                    log.exception("answering %s %s", self.command, url.path)
                    return self._send(502, {"title": str(e), "status": 502, "detail": str(e), "code": "addon.failed"})

            def json(self):
                raw = self.body()
                try:
                    return json.loads(raw or b"{}")
                except ValueError as e:
                    raise Invalid(f"the call isn't JSON: {e}") from None

            def _reply(self, out):
                if isinstance(out, tuple):
                    status, body, *rest = out
                    ctype = rest[0] if rest else ("application/json" if not isinstance(body, (bytes, str)) else "text/plain; charset=utf-8")
                    return self._send(status, body.encode() if isinstance(body, str) else body, ctype)
                return self._send(200, out if out is not None else {})

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = _serve

        return Handler

    def listen(self, path=None):
        """Return the server for the socket systemd passed, or the one path
        names."""
        handler = self.handler()

        class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
            daemon_threads = True

        if os.environ.get("LISTEN_FDS") == "1" and os.environ.get("LISTEN_PID") == str(os.getpid()):
            server = Server(None, handler, bind_and_activate=False)
            server.socket = socket.socket(fileno=3)
            return server
        if not path:
            raise SystemExit("systemd passed no socket; name one with --socket")
        if os.path.exists(path):
            os.unlink(path)
        return Server(path, handler)

    def run(self, argv=None):
        """The add-on program's main: with the argument manifest it prints its
        addon.yaml; otherwise it serves until it is told to stop."""
        parser = argparse.ArgumentParser(prog=self._manifest.get("id"))
        parser.add_argument("--socket", "-socket", default="")
        parser.add_argument("command", nargs="?")
        args = parser.parse_args(argv)
        if args.command == "manifest":
            sys.stdout.write(self.manifest_yaml())
            return
        if args.command:
            raise SystemExit(f"unknown command {args.command!r}")
        problems = self.validate_manifest()
        if problems:
            raise SystemExit("the manifest can't be used: " + "; ".join(problems))
        if self.panel is None:
            try:
                self.panel = Panel.connect()
            except NoPanel:
                pass
        server = self.listen(args.socket)
        signal.signal(signal.SIGTERM, lambda *_: threading.Thread(target=server.shutdown).start())
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass
        finally:
            server.server_close()
            self.wait()


class Request:
    """A request for a route or a screen, with who asks."""

    def __init__(self, handler, url, path):
        self.method = handler.command
        self.path = path
        self.query = urllib.parse.parse_qs(url.query)
        self.headers = handler.headers
        self._handler = handler
        actor = handler.headers.get("Racksail-Actor")
        self.actor = json.loads(actor) if actor else None
        self.request_id = handler.headers.get("Racksail-Request-Id", "")
        self.frame_base = handler.headers.get("Racksail-Frame-Base", "")
        self.nonce = handler.headers.get("Racksail-Nonce", "")

    def body(self):
        """Return the request's body."""
        return self._handler.body()

    def json(self):
        """Return the request's body decoded from JSON."""
        return self._handler.json()


def decode_settings(settings, known):
    """Return a provider's settings, refusing settings it doesn't know, so a
    misspelt one is reported to the admin rather than ignored."""
    unknown = sorted(set(settings) - set(known))
    if unknown:
        raise Invalid("the settings have " + ", ".join(unknown) + ", which the add-on doesn't know")
    return {k: settings.get(k) for k in known}
