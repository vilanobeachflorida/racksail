"""Calls the panel's API as the add-on, over the panel's socket, with the
token the panel gave it, which its permissions limit."""

import http.client
import json
import os
import socket
import urllib.parse

ENV_PANEL_SOCKET = "RACKSAIL_PANEL_SOCKET"
ENV_CREDENTIALS = "CREDENTIALS_DIRECTORY"


class NoPanel(Exception):
    """The environment names no panel socket, as when the add-on runs by
    hand."""


class APIError(Exception):
    """An error the panel's API answered with, as a problem."""

    def __init__(self, status, problem):
        self.status = status
        self.problem = problem
        self.code = problem.get("code", "")
        super().__init__(problem.get("detail") or problem.get("title") or f"the panel answered {status}")


class _UnixConnection(http.client.HTTPConnection):
    def __init__(self, path, timeout=30):
        super().__init__("panel", timeout=timeout)
        self._path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self._path)


class Panel:
    """A client of the panel's API, as the add-on."""

    def __init__(self, socket_path, token):
        self.socket_path = socket_path
        self.token = token
        self._paths = {}

    @classmethod
    def connect(cls):
        """Return a client from what systemd hands the add-on."""
        path = os.environ.get(ENV_PANEL_SOCKET, "")
        if not path:
            raise NoPanel(f"the environment names no panel socket; systemd sets {ENV_PANEL_SOCKET} for add-ons it starts")
        creds = os.environ.get(ENV_CREDENTIALS, "")
        with open(os.path.join(creds, "token"), encoding="utf-8") as f:
            return cls(path, f.read().strip())

    def do(self, method, path, body=None, headers=None):
        """Call the API and return what it answered, decoded from JSON."""
        conn = _UnixConnection(self.socket_path)
        try:
            hdrs = {"Authorization": "Bearer " + self.token, "Accept": "application/json"}
            data = None
            if body is not None:
                data = json.dumps(body).encode()
                hdrs["Content-Type"] = "application/json"
            hdrs.update(headers or {})
            conn.request(method, path, body=data, headers=hdrs)
            resp = conn.getresponse()
            raw = resp.read()
            out = json.loads(raw) if raw else None
            if resp.status >= 400:
                raise APIError(resp.status, out if isinstance(out, dict) else {})
            return out
        finally:
            conn.close()

    def _kind_path(self, kind):
        if kind not in self._paths:
            self._paths[kind] = self.do("GET", "/api/v1/kinds/" + urllib.parse.quote(kind))["path"]
        return self._paths[kind]

    @staticmethod
    def _change(path, dry_run, idempotency_key):
        if dry_run:
            path += ("&" if "?" in path else "?") + "dryRun=true"
        return path, {"Idempotency-Key": idempotency_key} if idempotency_key else {}

    def list(self, kind, cursor="", limit=0, **filters):
        """Return a page of a kind's resources, {"items": [...], "next": ...}."""
        query = {k: v for k, v in filters.items() if v}
        if cursor:
            query["cursor"] = cursor
        if limit:
            query["limit"] = str(limit)
        path = self._kind_path(kind)
        if query:
            path += "?" + urllib.parse.urlencode(query)
        return self.do("GET", path)

    def all(self, kind, **filters):
        """Return every resource of a kind, page after page."""
        items, cursor = [], ""
        while True:
            page = self.list(kind, cursor=cursor, **filters)
            items.extend(page.get("items") or [])
            cursor = page.get("next") or ""
            if not cursor:
                return items

    def get(self, kind, id):
        """Return one resource of a kind."""
        return self.do("GET", self._kind_path(kind) + "/" + urllib.parse.quote(id))

    def create(self, kind, spec, labels=None, secrets=None, id="", dry_run=False, idempotency_key=""):
        """Create a resource and return the change set."""
        body = {"spec": spec}
        for key, value in (("labels", labels), ("secrets", secrets), ("id", id)):
            if value:
                body[key] = value
        path, headers = self._change(self._kind_path(kind), dry_run, idempotency_key)
        return self.do("POST", path, body, headers)

    def update(self, kind, id, spec=None, labels=None, revision=0, secrets=None, dry_run=False, idempotency_key=""):
        """Change a resource and return the change set."""
        body = {k: v for k, v in (("spec", spec), ("labels", labels), ("revision", revision), ("secrets", secrets)) if v}
        path, headers = self._change(self._kind_path(kind) + "/" + urllib.parse.quote(id), dry_run, idempotency_key)
        return self.do("PUT", path, body, headers)

    def delete(self, kind, id, dry_run=False, idempotency_key=""):
        """Delete a resource and return the change set."""
        path, headers = self._change(self._kind_path(kind) + "/" + urllib.parse.quote(id), dry_run, idempotency_key)
        return self.do("DELETE", path, None, headers)

    def action(self, kind, id, action, input=None, dry_run=False, idempotency_key=""):
        """Run an action of a resource and return the change set."""
        base = self._kind_path(kind) + "/" + urllib.parse.quote(id) + "/actions/" + urllib.parse.quote(action)
        path, headers = self._change(base, dry_run, idempotency_key)
        return self.do("POST", path, input or {}, headers)

    def secret(self, ref):
        """Return a secret of a resource the add-on may read, when it was
        allowed to read secrets."""
        return self.do("GET", "/secrets/" + "/".join(urllib.parse.quote(p) for p in ref.split("/")))["value"]
