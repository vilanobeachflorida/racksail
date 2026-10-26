# Racksail server manager for FOSSBilling

[FOSSBilling](https://fossbilling.org) bills your customers and Racksail hosts them. This server manager connects the two: when an order for a hosting plan is activated, suspended, unsuspended, cancelled or moved to another plan in FOSSBilling, the same happens to the account in Racksail, through Racksail's [provisioning API](https://vilanobeachflorida.github.io/racksail/modules/hosting/#billing-systems).

It is one PHP file with no dependencies beyond FOSSBilling itself, for FOSSBilling 0.6 or later on PHP 8.1 or later.

## Install it

1. Copy `Racksail.php` to `src/library/Server/Manager/Racksail.php` in your FOSSBilling installation.
2. In Racksail, make an API token that may open and change hosting accounts: under your profile, **API tokens**, with the permissions `core.account.*`, `core.user.*` and `hosting.*`. A reseller's token opens accounts as that reseller's customers, so a reseller can run FOSSBilling of their own.
3. In FOSSBilling, under **System → Hosting plans and servers**, add a server:
   - **Server manager**: Racksail
   - **Hostname**: the panel's name, such as `panel.racksail.com`
   - **Port**: the panel's port, `8443` unless you changed it, or `443` when the panel is served on the standard port
   - **API token**: the token from step 2

   **Test connection** asks the panel for its hosting business, which only works with a token that may see it.
4. For each hosting plan in FOSSBilling, make a plan in Racksail under **Hosting business → Plans**. FOSSBilling's plan finds Racksail's by its code: a plan called **Business Pro** is the Racksail plan with the code `business-pro`. To use another one, give the FOSSBilling plan a custom value `racksail_plan` with the Racksail plan's code or ID.

## What it does

| In FOSSBilling | In Racksail |
|---|---|
| Activate an order | Opens an account on the plan, with the client as its owner, who signs in with the username and password FOSSBilling sends them. The account's emails go to the client's address. |
| Suspend | Suspends the account for an unpaid bill: its sites show a notice, nothing in it runs, and its data is kept. |
| Unsuspend | Lifts the suspension. |
| Cancel | Terminates the account. Its data is kept for the retention period, 30 days unless the hosting module's settings say otherwise, then removed for good. |
| Change plan | Moves the account to the new plan's Racksail plan, which changes its limits at once. |
| Change password | Sets the owner's password. |
| Synchronize | Reads whether the account is suspended. |
| Log in to the control panel | Opens the panel where the account's people sign in: the reseller's own host name for a reseller's customers. |

An order retried after a network failure opens the same account rather than a second one: each activation sends an `Idempotency-Key`. Suspending an account that is already suspended, or cancelling one that was already removed, counts as done.

Racksail accounts keep their short name for good, since it names their files and services, so changing an order's username is refused. Accounts aren't tied to one domain: their people add sites in the panel, so changing an order's domain only changes it in FOSSBilling. Dedicated addresses come with a Racksail plan that gives them, so changing an order's IP address is refused too.

Reseller hosting orders aren't opened by this server manager. Resellers are added by the panel's admins under **Hosting business → Resellers**; to let a reseller bill their own customers, add a Racksail server to their FOSSBilling with the reseller's own API token.

## Settings beyond the form

FOSSBilling keeps a server's extra settings in its `config`:

| Setting | What it does |
|---|---|
| `racksail_welcome` | `true` sends Racksail's own welcome email as well as FOSSBilling's. |
| `retention_days` | How many days a cancelled account's data is kept before it is removed for good, instead of the hosting module's setting. |
| `tls_verify` | `false` accepts a panel certificate the server can't check, as for a test panel with a self-signed certificate. |
| `userprefix` | Starts the usernames FOSSBilling makes for new orders, which Racksail takes as the accounts' short names. |

## Test it

`php tests/run.php` runs the server manager against a fake panel, with stand-ins for the FOSSBilling classes it uses, on PHP 8.1 or later with nothing else installed. `go test ./modules/hosting/` in the repository checks that every request it sends is one the panel serves. `make check` in the repository runs both, so CI does too.

## License

AGPL-3.0-or-later, like the rest of Racksail.
