"""The Python SDK for Racksail add-ons.

An add-on runs as its own sandboxed systemd service and talks to the panel
over a Unix socket: the panel calls the add-on's hooks, the capabilities it
provides, the plans and applies of the kinds it adds, and its routes and
screens; the add-on calls the panel's API with a token limited to the
permissions it was granted. The protocol is spec/addon-protocol.json in the
Racksail repository. The SDK uses nothing but the standard library, so
add-ons install with few dependencies.

An add-on starts from its manifest and registers what it answers, and each
registration adds itself to the manifest with the hook level it needs:

    addon = racksail_addon.Addon({"id": "deploy-guard", "name": "Deploy guard", ...})

    @addon.validate("web.site.deploy.validate")
    def check(call):
        if call.change["labels"].get("deploy-freeze") == "true":
            raise racksail_addon.Deny("Deploys of this site are frozen.")

    addon.run()

racksail_addon.testing fakes the panel for the add-on's tests.
"""

from . import _addon, _kinds, _panel

__all__ = [
    "API_VERSIONS",
    "supports",
    "Addon",
    "Call",
    "Request",
    "Deny",
    "Error",
    "Failed",
    "Invalid",
    "match_point",
    "decode_settings",
    "sign_in",
    "refuse",
    "MFA_PASSED",
    "MFA_PENDING",
    "MFA_FAILED",
    "Panel",
    "APIError",
    "NoPanel",
    "write_file",
    "ensure_dir",
    "remove_path",
    "read_file",
    "stat_path",
    "list_dir",
    "check_steps",
]

#: The hook API versions this SDK speaks, newest first.
API_VERSIONS = _addon.API_VERSIONS


def supports(version: str) -> bool:
    """Report whether the SDK speaks a hook API version."""
    return version in API_VERSIONS


Addon = _addon.Addon
Call = _addon.Call
Request = _addon.Request
Deny = _addon.Deny
Error = _addon.Error
Failed = _addon.Failed
Invalid = _addon.Invalid
match_point = _addon.match_point
decode_settings = _addon.decode_settings
sign_in = _addon.sign_in
refuse = _addon.refuse
MFA_PASSED = _addon.MFA_PASSED
MFA_PENDING = _addon.MFA_PENDING
MFA_FAILED = _addon.MFA_FAILED
Panel = _panel.Panel
APIError = _panel.APIError
NoPanel = _panel.NoPanel
write_file = _kinds.write_file
ensure_dir = _kinds.ensure_dir
remove_path = _kinds.remove_path
read_file = _kinds.read_file
stat_path = _kinds.stat_path
list_dir = _kinds.list_dir
check_steps = _kinds.check_steps
