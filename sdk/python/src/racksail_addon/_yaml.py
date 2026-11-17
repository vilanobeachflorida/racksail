"""Writes manifests as YAML without a library: block mappings and
sequences, flow sequences for short lists of scalars, and strings plain
where YAML 1.1 and 1.2 both read them back as the same strings, as the Go
SDK writes them."""

import json
import re

# YAML 1.1 and 1.2 read these as something other than strings: booleans,
# null, infinities, and numbers in any base, with underscores, or
# sexagesimal, such as 1:30.
_SPECIAL = re.compile(r"(?i)^(y|n|yes|no|on|off|true|false|null|~|[-+]?\.?(inf|nan))$")
_NUMBER = re.compile(
    r"^[-+]?(\.[0-9]+|[0-9][0-9_]*(\.[0-9_]*)?)([eE][-+]?[0-9]+)?$|^0[xXoObB][0-9a-fA-F_]+$|^[0-9]+(:[0-5]?[0-9])+$")
# Characters YAML takes for line breaks, or a byte order mark, which a
# quoted string holds escaped.
_BREAKS = {"\x85": "\\u0085", " ": "\\u2028", " ": "\\u2029", "﻿": "\\ufeff"}


def _plain(s, in_flow):
    if s == "" or s != s.strip() or _SPECIAL.match(s) or _NUMBER.match(s):
        return False
    if s[0] in "-?:,[]{}#&*!|>'\"%@`":
        return False
    if ": " in s or " #" in s or s.endswith(":"):
        return False
    if in_flow and any(c in s for c in ",[]{}"):
        return False
    return not any(ord(c) < 0x20 or ord(c) == 0x7F or c in _BREAKS for c in s)


def _quote(s):
    out = json.dumps(s, ensure_ascii=False)
    for c, escaped in _BREAKS.items():
        out = out.replace(c, escaped)
    return out


def _scalar(v, in_flow=False):
    if v is None:
        return "null"
    if v is True:
        return "true"
    if v is False:
        return "false"
    if isinstance(v, (int, float)):
        return json.dumps(v)
    s = str(v)
    return s if _plain(s, in_flow) else _quote(s)


def _is_scalar(v):
    return not isinstance(v, (dict, list, tuple))


def _write(v, indent, out):
    pad = " " * indent
    if isinstance(v, dict):
        for k, item in v.items():
            key = _scalar(k)
            if _is_scalar(item):
                out.append(f"{pad}{key}: {_scalar(item)}")
            elif isinstance(item, (list, tuple)) and _flow(item, indent):
                out.append(f"{pad}{key}: {_flow(item, indent)}")
            elif not item:
                out.append(f"{pad}{key}: {'{}' if isinstance(item, dict) else '[]'}")
            else:
                out.append(f"{pad}{key}:")
                _write(item, indent + 2, out)
        return
    for item in v:
        if _is_scalar(item):
            out.append(f"{pad}- {_scalar(item)}")
        elif isinstance(item, dict) and item:
            lines = []
            _write(item, indent + 2, lines)
            lines[0] = pad + "- " + lines[0][indent + 2:]
            out.extend(lines)
        elif isinstance(item, (list, tuple)) and _flow(item, indent):
            out.append(f"{pad}- {_flow(item, indent)}")
        elif not item:
            out.append(f"{pad}- {'{}' if isinstance(item, dict) else '[]'}")
        else:
            out.append(f"{pad}-")
            _write(item, indent + 2, out)


def _flow(items, indent):
    if not items or not all(_is_scalar(i) for i in items):
        return ""
    text = "[" + ", ".join(_scalar(i, True) for i in items) + "]"
    return text if indent + len(text) < 100 else ""


def dump(doc):
    """Return doc, a mapping of JSON values, as a YAML document."""
    out = []
    _write(doc, 0, out)
    return "\n".join(out) + "\n"
