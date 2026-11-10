# Python SDK

This directory is the add-on SDK for Python, the `racksail-addon` package. It serves the add-on protocol in [spec/addon-protocol.json](../../spec/addon-protocol.json) and uses nothing but the standard library, so add-ons install with few dependencies. It needs Python 3.11 or later; Debian 13 has 3.13.

```python
import racksail_addon

addon = racksail_addon.Addon({
    "id": "deploy-guard", "name": "Deploy guard", "version": "1.0.0", "license": "MIT",
    "source": "https://github.com/example/deploy-guard", "author": "Example Hosting",
    "description": "Refuses deploys of sites labelled deploy-freeze.",
    "permissions": {"read": [{"kind": "web.site", "labels": True}]},
})


@addon.validate("web.site.deploy.validate")
def frozen(call):
    if call.change.get("labels", {}).get("deploy-freeze") == "true":
        raise racksail_addon.Deny("Deploys of this site are frozen. Take the deploy-freeze label off to deploy.")


if __name__ == "__main__":
    addon.run()
```

`racksail_addon.Addon` starts from the manifest, and every registration adds itself to it with the hook level it needs, so `python3 guard.py manifest` prints the matching `addon.yaml`, and `python3 guard.py --socket /tmp/guard.sock` serves on a socket of your choosing; started by systemd, it serves the socket systemd passes.

| What | The Python SDK |
|---|---|
| Hooks of every kind | The decorators `validate`, `modify`, `observe` and `system`. A validate hook raises `racksail_addon.Deny` to refuse a change; a modify hook changes `call.changes` in place, or adds changes and effects with `call.add` and `call.add_effect`; a system hook patches `call.config`. Observe hooks answer at once and run in a thread, so a slow one never trips the circuit breaker |
| Capabilities | `provide(capability, method)` for any method, and `provide_dns`, which takes what opens a provider with `zones`, `records` and `set_records`; `racksail_addon.decode_settings` refuses settings a provider doesn't know |
| Kinds an add-on adds | `kind(decl, plan, apply)`, with the steps a plan may use: `racksail_addon.write_file`, `racksail_addon.ensure_dir`, `racksail_addon.remove_path`, `racksail_addon.read_file`, `racksail_addon.stat_path` and `racksail_addon.list_dir` |
| Routes and screens | The decorators `route(method, path)`, where `{name}` stands for one part of the path, and `screens`; both get a `racksail_addon.Request` with who asks |
| The panel's API | `addon.panel`, a `racksail_addon.Panel` that `run` connects from the environment, with `list`, `all`, `get`, `create`, `update`, `delete`, `action` and `secret` |
| Errors the panel shows | `racksail_addon.Failed` and `racksail_addon.Invalid` |

## Testing an add-on

`racksail_addon.testing.FakePanel` fakes the panel. It checks the manifest as the panel does, serves the add-on on a Unix socket and calls it there with only what its permissions let it read, and serves the API the add-on's `panel` calls back, holding those calls to the same permissions:

```python
from racksail_addon import testing


def test_frozen_sites_wait():
    with testing.FakePanel(addon) as panel:
        change = {"op": "action", "action": "deploy", "kind": "web.site", "id": "site_01", "labels": {"deploy-freeze": "true"}}
        denied, reason = panel.validate("web.site.deploy.validate", change)
        assert denied
```

It has a method for each call the panel makes: `health`; `validate`, `check`, `modify`, `observe`, `notify` and `system` for hooks; `provide` for capabilities; `plan`, and `apply`, which carries out the plan's steps in `kind_dir` first; and `request` and `screen` for routes and screens. `put` and `put_secret` give the add-on's client something to read, and `submitted` says what it changed. A modify hook that changes a field it may not write and a plan whose steps leave the add-on's directory fail, as the panel would refuse them.

[examples/](examples/) has two whole add-ons with their tests in `tests/test_examples.py`: the deploy guard, a validate hook, and a chat notifier, observe hooks that post to Slack.

```sh
cd sdk/python
PYTHONPATH=src python3 -m unittest discover -s tests
```

`racksail_addon.API_VERSIONS` lists the hook API versions the SDK speaks, newest first, and `racksail_addon.supports` says whether it speaks one; a test keeps the newest equal to the protocol document's version. The tests refuse to run on a Python older than the one `pyproject.toml` requires, such as the 3.9 macOS comes with; `make sdk-check` picks the newest `python3.x` on the `PATH` that is new enough, or the one `PYTHON` names.
