"""Writes manifests as YAML without a library: block mappings and
sequences, flow sequences for short lists of scalars, and strings plain
where YAML reads them back as the same strings."""

import json
import re

_RESERVED = re.compile(
    r"^(?:~|null|Null|NULL|true|True|TRUE|false|False|FALSE|yes|Yes|YES|no|No|NO|on|On|ON|off|Off|OFF|y|Y|n|N)$"
)
# Characters YAML reads as line breaks or a byte order mark.
_BREAKS = tuple(chr(c) for c in (0x0A, 0x0D, 0x09, 0x85, 0x2028, 0x2029, 0xFEFF))
_NUMBER = re.compile(r"^[-+]?(?:\.?[0-9][0-9_]*(?:\.[0-9_]*)?(?:[eE][-+]?[0-9]+)?|0x[0-9a-fA-F_]+|0o[0-7_]+|\.inf|\.nan)$", re.I)


def _plain(s, in_flow):
    if s == "" or s != s.strip() or _RESERVED.match(s) or _NUMBER.match(s):
        return False
    first = s[0]
    if first in ",[]{}#&*!|>'\"%@`":
        return False
    if first in "-?:" and (len(s) == 1 or s[1] == " " or first == ":"):
        return False
    if ": " in s or " #" in s or s.endswith(":") or any(c in s for c in _BREAKS):
        return False
    if in_flow and any(c in s for c in ",[]{}"):
        return False
    return all(c.isprintable() for c in s)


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
    return s if _plain(s, in_flow) else json.dumps(s, ensure_ascii=False)


def _is_scalar(v):
    return not isinstance(v, (dict, list, tuple))


def _write(v, indent, out):
    pad = " " * indent
    if isinstance(v, dict):
        for k, item in v.items():
            key = _scalar(k)
            if _is_scalar(item):
                out.append(f"{pad}{key}: {_scalar(item)}")
            elif isinstance(item, (list, tuple)) and _flow(item):
                out.append(f"{pad}{key}: {_flow(item)}")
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
            lines[0] = pad + "- " + lines[0][indent + 2 :]
            out.extend(lines)
        else:
            out.append(f"{pad}- {json.dumps(item)}")


def _flow(items):
    if not items or not all(_is_scalar(i) for i in items):
        return ""
    text = "[" + ", ".join(_scalar(i, True) for i in items) + "]"
    return text if len(text) < 100 else ""


def dump(doc):
    """Return doc, a mapping of JSON values, as a YAML document."""
    out = []
    _write(doc, 0, out)
    return "\n".join(out) + "\n"
