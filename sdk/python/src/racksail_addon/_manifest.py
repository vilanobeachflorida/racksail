"""Checks a manifest as the panel does when it installs an add-on, so a
mistake shows up in the add-on's own tests, and matches hook points as the
panel does."""

import json
import re

API_VERSIONS = ("v1",)

LEVELS = ("observe", "validate", "modify", "system")

#: The names manifests use under provides.
CAPABILITIES = ("dns", "registrar", "backup-target", "notifier", "ai", "billing", "importer", "failover-ip",
                "auth-provider", "mfa")

_ID = re.compile(r"[a-z0-9][a-z0-9-]{1,62}")
_VERSION = re.compile(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?")
_API_VERSION = re.compile(r"v[0-9]+")
_POINT = re.compile(r"[a-z][a-z0-9-]*(\.[a-z0-9*][a-z0-9_*-]*)+")
_DEADLINE = re.compile(r"([1-9][0-9]{0,3}ms|([1-9]|10)s)")
_ROUTE = re.compile(r"/[A-Za-z0-9/{}._-]*")
_KIND_NAME = re.compile(r"[a-z][a-z0-9]*\.[a-z][a-z0-9_]*")
_PREFIX = re.compile(r"[a-z]{1,16}")
_PLURAL = re.compile(r"[a-z][a-z0-9-]*")
_ACTION = re.compile(r"[a-z][a-z0-9_]*")
_CPU = re.compile(r"[0-9]{1,3}%")

# The names the panel keeps for itself, which no add-on's kinds may take.
_RESERVED = {
    "core", "settings", "jobs", "changes", "events", "search", "resources", "addons", "users", "accounts", "roles",
    "audit", "health", "version", "operations", "kinds", "changesets", "stream", "metrics", "inbox",
    "notifications", "catalog", "hooks", "rules", "modules", "auth", "me", "session", "themes",
}

# What addon.schema.json allows at each level; it refuses anything else.
_TOP = ("format", "id", "name", "version", "license", "source", "author", "description", "apiVersions", "hooks",
        "provides", "permissions", "ui", "routes", "kinds")
_HOOK = ("point", "kind", "priority", "deadline", "failureMode", "security")
_PERMISSIONS = ("hooks", "read", "write", "secrets", "network", "resources", "override")
_SCOPE = ("kind", "fields", "labels", "delete", "actions")
_RESOURCES = ("cpu", "memoryMB")
_UI = ("type", "label", "icon", "kind", "path")
_ROUTE_KEYS = ("method", "path", "summary")
_KIND = ("name", "prefix", "scope", "title", "plural", "description", "schema", "status", "secrets", "actions")
_SECRET_PATH = re.compile(r"[a-z][a-zA-Z0-9]*(\.[a-z][a-zA-Z0-9]*)*")
_ACTION_KEYS = ("name", "title", "summary", "description", "risk", "destructive", "reversible", "input")
_UI_TYPES = ("nav", "tab", "card", "command", "settings", "column")
_METHODS = ("GET", "POST", "PUT", "PATCH", "DELETE")


def _q(v):
    return json.dumps(v, ensure_ascii=False)


def _segment(pattern):
    # A segment of a point, where * stands for any part of it.
    return re.compile("".join("[^.]*" if c == "*" else re.escape(c) for c in pattern))


def match_point(declared, point):
    """Report whether a point, as a call names it, is one a declared point
    covers: segment by segment, where * stands for any part of a segment, so
    web.site.*.validate covers web.site.deploy.validate."""
    ds, ps = declared.split("."), point.split(".")
    return len(ds) == len(ps) and all(_segment(d).fullmatch(p) for d, p in zip(ds, ps))


def _segments_meet(a, b):
    # Whether some segment matches both a and b, where * stands for any run
    # of characters: a walk over both patterns at once.
    seen, pending = set(), [(0, 0)]
    while pending:
        i, j = pending.pop()
        if (i, j) in seen:
            continue
        seen.add((i, j))
        if i == len(a) and j == len(b):
            return True
        if i < len(a) and a[i] == "*":
            pending.append((i + 1, j))
            if j < len(b):
                pending.append((i, j + 1))
        if j < len(b) and b[j] == "*":
            pending.append((i, j + 1))
            if i < len(a):
                pending.append((i + 1, j))
        if i < len(a) and j < len(b) and a[i] != "*" and b[j] != "*" and a[i] == b[j]:
            pending.append((i + 1, j + 1))
    return False


def overlap(a, b):
    """Report whether two declared points cover a point in common."""
    xs, ys = a.split("."), b.split(".")
    return len(xs) == len(ys) and all(_segments_meet(x, y) for x, y in zip(xs, ys))


def _strings(v):
    return isinstance(v, list) and all(isinstance(x, str) for x in v)


def validate(m):
    """Return the problems the panel would find with the manifest m: the
    fields addon.schema.json requires and their shapes, hooks with the
    permission for their level and no two of a kind covering one point, a
    hook API version this SDK speaks, and kinds, routes and entries the panel
    can place."""
    problems = []
    bad = problems.append
    if not isinstance(m, dict):
        return ["the manifest isn't a mapping"]
    for k in m:
        if k not in _TOP:
            bad(f"the manifest has {k}, which addon.schema.json doesn't know")
    if m.get("format") != 1:
        bad(f"format is {_q(m.get('format'))}; it must be 1")
    if not isinstance(m.get("id"), str) or not _ID.fullmatch(m["id"]):
        bad(f"id {_q(m.get('id', ''))} must be 2 to 63 lowercase letters, digits and hyphens")
    name = m.get("name")
    if not isinstance(name, str) or not 0 < len(name) <= 80:
        bad("name must be 1 to 80 characters")
    if not isinstance(m.get("version"), str) or not _VERSION.fullmatch(m["version"]):
        bad(f"version {_q(m.get('version', ''))} isn't a semantic version such as 1.0.0")
    for key in ("license", "author", "description"):
        if not isinstance(m.get(key), str) or not m[key].strip():
            bad(f"{key} is empty")
    source = m.get("source")
    if not isinstance(source, str) or not source.startswith(("https://", "http://")):
        bad(f"source {_q(source or '')} must be the URL of the add-on's source")
    versions = m.get("apiVersions")
    if not _strings(versions):
        versions = []
        bad("apiVersions must be a list of versions such as v1")
    for v in versions:
        if not _API_VERSION.fullmatch(v):
            bad(f"apiVersions has {_q(v)}, which isn't a version such as v1")
    if len(set(versions)) != len(versions):
        bad("apiVersions names a version twice")
    if not set(versions) & set(API_VERSIONS):
        bad(f"apiVersions {_q(versions)} names no hook API version this SDK speaks ({', '.join(API_VERSIONS)})")
    perms = m.get("permissions")
    if not isinstance(perms, dict):
        bad("the manifest needs permissions, even an empty mapping")
        perms = {}
    problems += _permission_problems(perms)
    granted = perms.get("hooks") if _strings(perms.get("hooks")) else []
    hooks = m.get("hooks", [])
    if not isinstance(hooks, list):
        bad("hooks must be a list")
        hooks = []
    for h in hooks:
        problems += _hook_problems(h, granted)
    problems += _overlap_problems([h for h in hooks if isinstance(h, dict)])
    provides = m.get("provides", [])
    if not _strings(provides):
        bad("provides must be a list of capabilities")
        provides = []
    for c in provides:
        if c not in CAPABILITIES:
            bad(f"provides has {_q(c)}, which isn't one of {', '.join(CAPABILITIES)}")
    if len(set(provides)) != len(provides):
        bad("provides names a capability twice")
    routes = m.get("routes", [])
    if not isinstance(routes, list):
        bad("routes must be a list")
        routes = []
    for r in routes:
        problems += _route_problems(r)
    ui = m.get("ui", [])
    if not isinstance(ui, list):
        bad("ui must be a list")
        ui = []
    for e in ui:
        problems += _ui_problems(e, [r for r in routes if isinstance(r, dict)])
    kinds = m.get("kinds", [])
    if not isinstance(kinds, list):
        bad("kinds must be a list")
        kinds = []
    problems += _kind_problems(kinds, granted, perms.get("secrets") is True)
    return problems


def _schema_property(schema, path):
    """Return the schema of the property at a dotted path of a JSON Schema,
    through the properties of objects, or None, as the panel finds a kind's
    secret fields."""
    at = schema
    for name in path.split("."):
        props = at.get("properties") if isinstance(at, dict) else None
        if not isinstance(props, dict):
            return None
        at = props.get(name)
    return at if isinstance(at, dict) else None


def _unknown(where, d, known):
    return [f"{where} has {k}, which addon.schema.json doesn't know" for k in d if k not in known]


def _permission_problems(perms):
    problems = _unknown("permissions", perms, _PERMISSIONS)
    bad = problems.append
    levels = perms.get("hooks", [])
    if not _strings(levels):
        bad("permissions.hooks must be a list of hook levels")
        levels = []
    for lv in levels:
        if lv not in LEVELS:
            bad(f"permissions.hooks has {_q(lv)}, which isn't observe, validate, modify or system")
    if len(set(levels)) != len(levels):
        bad("permissions.hooks names a level twice")
    for which in ("read", "write"):
        scopes = perms.get(which, [])
        if not isinstance(scopes, list):
            bad(f"permissions.{which} must be a list of data scopes")
            continue
        for s in scopes:
            if not isinstance(s, dict):
                bad(f"permissions.{which} holds something that isn't a data scope")
                continue
            kind = s.get("kind")
            problems += _unknown(f"the scope of {kind}", s, _SCOPE)
            if not isinstance(kind, str) or not kind.strip():
                bad("a data scope names no kind")
            if "fields" in s and not _strings(s["fields"]):
                bad(f"the scope of {kind} has fields that aren't a list of field names")
            for flag in ("labels", "delete"):
                if flag in s and not isinstance(s[flag], bool):
                    bad(f"the scope of {kind} has {flag} {_q(s[flag])}; it must be true or false")
            actions = s.get("actions", [])
            if not _strings(actions):
                bad(f"the scope of {kind} has actions that aren't a list of action names")
                actions = []
            for a in actions:
                if not _ACTION.fullmatch(a):
                    bad(f"the scope of {kind} names the action {_q(a)}, which isn't an action's name")
            if which == "read" and (s.get("delete") or actions):
                bad(f"reading {kind} can't delete or run actions; that takes permissions.write")
    for flag in ("secrets", "override"):
        if flag in perms and not isinstance(perms[flag], bool):
            bad(f"permissions.{flag} must be true or false")
    if "network" in perms and not _strings(perms["network"]):
        bad("permissions.network must be a list of hosts, addresses or networks")
    res = perms.get("resources")
    if res is not None:
        if not isinstance(res, dict):
            bad("permissions.resources must be a mapping")
        else:
            problems += _unknown("permissions.resources", res, _RESOURCES)
            cpu = res.get("cpu", "")
            if cpu != "" and (not isinstance(cpu, str) or not _CPU.fullmatch(cpu)):
                bad(f"permissions.resources.cpu {_q(cpu)} must be a percentage such as 10%")
            mem = res.get("memoryMB", 0)
            if not isinstance(mem, int) or isinstance(mem, bool) or (mem != 0 and mem < 16):
                bad("permissions.resources.memoryMB must be at least 16")
    return problems


def _hook_problems(h, granted):
    if not isinstance(h, dict):
        return ["hooks holds something that isn't a hook"]
    point, kind = h.get("point", ""), h.get("kind", "")
    problems = _unknown(f"the hook on {point}", h, _HOOK)
    bad = problems.append
    if not isinstance(point, str) or not _POINT.fullmatch(point):
        bad(f"hook point {_q(point)} isn't a point's name")
    elif kind not in LEVELS:
        bad(f"the hook on {point} has kind {_q(kind)}, which isn't observe, validate, modify or system")
    elif kind not in granted:
        bad(f"the {kind} hook on {point} needs {kind} under permissions.hooks")
    if "priority" in h and (not isinstance(h["priority"], int) or isinstance(h["priority"], bool)):
        bad(f"the hook on {point} has priority {_q(h['priority'])}; it must be a whole number")
    deadline = h.get("deadline", "")
    if deadline != "" and (not isinstance(deadline, str) or not _DEADLINE.fullmatch(deadline)):
        bad(f"the hook on {point} has deadline {_q(deadline)}; it must be like 500ms or 5s, ten seconds at most")
    failure = h.get("failureMode", "")
    if failure not in ("", "allow", "block"):
        bad(f"the hook on {point} has failure mode {_q(failure)}; it must be block or allow")
    if "security" in h and not isinstance(h["security"], bool):
        bad(f"the hook on {point} has security {_q(h['security'])}; it must be true or false")
    if kind == "system" and isinstance(point, str) and "*" in point:
        bad(f"the system hook on {point} names a pattern; system hooks name one service's configuration")
    return problems


def _overlap_problems(hooks):
    # The panel calls an add-on once for each of its hooks that covers a
    # point, and the call doesn't say which hook it is for, so two hooks of
    # one kind covering the same point would each be answered twice.
    problems = []
    for i, a in enumerate(hooks):
        for b in hooks[i + 1:]:
            pa, pb = a.get("point"), b.get("point")
            if a.get("kind") != b.get("kind") or not isinstance(pa, str) or not isinstance(pb, str):
                continue
            if overlap(pa, pb):
                where = f"on {pa}" if pa == pb else f"on {pa} and {pb}"
                problems.append(
                    f"the {a.get('kind')} hooks {where} cover the same points; the panel calls the add-on once for each "
                    "hook and the call doesn't say which, so declare one hook there and tell the points apart by the "
                    "call's point")
    return problems


def _route_problems(r):
    if not isinstance(r, dict):
        return ["routes holds something that isn't a route"]
    method, path, summary = r.get("method", ""), r.get("path", ""), r.get("summary", "")
    problems = _unknown(f"the route {method} {path}", r, _ROUTE_KEYS)
    bad = problems.append
    if method not in _METHODS:
        bad(f"the route {method} {path} has a method the panel doesn't pass on")
    elif not isinstance(path, str) or not _ROUTE.fullmatch(path):
        bad(f"the route path {_q(path)} must start with / and hold letters, digits, {{, }}, ., _ and -")
    elif not isinstance(summary, str) or not summary.strip():
        bad(f"the route {method} {path} has no summary")
    if isinstance(path, str):
        first = path.strip("/").split("/")[0]
        if first in ("ui", "frames"):
            bad(f"the route {method} {path} is under /{first}/, where the panel serves the add-on's screens")
    return problems


def _ui_problems(e, routes):
    if not isinstance(e, dict):
        return ["ui holds something that isn't an entry"]
    kind, label = e.get("type", ""), e.get("label", "")
    problems = _unknown(f"the entry {_q(label)}", e, _UI)
    bad = problems.append
    if kind not in _UI_TYPES:
        bad(f"the entry {_q(label)} has type {_q(kind)}, which isn't nav, tab, card, command, settings or column")
    if not isinstance(label, str) or not label.strip():
        bad(f"an entry of type {kind} has no label")
    if kind in ("tab", "column") and not str(e.get("kind", "")).strip():
        bad(f"the {kind} {_q(label)} needs the kind whose screens it goes on")
    if kind == "column":
        path = str(e.get("path", "")).strip("/")
        if not path or not any(r.get("method") == "GET" and str(r.get("path", "")).strip("/") == path for r in routes):
            bad(f"the column {_q(label)} needs the path of one of the add-on's GET routes, which answers its values")
    return problems


def _kind_problems(kinds, granted, reads_secrets):
    if not kinds:
        return []
    problems = []
    bad = problems.append
    if "system" not in granted:
        bad("adding kinds takes system under permissions.hooks")
    first = kinds[0].get("name", "") if isinstance(kinds[0], dict) else ""
    ns = str(first).split(".")[0]
    seen = set()
    for k in kinds:
        if not isinstance(k, dict):
            bad("kinds holds something that isn't a kind")
            continue
        name = k.get("name", "")
        problems += _unknown(f"the kind {name}", k, _KIND)
        kns = str(name).split(".")[0]
        if not isinstance(name, str) or not _KIND_NAME.fullmatch(name):
            bad(f"the kind {_q(name)} isn't named <namespace>.<name> in lowercase")
        elif kns != ns:
            bad(f"the kinds {first} and {name} don't share the part of their names before the dot")
        elif kns in _RESERVED:
            bad(f"the kind {name} is in {kns}, which the panel keeps for itself")
        prefix, plural = k.get("prefix", ""), k.get("plural", "")
        if not isinstance(prefix, str) or not _PREFIX.fullmatch(prefix):
            bad(f"the kind {name} has prefix {_q(prefix)}; it must be up to 16 lowercase letters")
        if not isinstance(plural, str) or not _PLURAL.fullmatch(plural):
            bad(f"the kind {name} has plural {_q(plural)}; it must be lowercase words joined by hyphens")
        if k.get("scope") not in ("server", "reseller", "account"):
            bad(f"the kind {name} has scope {_q(k.get('scope', ''))}; it must be server, reseller or account")
        if not str(k.get("title", "")).strip() or not str(k.get("description", "")).strip():
            bad(f"the kind {name} needs a title and a description")
        if not isinstance(k.get("schema"), dict):
            bad(f"the kind {name} has no schema")
        if "status" in k and not isinstance(k["status"], dict):
            bad(f"the kind {name} has a status that isn't a JSON Schema")
        for key in (f"name:{name}", f"prefix:{prefix}", f"plural:{plural}"):
            if key in seen:
                bad(f"the kind {name} has a name, prefix or plural another of the add-on's kinds has")
            seen.add(key)
        secrets = k.get("secrets", [])
        if not _strings(secrets):
            bad(f"the secrets of {name} must be a list of fields")
            secrets = []
        if secrets and not reads_secrets:
            bad(f"the kind {name} keeps secrets, which the add-on reads with secrets under permissions")
        listed = set()
        for path in secrets:
            prop = _schema_property(k.get("schema"), path)
            if len(path) > 48 or not _SECRET_PATH.fullmatch(path):
                bad(f"the secret field {_q(path)} of {name} must be camelCase names joined by dots, at most 48 characters")
            elif path in listed:
                bad(f"the kind {name} names the secret field {path} twice")
            elif prop is None:
                bad(f"the secret field {path} isn't a property of the schema of {name}")
            elif prop.get("type") != "string":
                bad(f"the secret field {path} of {name} must have type string, as its value is kept as text")
            listed.add(path)
        actions = k.get("actions", [])
        if not isinstance(actions, list):
            bad(f"the actions of {name} must be a list")
            continue
        for a in actions:
            if not isinstance(a, dict):
                bad(f"the actions of {name} hold something that isn't an action")
                continue
            problems += _unknown(f"the action {a.get('name', '')} of {name}", a, _ACTION_KEYS)
            if not isinstance(a.get("name"), str) or not _ACTION.fullmatch(a["name"]) or not str(a.get("summary", "")).strip():
                bad(f"the action {_q(a.get('name', ''))} of {name} needs a lowercase name and a summary")
            if a.get("risk") not in ("low", "medium", "high", "critical"):
                bad(f"the action {a.get('name', '')} of {name} needs a risk of low, medium, high or critical")
    return problems
