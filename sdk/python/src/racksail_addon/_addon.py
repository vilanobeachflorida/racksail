"""Serves the add-on protocol on a Unix socket: health, hooks of every
kind, the methods of capabilities, the plans and applies of kinds, and
routes and screens."""

import argparse
import base64
import binascii
import copy
import datetime
import http
import http.server
import ipaddress
import json
import logging
import os
import re
import signal
import socket
import socketserver
import sys
import threading
import time
import urllib.parse

from . import _manifest, _yaml
from ._kinds import check_steps
from ._panel import NoPanel, Panel

API_VERSIONS = _manifest.API_VERSIONS

#: The most the panel sends in one call or request; a change set is far
#: smaller.
MAX_CALL = 8 << 20

log = logging.getLogger("racksail_addon")

#: How long the panel waits for a validate, modify or system hook that
#: declares no deadline, in seconds.
_DEFAULT_DEADLINE = 2.0

_TITLES = {400: "Bad Request", 404: "Not Found", 405: "Method Not Allowed", 413: "Request Entity Too Large",
           422: "Unprocessable Entity", 500: "Internal Server Error", 501: "Not Implemented", 502: "Bad Gateway"}


def problem(status, code, detail):
    """Return problem details as the panel reads them: a title, the status,
    a stable code and the detail it shows."""
    title = _TITLES.get(status)
    if title is None:
        try:
            title = http.HTTPStatus(status).phrase
        except ValueError:
            title = "Error"
    return {"title": title, "status": status, "code": code, "detail": detail}


class Error(Exception):
    """An error the panel shows as the add-on's answer. code is a stable
    code in the form <add-on>.<snake_case>, such as cloudflare.token_refused."""

    status = 502
    code = "addon.failed"

    def __init__(self, detail, code=None, status=None):
        super().__init__(detail)
        self.detail = detail
        if code:
            self.code = code
        if status:
            self.status = status


class Failed(Error):
    """Something the add-on depends on didn't work, such as a service that
    doesn't answer."""


class Invalid(Error):
    """Settings or input that can't work."""

    status = 422
    code = "addon.invalid"


class _BadCall(Error):
    status = 400
    code = "addon.bad_call"


class Deny(Exception):
    """A validate hook's refusal, with the reason shown to the person making
    the change."""

    def __init__(self, reason):
        super().__init__(reason)
        self.reason = reason


match_point = _manifest.match_point

_KINDS_OF = {dict: "an object", str: "a string", list: "a list"}


def _check_call(body, members, where=""):
    """Refuse a protocol call, or the part of one where names, that isn't an
    object, or one whose members aren't of the types the protocol gives
    them, as a call the add-on can't read rather than as its failure."""
    said = f"its {where}" if where else "it"
    if not isinstance(body, dict):
        raise _BadCall(f"The call isn't what the add-on protocol says: {said} isn't an object.")
    for name, want in members:
        if body.get(name) is not None and not isinstance(body[name], want):
            within = f"{where}.{name}" if where else name
            raise _BadCall(f"The call isn't what the add-on protocol says: its {within} isn't {_KINDS_OF[want]}.")


class Call:
    """A hook call: the point, who makes the change, the change set with only
    what the add-on may read, and data at points outside the pipeline.

    deadline is the time.monotonic() by which the hook is to be done: once
    its deadline has passed since the call came, for a validate, modify or
    system hook, as the panel stops waiting then, and once the add-on's
    observe_timeout has, for an observe hook."""

    def __init__(self, body, deadline=None):
        self.deadline = deadline
        self.point = body.get("point", "")
        self.actor = body.get("actor")
        self.change_set = body.get("changeSet")
        self.data = body.get("data")
        changes = (self.change_set or {}).get("changes") or []
        self.indexes = [i for i in body.get("changes") or [] if isinstance(i, int) and 0 <= i < len(changes)]
        self.changes = [changes[i] for i in self.indexes]
        index = body.get("change")
        self.change = changes[index] if isinstance(index, int) and 0 <= index < len(changes) else None
        config = body.get("config") or {}
        self.service = config.get("service", "")
        self.config = config.get("config") or {}

    def time_left(self):
        """Return the seconds left before the deadline, or None for a call
        with none: pass it on as the timeout of what the hook waits for, so
        that it stops in time."""
        if self.deadline is None:
            return None
        return max(0.0, self.deadline - time.monotonic())

    def add(self, change):
        """Add a change to the change set, from a modify hook, which the
        preview labels as the add-on's. The panel checks it against what the
        add-on may write."""
        change = dict(change)
        change.setdefault("source", {"type": "addon"})
        self.change_set.setdefault("changes", []).append(change)

    def add_effect(self, effect):
        """Add an effect to the change set, from a modify hook, such as a call
        the add-on makes to an outside service once the change is applied."""
        self.change_set.setdefault("effects", []).append(effect)


def sign_in(subject, username="", name="", email="", groups=(), signed_in_at=None):
    """Return a sign-in provider's answer for someone it knows: subject never
    changes for the person at the provider, unlike a username or an email
    address. signed_in_at is when they last signed in at the provider, for
    providers that know, as a datetime or as seconds since the epoch, which
    is how an OpenID Connect ID token's auth_time says it; the panel checks
    it when someone confirms it's them there."""
    identity = {"subject": subject}
    for key, value in (("username", username), ("name", name), ("email", email)):
        if value:
            identity[key] = value
    if groups:
        identity["groups"] = list(groups)
    if signed_in_at is not None:
        identity["signedInAt"] = _rfc3339(signed_in_at)
    return {"identity": identity}


def _rfc3339(when):
    # A time as the panel reads it. A datetime without a time zone is UTC,
    # as seconds since the epoch are.
    if isinstance(when, (int, float)) and not isinstance(when, bool):
        when = datetime.datetime.fromtimestamp(when, datetime.timezone.utc)
    if not isinstance(when, datetime.datetime):
        raise TypeError(f"a time is a datetime or seconds since the epoch, not {type(when).__name__}")
    if when.tzinfo is None:
        when = when.replace(tzinfo=datetime.timezone.utc)
    return when.astimezone(datetime.timezone.utc).isoformat().replace("+00:00", "Z")


def refuse(reason):
    """Return a sign-in provider's refusal, such as for a wrong password,
    with the reason the person is shown."""
    return {"refused": True, "reason": reason}


#: The results of checking a second step.
MFA_PASSED, MFA_PENDING, MFA_FAILED = "passed", "pending", "failed"


def _strict(raw, known, what):
    # A call's input, refusing what the method doesn't take, so a mistake is
    # reported rather than ignored.
    raw = raw or {}
    if not isinstance(raw, dict):
        raise Invalid(f"{what} can't be read: it isn't an object")
    unknown = sorted(set(raw) - set(known))
    if unknown:
        raise Invalid(f"{what} can't be read: it has {', '.join(unknown)}, which the method doesn't take")
    return raw


def _seconds(deadline):
    # A hook's deadline as the manifest has it, such as 1500ms or 2s.
    if not deadline:
        return _DEFAULT_DEADLINE
    if deadline.endswith("ms"):
        return int(deadline[:-2]) / 1000
    return float(deadline[:-1])


def _unbase64(value, what):
    if not value:
        return b""
    try:
        return base64.b64decode(value, validate=True)
    except (binascii.Error, TypeError, ValueError):
        raise Invalid(f"{what} isn't base64") from None


def _is_number(value):
    # JSON's true and false read as Python's bools, which are ints too.
    return isinstance(value, (int, float)) and not isinstance(value, bool)


def _is_address(value):
    try:
        ipaddress.ip_address(value)
    except ValueError:
        return False
    return True


class Addon:
    """An add-on: its manifest, and what it answers on its socket. Each
    registration adds itself to the manifest with the hook level it needs."""

    #: How long an observe hook may run, in seconds, a minute as in the other
    #: SDKs: its call's deadline is then, and the add-on stops waiting for
    #: it, so a hook stuck on a slow service never keeps it from stopping.
    observe_timeout = 60.0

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
        Deny to refuse it. Two validate hooks may not cover the same point:
        declare one and tell points apart by call.point."""
        return lambda fn: self._hook("validate", point, fn, **opts)

    def modify(self, point, **opts):
        """Register a modify hook: it changes the settings of call.changes in
        place, or adds changes and effects with call.add and call.add_effect."""
        return lambda fn: self._hook("modify", point, fn, **opts)

    def observe(self, point, priority=0):
        """Register an observe hook, which the add-on answers at once and runs
        in the background."""
        return lambda fn: self._hook("observe", point, fn, priority=priority)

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

        def records(settings, call):
            call = _strict(call, ("zone",), "the records call")
            return {"records": list(open_provider(settings).records(call.get("zone", "")))}

        def set_records(settings, call):
            call = _strict(call, ("zone", "set"), "the set-records call")
            open_provider(settings).set_records(call.get("zone", ""), call.get("set") or {})
            return {}

        self.provide("dns", "zones")(lambda s, _: {"zones": list(open_provider(s).zones())})
        self.provide("dns", "records")(records)
        self.provide("dns", "set-records")(set_records)

    def provide_sign_in(self, open_provider):
        """Provide auth-provider: open_provider(settings) returns a provider
        with check_password(username, password), for people who type them on
        the panel's own sign-in screen, or with begin(callback), returning
        where to send the browser and the state to keep, and
        complete(state, callback, query), for providers that sign people in
        on their own page. One that can have people sign in again, rather
        than let a session they still have there answer for them, has
        begin_fresh(callback) too, which the panel calls when someone
        confirms it's them there; complete then says when they signed in,
        with sign_in's signed_in_at. Checks answer sign_in(...) or
        refuse(reason); errors are for a provider that couldn't answer."""

        def opened(settings, method):
            p = open_provider(settings)
            if method is not None and not callable(getattr(p, method, None)):
                how = "signs in on its own page" if callable(getattr(p, "begin", None)) else "checks passwords"
                raise Invalid(f"the provider doesn't answer {method.replace('_', '-')}; it {how}")
            return p

        def describe(settings, _):
            p = opened(settings, None)
            if callable(getattr(p, "check_password", None)):
                return {"method": "password"}
            if callable(getattr(p, "begin", None)) and callable(getattr(p, "complete", None)):
                if callable(getattr(p, "begin_fresh", None)):
                    return {"method": "redirect", "fresh": True}
                return {"method": "redirect"}
            raise Invalid("the provider signs in neither with a password nor on its own page")

        def check_password(settings, call):
            call = _strict(call, ("username", "password"), "the check-password call")
            return opened(settings, "check_password").check_password(call.get("username", ""), call.get("password", ""))

        def begin(settings, call):
            call = _strict(call, ("callback", "fresh"), "the begin call")
            fresh = call.get("fresh", False)
            if not isinstance(fresh, bool):
                raise Invalid("the begin call can't be read: fresh isn't true or false")
            p = opened(settings, "begin")
            start = p.begin
            if fresh:
                start = getattr(p, "begin_fresh", None)
                if not callable(start):
                    raise Invalid("the provider can't ask people to sign in again")
            redirect, state = start(call.get("callback", ""))
            return {"redirect": redirect, "state": base64.b64encode(bytes(state or b"")).decode()}

        def complete(settings, call):
            call = _strict(call, ("state", "callback", "query"), "the complete call")
            state = _unbase64(call.get("state"), "the state")
            query = {k: list(v) for k, v in (call.get("query") or {}).items()}
            return opened(settings, "complete").complete(state, call.get("callback", ""), query)

        for method, fn in (("describe", describe), ("check-password", check_password), ("begin", begin),
                           ("complete", complete)):
            self.provide("auth-provider", method)(fn)

    def provide_second_step(self, open_step):
        """Provide mfa, a second step for signing in such as a push to a
        phone: open_step(settings) returns an object with challenge(user),
        returning {"prompt": ..., "input": whether the person types an
        answer, "state": bytes the panel keeps}, and verify(user, state,
        response), returning MFA_PASSED, MFA_PENDING while the person hasn't
        answered yet, or MFA_FAILED."""

        def challenge(settings, call):
            call = _strict(call, ("user",), "the challenge call")
            out = dict(open_step(settings).challenge(call.get("user") or {}))
            if isinstance(out.get("state"), (bytes, bytearray)):
                out["state"] = base64.b64encode(bytes(out["state"])).decode()
            return out

        def verify(settings, call):
            call = _strict(call, ("user", "state", "response"), "the verify call")
            state = _unbase64(call.get("state"), "the state")
            result = open_step(settings).verify(call.get("user") or {}, state, call.get("response", ""))
            if result not in (MFA_PASSED, MFA_PENDING, MFA_FAILED):
                raise Error(f"the second step answered {result!r}, which is neither passed, pending nor failed")
            return {"result": result}

        self.provide("mfa", "challenge")(challenge)
        self.provide("mfa", "verify")(verify)

    def provide_notifier(self, open_notifier):
        """Provide notifier, so people pick the add-on as a notification
        channel: open_notifier(settings) returns an object with
        send(message), where message has title, body and severity, and an ID
        that is the same on every attempt to deliver it."""

        def send(settings, message):
            if not isinstance(message, dict):
                raise Invalid("the message can't be read: it isn't an object")
            open_notifier(settings).send(message)
            return {}

        self.provide("notifier", "send")(send)

    def provide_ai(self, open_provider):
        """Provide ai: the assistant sends each round of a conversation to
        open_provider(settings), an object with chat(round). A round has the
        model, the system instructions, the messages so far, each with a
        role of user, assistant or tool, the tools the model may call and
        maxTokens; chat returns {"text", "toolCalls": [{"id", "name",
        "arguments"}], "usage": {"input", "output"}, "stop"}. The panel
        refuses an answer that calls a tool the round didn't offer or gives
        two calls one ID."""

        def chat(settings, round_):
            # A round may carry more than this SDK knows of, which the model
            # does without.
            if not isinstance(round_, dict):
                raise Invalid("the round can't be read: it isn't an object")
            if not isinstance(round_.get("model"), str):
                raise Invalid("the round can't be read: model isn't a string")
            messages = round_.get("messages")
            if not isinstance(messages, list) or not all(isinstance(m, dict) for m in messages):
                raise Invalid("the round can't be read: messages isn't a list of messages")
            if not _is_number(round_.get("maxTokens")):
                raise Invalid("the round can't be read: maxTokens isn't a number")
            answer = dict(open_provider(settings).chat(round_))
            if answer.get("toolCalls"):
                answer["toolCalls"] = [{**c, "arguments": c.get("arguments") or {}} for c in answer["toolCalls"]]
            return answer

        self.provide("ai", "chat")(chat)

    def provide_billing(self, open_billing):
        """Provide billing: the hosting module tells open_billing(settings),
        an object with notify(notice), what happens to the accounts it
        bills. A notice has its id, the hosting module's event, its time,
        the account, and the plan, reason, usage and period where they
        apply; one that fails comes again later with the same id."""

        def notify(settings, notice):
            # The hosting module may tell more than this SDK knows of.
            if not isinstance(notice, dict):
                raise Invalid("the notice can't be read: it isn't an object")
            for key in ("id", "event", "time"):
                if not isinstance(notice.get(key), str):
                    raise Invalid(f"the notice can't be read: {key} isn't a string")
            if not isinstance(notice.get("account"), dict):
                raise Invalid("the notice can't be read: account isn't an object")
            open_billing(settings).notify(notice)
            return {}

        self.provide("billing", "notify")(notify)

    def provide_failover_ips(self, open_account):
        """Provide failover-ip: open_account(settings) returns a hosting
        provider's account with list(), returning its movable addresses as
        {"address", "target", "id"}, each once, and route(address, server),
        which routes an address to a server by the provider's ID of it."""

        def route(settings, call):
            call = _strict(call, ("address", "server"), "the route call")
            address, server = call.get("address"), call.get("server")
            if not isinstance(address, str) or not _is_address(address) or not isinstance(server, str) or not server:
                raise Invalid("the route call needs an address and a server")
            open_account(settings).route(address, server)
            return {}

        self.provide("failover-ip", "list")(lambda s, _: {"addresses": list(open_account(s).list())})
        self.provide("failover-ip", "route")(route)

    def kind(self, decl, plan, apply):
        """Add a kind: plan(call) returns its plan, and apply(call) what
        applying it gave once the plan's steps ran."""
        self._kinds[decl["name"]] = (dict(decl), plan, apply)

    def route(self, method, path, summary):
        """Register an API route, served under /api/v1/addons/<id>/, where
        {name} stands for one part of the path; the handler gets the request
        and the parts by name. The summary describes it in the panel's API
        documentation."""

        def register(fn):
            self._routes.append(({"method": method.upper(), "path": path, "summary": summary}, fn))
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
            m["hooks"] = [dict(decl) for decl, _ in self._hooks]
        if self._provides:
            m["provides"] = sorted(set(m.get("provides", [])) | set(self._provides))
        levels = {decl["kind"] for decl, _ in self._hooks}
        if self._kinds:
            levels.add("system")
        if levels:
            perms = m.setdefault("permissions", {})
            perms["hooks"] = [lv for lv in _manifest.LEVELS if lv in levels or lv in perms.get("hooks", [])]
        if self._routes:
            m["routes"] = [dict(decl) for decl, _ in self._routes]
        if self._kinds:
            m["kinds"] = [decl for decl, _, _ in self._kinds.values()]
        out = {k: m[k] for k in _manifest._TOP if k in m}
        out.update({k: v for k, v in m.items() if k not in out})
        if isinstance(out.get("permissions"), dict):
            p = out["permissions"]
            out["permissions"] = {k: p[k] for k in _manifest._PERMISSIONS if k in p} | {k: v for k, v in p.items() if k not in _manifest._PERMISSIONS}
        return out

    def manifest_yaml(self):
        """Return the manifest as addon.yaml."""
        return _yaml.dump(self.manifest())

    def validate_manifest(self):
        """Return the problems the panel would find with the manifest when it
        installs the add-on, which it would refuse it for."""
        return _manifest.validate(self.manifest())

    def wait(self):
        """Wait for observe hooks still at work, each until its deadline: one
        still at work then is left to its thread, which ends with the
        program."""
        while True:
            with self._lock:
                running, self._threads = self._threads, []
            if not running:
                return
            for thread, call, limit in running:
                thread.join(call.time_left())
                if thread.is_alive():
                    log.warning("an observe hook at %s ran for %g s, as long as observe hooks may, so the add-on stopped waiting for it",
                                call.point, limit)

    # Answering calls.

    def _answer_hook(self, point, body):
        if not isinstance(body, dict):
            raise _BadCall("The hook call isn't what the add-on protocol says: it isn't an object.")
        kind = body.get("kind", "")
        point = body.get("point") or point
        body["point"] = point
        if kind == "system":
            hooks = [(d, fn) for d, fn in self._hooks if d["kind"] == kind and d["point"] == point]
            if not isinstance(body.get("config"), dict):
                hooks = []
        else:
            hooks = [(d, fn) for d, fn in self._hooks if d["kind"] == kind and match_point(d["point"], point)]
        if not hooks:
            return 404, problem(404, "addon.no_hook", f"The add-on has no {kind} hook at {point}.")
        if len(hooks) > 1:
            covering = " and ".join(d["point"] for d, _ in hooks)
            return 500, problem(500, "addon.overlapping_hooks",
                                f"The add-on's {kind} hooks on {covering} all cover {point}, so the panel calls it once for each.")
        decl, fn = hooks[0]
        cs = body.get("changeSet")
        if cs is not None and not isinstance(cs, dict):
            raise _BadCall("The hook call isn't what the add-on protocol says: its change set isn't an object.")
        if kind == "validate" and cs is not None and "change" in body:
            index = body["change"]
            if not isinstance(index, int) or not 0 <= index < len(cs.get("changes") or []):
                raise _BadCall("The call names a change the change set doesn't have.")
        limit = self.observe_timeout if kind == "observe" else _seconds(decl.get("deadline"))
        call = Call(body, deadline=time.monotonic() + limit)
        if kind == "observe":
            thread = threading.Thread(target=self._observe, args=(fn, call), daemon=True)
            with self._lock:
                # Started here, so that a thread at work is never taken for
                # one that is done.
                self._threads = [running for running in self._threads if running[0].is_alive()]
                thread.start()
                self._threads.append((thread, call, limit))
            return 200, {}
        if kind == "validate":
            try:
                fn(call)
            except Deny as d:
                return 200, {"deny": True, "reason": d.reason}
            return 200, {}
        if kind == "modify" and cs is None:
            return 200, {}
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
            detail = f"The add-on doesn't provide {capability}."
            if capability in self._provides:
                detail = f"{capability} has no method {method} here."
            return 404, problem(404, "addon.no_method", detail)
        _check_call(body, (("input", dict),))
        call = body.get("input") or {}
        _check_call(call, (("settings", dict),), "input")
        # What a method takes is its capability's to say, which the protocol
        # leaves open, so it gets any JSON; the typed helpers check theirs.
        given = call.get("input")
        out = fn(call.get("settings") or {}, {} if given is None else given)
        return 200, out if out is not None else {}

    def _answer_kind(self, kind, stage, body):
        entry = self._kinds.get(kind)
        if entry is None or stage not in ("plan", "apply"):
            return 404, problem(404, "addon.no_kind", f"The add-on doesn't add {kind}.")
        _check_call(body, (("resource", dict), ("action", dict), ("dir", str), ("results", list)))
        if stage == "plan":
            plan = entry[1](body) or {}
            problems = check_steps(body.get("dir", ""), plan.get("steps") or [])
            if problems:
                raise Error("the plan has a step the panel refuses: " + "; ".join(problems))
            return 200, plan
        return 200, entry[2](body) or {}

    def _find_route(self, method, path):
        """Return the handler of a route and the parts of its path by name, or
        None and whether a route takes the path with another method."""
        other = False
        for decl, fn in self._routes:
            params = _match_route(decl["path"], path)
            if params is None:
                continue
            if decl["method"] != method:
                other = True
                continue
            return fn, params
        return None, other

    def handler(self):
        """Return the request handler class that serves the add-on."""
        addon = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, fmt, *args):
                log.debug(fmt, *args)

            def parse_request(self):
                self._body, self._body_failed = None, False
                return super().parse_request()

            def _send(self, status, body, content_type="application/json"):
                raw = body if isinstance(body, bytes) else json.dumps(body).encode()
                if status >= 400 and content_type == "application/json":
                    content_type = "application/problem+json"
                # A body the handler didn't read must be read past first, or
                # it would be taken for the next request on the connection.
                self._discard_body()
                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(raw)))
                if self.close_connection:
                    self.send_header("Connection", "close")
                self.end_headers()
                self.wfile.write(raw)

            def body(self):
                """Return the request's body, as long as it is or in chunks, at
                most MAX_CALL bytes."""
                if self._body is None:
                    if self._body_failed:
                        raise _BadCall("The request's body couldn't be read.")
                    try:
                        self._body = read_body(self.rfile, self.headers)
                    except Error:
                        # What is left of the body can't be told from the
                        # next request.
                        self._body_failed, self.close_connection = True, True
                        raise
                return self._body

            def _discard_body(self):
                if self._body is None and not self._body_failed:
                    try:
                        self.body()
                    except Error:
                        self.close_connection = True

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
                        return self._send(*addon._answer_hook(urllib.parse.unquote(parts[1]), self.call()))
                    if self.command == "POST" and len(parts) == 3 and parts[0] == "provide":
                        return self._send(*addon._answer_provide(parts[1], parts[2], self.call()))
                    if self.command == "POST" and len(parts) == 3 and parts[0] == "kinds":
                        return self._send(*addon._answer_kind(parts[1], parts[2], self.call()))
                    rest = "/" + "/".join(parts[1:])
                    if parts[0] == "routes":
                        fn, params = addon._find_route(self.command, rest)
                        if fn is None and params:
                            return self._send(405, problem(405, "addon.method_not_allowed", f"The route doesn't take {self.command}."))
                        if fn is None:
                            return self._send(404, problem(404, "addon.not_found", f"The add-on has no route {rest}."))
                        return self._reply(fn(Request(self, url, rest), **params))
                    if self.command == "GET" and parts[0] == "ui":
                        if addon._screens is None:
                            return self._send(404, problem(404, "addon.not_found", "The add-on has no screens."))
                        return self._reply(addon._screens(Request(self, url, rest), "/".join(parts[1:])))
                    return self._send(404, problem(404, "addon.not_found", f"The add-on serves nothing at {url.path}."))
                except Error as e:
                    status = e.status if e.status >= 400 else 500
                    log.warning("answering %s %s: %s", self.command, url.path, e.detail)
                    return self._send(status, problem(status, e.code or "addon.failed", e.detail))
                except Deny as d:
                    return self._send(422, problem(422, "addon.denied", d.reason))
                except Exception as e:
                    log.exception("answering %s %s", self.command, url.path)
                    return self._send(500, problem(500, "addon.failed", str(e)))

            def call(self):
                """Return a protocol call's body, decoded from JSON."""
                raw = self.body()
                try:
                    return json.loads(raw or b"{}")
                except ValueError as e:
                    raise _BadCall(f"The call isn't what the add-on protocol says: {e}") from None

            def json(self):
                """Return a route request's body, decoded from JSON."""
                raw = self.body()
                try:
                    return json.loads(raw) if raw else None
                except ValueError as e:
                    raise Error(f"The request's body isn't JSON: {e}", "addon.bad_request", 400) from None

            def _reply(self, out):
                if isinstance(out, tuple):
                    status, body, *rest = out
                    if rest:
                        ctype = rest[0]
                    elif isinstance(body, (bytes, str)):
                        ctype = "text/plain; charset=utf-8"
                    else:
                        ctype = "application/json"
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
            # The server made a socket of its own, which the one systemd
            # passed replaces.
            server.socket.close()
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
            raise SystemExit("the manifest can't be used:\n- " + "\n- ".join(problems))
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


def read_body(rfile, headers, limit=MAX_CALL):
    """Read a request's body from rfile, sent whole with its length or in
    chunks, as Go's HTTP client sends a body it can't tell the length of,
    refusing one longer than limit."""
    coding = headers.get("Transfer-Encoding")
    if coding is not None:
        if [c.strip().lower() for c in coding.split(",") if c.strip()] != ["chunked"]:
            raise Error(f"The add-on takes bodies sent whole or in chunks, not {coding}.", "addon.bad_call", 501)
        return _read_chunks(rfile, limit)
    length = headers.get("Content-Length")
    if length is None:
        return b""
    if not re.fullmatch(r"[0-9]+", length.strip()):
        raise _BadCall(f"The request's length, {length}, isn't a number.")
    n = int(length)
    if n > limit:
        raise Error(f"The request is larger than {limit} bytes.", "addon.too_large", 413)
    data = rfile.read(n)
    if len(data) < n:
        raise _BadCall("The request ended before its body did.")
    return data


def _read_chunks(rfile, limit):
    out = bytearray()
    while True:
        line = rfile.readline(1026)
        if not line.endswith(b"\n"):
            raise _BadCall("A chunk's size is cut off.")
        size = line.split(b";", 1)[0].strip()
        if not re.fullmatch(rb"[0-9A-Fa-f]{1,16}", size):
            raise _BadCall("A chunk's size isn't a hexadecimal number.")
        n = int(size, 16)
        if n == 0:
            # Trailers, which the add-on has no use for, end with an empty
            # line.
            while True:
                trailer = rfile.readline(8194)
                if trailer in (b"\r\n", b"\n"):
                    return bytes(out)
                if not trailer.endswith(b"\n"):
                    raise _BadCall("The chunks' trailer is cut off.")
        if len(out) + n > limit:
            raise Error(f"The request is larger than {limit} bytes.", "addon.too_large", 413)
        chunk = rfile.read(n)
        if len(chunk) < n:
            raise _BadCall("The request ended within a chunk.")
        out += chunk
        if rfile.readline(3) not in (b"\r\n", b"\n"):
            raise _BadCall("A chunk is longer than its size says.")


def _match_route(pattern, path):
    # The parts of path by name when it is one pattern covers, where {name}
    # stands for one part.
    want, got = pattern.strip("/").split("/"), path.strip("/").split("/")
    if len(want) != len(got):
        return None
    params = {}
    for w, g in zip(want, got):
        if w.startswith("{") and w.endswith("}") and g:
            params[w[1:-1]] = urllib.parse.unquote(g)
        elif w != g:
            return None
    return params


class Request:
    """A request for a route or a screen, with who asks: actor is the
    dictionary the panel sends, and its permissions, when an API token was
    narrowed to some, are what the add-on holds the token to."""

    def __init__(self, handler, url, path):
        self.method = handler.command
        self.path = path
        self.query = urllib.parse.parse_qs(url.query)
        self.headers = handler.headers
        self._handler = handler
        actor = handler.headers.get("Racksail-Actor")
        try:
            self.actor = json.loads(actor) if actor else None
        except ValueError:
            self.actor = None
        if not isinstance(self.actor, dict) or not self.actor.get("type"):
            self.actor = None
        self.request_id = handler.headers.get("Racksail-Request-Id", "")
        self.frame_base = handler.headers.get("Racksail-Frame-Base", "")
        self.nonce = handler.headers.get("Racksail-Nonce", "")

    def body(self):
        """Return the request's body."""
        return self._handler.body()

    def json(self):
        """Return the request's body decoded from JSON, or None when it has
        none."""
        return self._handler.json()


def decode_settings(settings, known):
    """Return a provider's settings, refusing settings it doesn't know, so a
    misspelt one is reported to the admin rather than ignored."""
    unknown = sorted(set(settings) - set(known))
    if unknown:
        raise Invalid("the settings have " + ", ".join(unknown) + ", which the add-on doesn't know")
    return {k: settings.get(k) for k in known}
