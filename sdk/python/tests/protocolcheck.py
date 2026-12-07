"""Holds what the fake panel sends an add-on, and what the add-on answers,
to spec/addon-protocol.json, as JSON Schema reads the keywords the
document uses."""

import datetime
import http.server
import ipaddress
import json
import os
import pathlib
import re
import socketserver
import threading
import urllib.parse

from racksail_addon._panel import _UnixConnection

SPEC = pathlib.Path(__file__).resolve().parents[3] / "spec" / "addon-protocol.json"

_DATE_TIME = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})", re.IGNORECASE)


class Protocol:
    def __init__(self):
        doc = json.loads(SPEC.read_text())
        self.paths = doc["paths"]
        self.schemas = doc["components"]["schemas"]
        self._patterns = {}

    def operation(self, method, path):
        """What the document says of a method and path: a path of its own
        before a template, in which {path} takes the rest."""
        method = method.lower()
        if method in self.paths.get(path, {}):
            return self.paths[path][method]
        got = path.split("/")
        for template, ops in self.paths.items():
            if "{" not in template or method not in ops:
                continue
            want = template.split("/")
            rest = want[-1] == "{path}"
            if len(got) < len(want) or (not rest and len(got) != len(want)):
                continue
            if all(got[i] != "" if w.startswith("{") else w == got[i] for i, w in enumerate(want)):
                return ops[method]
        return None

    def check(self, schema, value, at="body"):
        """Where value doesn't follow schema."""
        out = []
        self._walk(True if schema is None else schema, value, at, out)
        return out

    def _walk(self, schema, v, at, out):
        def bad(what):
            out.append(f"{at}: {what}")

        if isinstance(schema, bool):
            if not schema:
                bad("nothing may be here")
            return
        ref = schema.get("$ref")
        if isinstance(ref, str):
            target = self.schemas.get(ref.removeprefix("#/components/schemas/"))
            if target is None:
                bad(f"the document has no {ref}")
                return
            self._walk(target, v, at, out)
        if "type" in schema and not _type_is(schema["type"], v):
            bad(f"{_short(v)} isn't of type {schema['type']}")
            return
        if "enum" in schema and not any(_same(e, v) for e in schema["enum"]):
            bad(f"{_short(v)} isn't one of {schema['enum']}")
        if isinstance(v, dict):
            props = schema.get("properties", {})
            for r in schema.get("required", []):
                if r not in v:
                    bad(f"{r} is missing")
            for k, val in v.items():
                if k in props:
                    self._walk(props[k], val, f"{at}.{k}", out)
                    continue
                more = schema.get("additionalProperties")
                if more is False:
                    bad(f"{k} isn't a field the document has")
                elif isinstance(more, dict):
                    self._walk(more, val, f"{at}.{k}", out)
        elif isinstance(v, list):
            if "maxItems" in schema and len(v) > schema["maxItems"]:
                bad(f"{len(v)} items, more than {schema['maxItems']}")
            if "items" in schema:
                for i, item in enumerate(v):
                    self._walk(schema["items"], item, f"{at}[{i}]", out)
        elif isinstance(v, str):
            if "minLength" in schema and len(v) < schema["minLength"]:
                bad(f"{v!r} is shorter than {schema['minLength']}")
            if "maxLength" in schema and len(v) > schema["maxLength"]:
                bad(f"{v!r} is longer than {schema['maxLength']}")
            if "pattern" in schema and not self._pattern(schema["pattern"]).search(v):
                bad(f"{v!r} doesn't match {schema['pattern']}")
            if "format" in schema and not _formatted(schema["format"], v):
                bad(f"{v!r} isn't a {schema['format']}")
        elif _type_is("number", v):
            if "minimum" in schema and v < schema["minimum"]:
                bad(f"{v} is below {schema['minimum']}")
            if "maximum" in schema and v > schema["maximum"]:
                bad(f"{v} is above {schema['maximum']}")
            if schema.get("format") == "int32" and not -(2 ** 31) <= v < 2 ** 31:
                bad(f"{v} isn't an int32")

    def _pattern(self, source):
        if source not in self._patterns:
            # $ ends the text in the document's patterns, while Python's would
            # also match before a final line break.
            anchored = source[:-1] + r"\Z" if source.endswith("$") and not source.endswith(r"\$") else source
            self._patterns[source] = re.compile(anchored)
        return self._patterns[source]


def _type_is(t, v):
    if isinstance(t, list):
        return any(_type_is(one, v) for one in t)
    if t == "object":
        return isinstance(v, dict)
    if t == "array":
        return isinstance(v, list)
    if t == "string":
        return isinstance(v, str)
    if t == "boolean":
        return isinstance(v, bool)
    if t == "null":
        return v is None
    if isinstance(v, bool):
        return False
    if t == "integer":
        return isinstance(v, int) or (isinstance(v, float) and v.is_integer())
    if t == "number":
        return isinstance(v, (int, float))
    return False


def _same(a, b):
    return json.dumps(a, sort_keys=True) == json.dumps(b, sort_keys=True)


def _formatted(fmt, s):
    if fmt == "date-time":
        if not _DATE_TIME.fullmatch(s):
            return False
        try:
            datetime.datetime.fromisoformat(s)
        except ValueError:
            return False
        return True
    if fmt == "uri":
        return urllib.parse.urlsplit(s).scheme != ""
    if fmt == "ip":
        try:
            ipaddress.ip_address(s)
        except ValueError:
            return False
    return True


def _short(v):
    s = json.dumps(v)
    return s[:80] + "…" if len(s) > 80 else s


_JSON_PATH = re.compile(r"/(hooks|provide|kinds)/")


class Checked:
    """The calls and answers a checked add-on's fake panel exchanged, and
    what in them the document doesn't allow."""

    def __init__(self, protocol):
        self.protocol = protocol
        self.problems = []
        self.bodies = 0
        self._lock = threading.Lock()

    def report(self, what, schema, raw):
        with self._lock:
            self.bodies += 1
            try:
                value = json.loads(raw)
            except ValueError:
                self.problems.append(f"{what} {raw[:80]!r}, which isn't JSON")
                return
            self.problems.extend(f"{what} what the protocol doesn't allow: {p}" for p in self.protocol.check(schema, value))

    def exchange(self, method, raw_path, headers, body, chunked, inner_path):
        """Check a call, pass it on to the add-on as it came, in chunks or
        not, check its answer, and return the answer's status, headers and
        body."""
        path = urllib.parse.unquote(urllib.parse.urlsplit(raw_path).path)
        where = f"{method} {path}"
        op = self.protocol.operation(method, path)
        checked = path == "/health" or bool(_JSON_PATH.match(path))
        if op is None:
            with self._lock:
                self.problems.append(f"{where} isn't in the protocol document")
        else:
            request = op.get("requestBody", {}).get("content", {}).get("application/json")
            if checked and request is not None:
                self.report(f"{where} sent", request.get("schema"), body)
        conn = _UnixConnection(inner_path)
        try:
            sent = {k: v for k, v in headers.items() if k.lower() not in ("content-length", "transfer-encoding", "host")}
            if chunked:
                conn.request(method, raw_path, iter([body] if body else []), sent, encode_chunked=True)
            else:
                conn.request(method, raw_path, body if body else None, sent)
            resp = conn.getresponse()
            raw = resp.read()
            answer_headers = resp.getheaders()
            status = resp.status
        finally:
            conn.close()
        if op is not None:
            declared = op.get("responses", {}).get(str(status)) or op.get("responses", {}).get("default")
            if declared is None:
                with self._lock:
                    self.problems.append(f"{where} answered {status}, which the document doesn't have")
            elif checked and declared.get("content"):
                media_type = dict((k.lower(), v) for k, v in answer_headers).get("content-type", "").split(";")[0].strip()
                media = declared["content"].get(media_type)
                if media is None:
                    with self._lock:
                        self.problems.append(f"{where} answered {status} with {media_type}, which the document doesn't have")
                else:
                    self.report(f"{where} answered {status}", media.get("schema"), raw)
        return status, answer_headers, raw


def check_calls(addon, protocol):
    """Put a proxy between the fake panel and the add-on, which serves next
    to the socket the panel calls, so every call and answer is held to the
    document: the bodies of hooks, capabilities, kinds and health, as
    routes and screens answer whatever they serve."""
    seen = Checked(protocol)
    listen = addon.listen

    def proxied(path=None):
        inner_path = path + ".inner"
        inner = listen(inner_path)
        threading.Thread(target=inner.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True).start()

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def _body(self):
                if self.headers.get("Transfer-Encoding", "").lower() != "chunked":
                    length = int(self.headers.get("Content-Length") or 0)
                    return self.rfile.read(length) if length else b""
                out = b""
                while True:
                    size = int(self.rfile.readline().split(b";")[0], 16)
                    if size == 0:
                        while self.rfile.readline() not in (b"\r\n", b"\n", b""):
                            pass
                        return out
                    out += self.rfile.read(size)
                    self.rfile.readline()

            def _pass_on(self):
                chunked = self.headers.get("Transfer-Encoding", "").lower() == "chunked"
                body = self._body()
                status, headers, raw = seen.exchange(self.command, self.path, dict(self.headers), body, chunked, inner_path)
                self.send_response_only(status)
                for k, v in headers:
                    if k.lower() not in ("content-length", "transfer-encoding", "connection", "date", "server"):
                        self.send_header(k, v)
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = _pass_on

            def log_message(self, *args):
                pass

        class Proxy(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
            daemon_threads = True

            def shutdown(self):
                super().shutdown()
                inner.shutdown()

            def server_close(self):
                super().server_close()
                inner.server_close()

        if os.path.exists(path):
            os.unlink(path)
        return Proxy(path, Handler)

    addon.listen = proxied
    return seen
