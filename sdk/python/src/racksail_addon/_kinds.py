"""The steps a kind's plan may use, all of paths in the add-on's own
directory, which the panel's agent carries out."""

import base64
import posixpath

KIND_OPS = ("WriteFile", "EnsureDir", "RemovePath", "ReadFile", "StatPath", "ListDir")


def _step(op, title, **input):
    return {"op": op, "title": title, "input": input}


def write_file(title, path, content, mode=0o644):
    """A step that writes a file with the permission bits mode."""
    data = content.encode() if isinstance(content, str) else bytes(content)
    return _step("WriteFile", title, path=path, mode=f"{mode:04o}", content=base64.b64encode(data).decode())


def ensure_dir(title, path, mode=0o755, parents=False):
    """A step that makes a directory, and its parents with parents."""
    return _step("EnsureDir", title, path=path, mode=f"{mode:04o}", parents=parents)


def remove_path(title, path, recursive=False):
    """A step that removes a file, or a directory with everything in it
    when recursive."""
    return _step("RemovePath", title, path=path, recursive=recursive)


def read_file(title, path):
    """A step that reads a file, whose contents apply finds in the step's
    output."""
    return _step("ReadFile", title, path=path)


def stat_path(title, path):
    """A step that says whether a path exists."""
    return _step("StatPath", title, path=path)


def list_dir(title, path):
    """A step that lists a directory."""
    return _step("ListDir", title, path=path)


def _clean(path):
    # The path as Go's path.Clean writes it, which is the only spelling of a
    # path the panel takes.
    clean = posixpath.normpath(path) if path else "."
    return "/" + clean.lstrip("/") if clean.startswith("//") else clean


def check_steps(directory, steps):
    """Return the problems the panel would find with a plan's steps: an
    operation a plan may not use, a path outside the add-on's directory or
    not written plainly, such as with a trailing slash or .., and files
    given an owner, since everything a plan writes belongs to root."""
    problems = []
    root = _clean(directory)
    for i, step in enumerate(steps):
        if not isinstance(step, dict) or step.get("op") not in KIND_OPS:
            op = step.get("op") if isinstance(step, dict) else step
            problems.append(f"step {i + 1} uses {op!r}, which a kind's plan may not")
            continue
        inp = step.get("input") or {}
        path = inp.get("path", "") if isinstance(inp, dict) else ""
        if not isinstance(path, str) or not path.startswith("/") or path != _clean(path) or (
                path != root and not path.startswith(root.rstrip("/") + "/")):
            problems.append(f"step {i + 1} reaches {path!r}, outside {directory}")
            continue
        owner = inp.get("owner")
        if owner not in (None, "", {}):
            problems.append(f"step {i + 1} gives {path!r} an owner; what a kind's plan writes belongs to root")
    return problems
