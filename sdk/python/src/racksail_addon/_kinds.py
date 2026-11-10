"""The steps a kind's plan may use, all of paths in the add-on's own
directory, which the panel's agent carries out."""

import base64
import os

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


def check_steps(directory, steps):
    """Return the problems the panel would find with a plan's steps: an
    operation a plan may not use, or a path outside the add-on's
    directory."""
    problems = []
    root = os.path.normpath(directory)
    for i, step in enumerate(steps):
        if step.get("op") not in KIND_OPS:
            problems.append(f"step {i + 1} uses {step.get('op')!r}, which a kind's plan may not")
            continue
        path = str((step.get("input") or {}).get("path", ""))
        clean = os.path.normpath(path)
        if not os.path.isabs(path) or (clean != root and not clean.startswith(root + os.sep)):
            problems.append(f"step {i + 1} reaches {path!r}, outside {directory}")
    return problems
