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
| Hooks of every kind | The decorators `validate`, `modify`, `observe` and `system`. A validate hook raises `racksail_addon.Deny` to refuse a change; a modify hook changes `call.changes` in place, or adds changes and effects with `call.add` and `call.add_effect`; a system hook patches `call.config`. Observe hooks answer at once and run in a thread, so a slow one never trips the circuit breaker. `call.time_left()` gives the seconds until the panel stops waiting for a hook, or until an observe hook has run for `observe_timeout`, a minute, after which the add-on stops waiting for it too; pass it on as the timeout of what the hook waits for |
| Capabilities | `provide(capability, method)` for any method, such as importer's, whose bodies [spec/addon-protocol.json](../../spec/addon-protocol.json) describes, and a helper for each of dns, auth-provider, mfa, notifier, ai, billing and failover-ip: `provide_dns`, which takes what opens a provider with `zones`, `records` and `set_records`; `provide_sign_in`, for a provider that checks passwords or one that signs people in on its own page, answering with `racksail_addon.sign_in` or `racksail_addon.refuse`; `provide_second_step`, whose `verify` answers `racksail_addon.MFA_PASSED`, `racksail_addon.MFA_PENDING` or `racksail_addon.MFA_FAILED`; `provide_notifier`; `provide_ai`, whose `chat` answers a round of the assistant's conversation; `provide_billing`, whose `notify` gets what happened to an account; and `provide_failover_ips`, with `list` and `route`. `racksail_addon.decode_settings` refuses settings a provider doesn't know |
| Kinds an add-on adds | `kind(decl, plan, apply)`, with the steps a plan may use: `racksail_addon.write_file`, `racksail_addon.ensure_dir`, `racksail_addon.remove_path`, `racksail_addon.read_file`, `racksail_addon.stat_path` and `racksail_addon.list_dir`. A kind's `secrets` are its secret fields, which hold references whose values `panel.secret` reads |
| Routes and screens | The decorators `route(method, path, summary)`, where `{name}` stands for one part of the path, and `screens`; both get a `racksail_addon.Request` with who asks, the path's parts and the body, whichever way it comes |
| The panel's API | `addon.panel`, a `racksail_addon.Panel` that `run` connects from the environment, with `list`, `all`, `get`, `create`, `update`, `delete`, `action` and `secret` |
| Errors the panel shows | `racksail_addon.Failed` and `racksail_addon.Invalid` |

Two hooks of the same level whose points cover the same points, such as `web.site.*.validate` and `web.*.deploy.validate`, are refused: the panel calls an add-on once for each hook it declares without saying which, so the add-on couldn't tell them apart. `validate_manifest` finds that, and everything else the panel refuses, before the add-on is installed.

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

| The panel's call | The fake panel |
|---|---|
| Health | `health` |
| Hooks | `validate`, `check`, `modify`, `observe`, `notify` and `system`, and `validate_set`, `modify_set` and `observe_set` for a change set of several changes, which `change_set` fills in as the panel does |
| Capabilities | `provide` |
| Kinds | `plan`, and `apply`, which carries out the plan's steps in `kind_dir` first |
| Routes and screens | `request`, which sends a body in chunks as the panel's proxy does, and `screen` |
| The API the add-on calls | `put`, `put_secret`, `put_secrets`, which sets secret fields as a change bringing their values would, and `resource`, with `defaults`, `kind_title` and `on_change` for what the panel plans of a change; `submitted` says what the add-on asked for |

A change set is filled in as the panel fills it in: each change's scope, source and `diff`, a title such as "Create backup policy", and the risk of its riskiest change. The fake panel answers the add-on's API calls in the panel's order, refusing what its token may not do before looking for the resource, and an update replaces a resource's settings whole. A modify hook that changes a field it may not write, or adds a change it may not make, and a plan whose steps leave the add-on's directory fail the test, as the panel would refuse them.

[examples/](examples/) has two whole add-ons with their tests in `tests/test_examples.py`: the deploy guard, a validate hook, and the chat notifier, observe hooks that post to the Slack and Discord rooms of a kind it adds.

```sh
cd sdk/python
PYTHONPATH=src python3 -m unittest discover -s tests
```

`racksail_addon.API_VERSIONS` lists the hook API versions the SDK speaks, newest first, and `racksail_addon.supports` says whether it speaks one; a test keeps the newest equal to the protocol document's version. The tests refuse to run on a Python older than the one `pyproject.toml` requires, such as the 3.9 macOS comes with; `make sdk-check` picks the newest `python3.x` on the `PATH` that is new enough, or the one `PYTHON` names.
