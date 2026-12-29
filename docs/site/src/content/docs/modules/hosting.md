---
title: "Hosting business"
description: "Plans and limits, resellers, white-labelling, usage accounting, suspensions, billing integration with FOSSBilling, and customer notifications."
---

The hosting business module is for selling hosting from your server. You make **plans** with every limit a customer pays for, put accounts on them, and Racksail turns each plan into the limits the kernel, the file system and the other modules enforce. It measures what every account uses, warns customers before they run out, slows down or suspends accounts that stay over a limit if the plan says so, and emails customers in their own language, under your brand. **Resellers** sell plans of their own to customers of their own, under their own brand. Billing systems such as FOSSBilling open, suspend and close accounts through the provisioning API.

Find it under **Hosting business** in the panel: **Customers**, **Plans**, **Resellers** and **Notices** in the navigation, with **Usage** and **Suspensions** from the customers' screen, and **Customer emails** and **Billing** under **Settings**. It needs the web hosting module, and it is part of the all-in-one and web hosting profiles.

## Plans

A plan is everything an account on it gets. Make one under **Plans → New plan**. Its **code**, such as `business-pro`, is how billing systems and the provisioning API refer to it.

**Resources** are what all of an account's processes may use together. They become the limits of the account's systemd slice, so the kernel enforces them whatever runs in the account:

| Resource | What it limits |
|---|---|
| CPU | CPU time, as a percentage of one CPU: 200 is two whole CPUs |
| Memory | The most memory the account's processes use together; from 90% of it they are slowed down and their memory reclaimed |
| Processes | How many processes and threads the account may run at once |
| CPU share and disk share | The account's share when the server is busy, from 1 to 10000, where 100 is everyone's default |

**Limits** cap what an account has and uses, each by the meter that measures it. A limit left empty is no limit, and 0 allows none at all. The API and billing systems name limits by their meters:

| Limit | Meter | Measured by |
|---|---|---|
| Disk space | `hosting.disk` | The hosting module, from the account's files on disk, which a Btrfs quota enforces |
| Bandwidth | `hosting.bandwidth` | The hosting module, from what the edge sent for the account's sites and apps this month |
| Domains | `hosting.domains` | The hosting module, from the names the edge serves the account's sites and apps at |
| Sites | `web.sites` | The web module |
| Databases | `databases.databases` | The databases module |
| Mailboxes | `mail.mailboxes` | The mail module |
| Mail storage | `mail.storage` | The mail module |
| Sending rate | `mail.sent` | The mail module, as messages sent in the last hour |
| Assistant budget | `ai.tokens` | The assistant, as tokens used this month |

Modules that are on offer more meters of their own, such as `web.disk` for the space sites' files take or `databases.storage` for what databases take, which the plan screen lists with the rest. A plan can limit a module that is off; its limit applies once the module is on.

**Domains** are registered domains: `www.example.com` and `shop.example.com` are one domain, `example.com`, and `example.co.uk` is another. The temporary addresses sites get under the server's own name don't count.

Creating something an account's plan has no room for, such as a sixth site on a plan of five, is refused with `hosting.limit_reached`, which names the limit, so the person can choose a bigger plan or remove something first. What can't be refused as it is made, such as disk space, bandwidth or domains, is measured, and the plan says what happens when an account goes over it, as [Usage and limits](#usage-and-limits) describes.

A plan also chooses what the modules that offer something hold its accounts to. Each module asks the hosting module which plan an account is on when someone makes a change, and refuses what the plan leaves out with `capabilities.not_in_plan`, which names the plan and what it doesn't include. A change is only held to what it turns on: what a site already uses keeps working when its account moves to a smaller plan, until someone turns it off. A module that is off holds nobody to anything until it is on.

- **Shell access**: whether the account's people get a shell in its sandbox, over SSH and in the web terminal, which the files and terminal module gives them; without it they get SFTP alone.
- **A dedicated IPv4 address** for each account, which the network module assigns from the server's addresses and gives back when the account leaves the plan. A reseller's plans give their customers one too, though resellers can't change the server's addresses themselves: the address is the account's, so a reseller's change that gives or takes it updates the account as well, even when nothing else of the account changes. An admin's change gives or takes the address alone.
- **Isolation**: sandboxed services, containers, or a system container or VM. With containers, the account's sites run container images or send their requests to an Incus instance, and with a system container or VM, Incus instances alone; either way they can serve static files, and nothing of the account's runs on the server itself, so sites of the other stacks, frameworks and commands that build on the server, deploy hooks and scheduled jobs are refused with `web.plan_isolation`.
- **Features** it turns on:

| Feature | What it allows | Held to by |
|---|---|---|
| Always-on sites | Sites that keep running when nobody visits | Web hosting |
| Git deploys | Deploys and branch previews from Git | Web hosting |
| Staging copies | Staging copies of sites | Web hosting |
| Scheduled jobs | Commands sites run on a schedule | Web hosting |
| Custom runtimes | Sites on custom builds of their runtime, from the builder | Web hosting |
| Containers | Sites that run container images, and apps | Web hosting and containers |
| Web application firewall | Turning on the firewall in detect or block mode | Web hosting |
| Page cache | Turning on the page cache | Web hosting |
| Object cache | An object cache for sites | Performance |
| SSH keys | Signing in over SSH and SFTP with keys | Files and terminal |
| Assistant | The assistant, within the plan's `ai.tokens` limit | Assistant |
| Analytics | Visitor analytics of the account's sites | Monitoring |

- **Backups**: hourly, daily, weekly or none, and how many hourly, daily, weekly and monthly backups the backups module keeps for the accounts on the plan. Where they go is the backups module's: a [backup policy](../backups/#hosting-plans) can take the accounts on a plan and send them to destinations of their own, such as storage elsewhere for one plan and a disk of the server for another.

[Rules](../../addons/rules/) see the plan an account is on, as `plan`, so a server's or reseller's rules can go further, such as giving the sites of one plan more workers by default.

**Retired** plans keep their accounts but take no new ones. A plan accounts are still on can't be deleted. Changing a plan changes every account on it at once, and the preview says so: their slices, quotas and limits, and what their screens and their reseller's say they have.

An account can have **limits of its own** that differ from its plan's, such as more disk space for one customer, under **Change plan or limits** on the customer's screen. The same screen moves the account to another plan, of those its seller sells, the reseller's or the server's, that aren't retired, and changes who its emails go to, in which language, and where its billing system keeps it.

## Opening accounts

**Open an account** on the customers' screen opens an account on a plan as one change: the account, its hosting and, if you give a username, its owner, who is the person who runs it. Leave the owner out to add people later. The **contact email** is where customer emails go; without one, they go to the account's own people. Every new account gets a welcome email unless the hosting module's settings turn it off.

An existing account without hosting gets a plan from the **Hosting** tab on the account's screen.

Each customer's screen shows the plan, where the account is in its life as a customer, what it uses of each limit, and what its processes use right now: memory, CPU time, processes and disk reads and writes.

## Usage and limits

Every 15 minutes Racksail measures every account: its disk space through the agent, the memory, CPU, processes and disk traffic of its slice, what the edge sent for its sites and apps since the last time and the domains they answer on, and every module's meters through `hosting.usage`. **Usage** lists every account's usage of each limit, the closest to their limits first, and a customer's screen shows how each of its limits went over the last 30 days. Each account's history is kept a row a day for 400 days, so billing by usage has each month's highest values.

Bandwidth is what the edge sends: the bodies of the answers of the account's sites and apps, compressed as they went out, and everything sent on connections they upgrade, such as WebSockets. It adds up over the calendar month in UTC and starts again from nothing on the first of the next, so an account slowed down or suspended for its bandwidth is let go then.

What happens as an account nears and passes a limit is up to its plan:

1. From **Warn from**, 80% of a limit unless the plan says otherwise, the customer is emailed that the limit is near, once.
2. Over the limit, the customer is emailed that it is reached, and the account shows in the attention inbox.
3. Once it has stayed over for the plan's **hours over a limit before acting**, at once unless the plan says otherwise, the plan's action is taken: **tell the customer** and nothing more, **slow the account down**, or **suspend the account**. Single meters can have an action of their own, such as suspending for bandwidth only, under **Limit by limit** on the plan's screen.
4. Back within the limit, the slowdown or suspension that going over brought is lifted by itself, and the customer is told. While another limit the same slowdown or suspension is for is still over, the account stays as it is until that one is back within its plan too.

A slowed-down account gets the CPU time and disk share the plan sets for that, 25% of a CPU and a disk share of 10 unless it says otherwise, until it is back within its plan; never more than the plan gives it anyway, so a plan of 10% of a CPU stays at 10% when slowed down, and a plan can't set a slowdown above its own resources. You can also slow an account down by hand from its screen, and put it back to full speed, and Racksail leaves an account slowed down or suspended by hand to you.

## Suspending and terminating

**Suspend** on a customer's screen asks why: an unpaid bill, abuse, the customer's own request, a limit, or another reason, with a message for the customer. A suspended account:

- has its processes frozen, so nothing in it runs, and nothing is lost; what would start later, such as a site woken by a visitor or a scheduled job, starts frozen too;
- shows a suspension page at every name and every port its sites and apps are served at, in your theme and in the customer's language, the one their emails are in, naming the site and saying where to get help; what it serves doesn't count toward the account's bandwidth;
- can't be changed by its own people, while its reseller and the server's admins still can;
- keeps its files, mail, databases and settings as they are.

The suspension page and the frozen processes are the hosting module's own. Sign-ins that don't go through the edge, such as SSH and SFTP, mail and remote database access, are the business of the modules that offer them: they ask the hosting module whether an account is suspended, and their own pages say what they do while it is.

The customer is emailed when an account is suspended and again when it is **unsuspended**.

**Terminate** closes an account for good, after its data retention: 30 days unless you say otherwise when you terminate it, or change the default in the module's settings. Until then the account is suspended and **Reinstate** brings it back as it was. Once retention ends, Racksail removes the account, everything that belongs to it and its files. The inbox says so three days before, and a validate hook on `hosting.account.remove` can hold a removal back, as for a legal hold.

**Suspensions** lists every account held back, suspended, terminated or slowed down, with why, since when and when a terminated one is removed for good, and the action that lets each go.

## Resellers

A reseller sells hosting from this server under their own brand. Only the server's admins add resellers, under **Resellers → New reseller**, and change their allocations and addresses; resellers change the rest of their own settings, such as their brand and name servers.

- **Allocation**: how many accounts the reseller may have, how much of each meter their customers' plans may add up to, such as 100 GiB of disk space across all of them, and the most CPU, memory and processes any one of their plans may give an account. Putting a customer on a plan, giving one limits of its own and changing a plan customers are on are all held to it. **Oversell** lets the plans add up to more than the allocation, which then only shows how far they went. The reseller's screen shows what their customers' plans add up to, and what the customers really use together, against the allocation.
- **Plans and customers of their own**: a reseller signs in to the same panel and sees only their own plans, accounts and customers. Their customers can only be on their plans, and their plans can't give more than the allocation.
- **Panel host name**: a name of the reseller's, such as `panel.example.net`, pointed at the server. The edge serves the panel there with a certificate of its own, and the reseller's customers sign in there: the sign-in screen already wears the reseller's theme and goes by the reseller's brand name, as do the pages the edge shows there itself, such as one for a panel that isn't answering, and passkeys made there are for the reseller's name. A passkey works at the name it was made at, so someone who signs in both at the reseller's name and at the server's own needs one for each. The name can't be the panel's own host name or a name under it, nor one the server goes by at home, such as `nas.local`, nor a name the server already serves for someone else, such as another customer's site, nor a name in a DNS zone on this server that is neither the reseller's nor one of their customers'. Should another site come to be served at the reseller's name first, the panel stops serving it for the reseller, and the reseller's screen says why.
- **Theme**: the reseller sets their own under **Settings → Appearance**, a layer over the server's, as [theme layers](../../themes/layers/) describes. Their panel, their customers' emails and the suspension pages of their customers' sites wear it, its own email and suspension page templates and logo included, and its brand name signs what their customers get.
- **Support email and help page**, which their customers' emails and suspension pages show.
- **Name servers** of their own, such as `ns1.example.net` and `ns2.example.net`, that answer for this server's DNS. When the zone of their names is on this server, the DNS module adds their records to it, which is why it has to be the reseller's own zone or one of their customers': only the server's admins can give a reseller names in the server's zones or anyone else's; otherwise the reseller's screen says which records to make at the domain's DNS host, with glue at its registrar.
- **Addresses**: IP addresses of the server that the network module dedicates to the reseller, for their customers' sites.

A reseller with accounts can't be removed; move or remove the accounts first. **Remove** on the reseller's screen, or `POST /api/v1/hosting/resellers/{id}/removal`, then removes the reseller with everything it has, in one change set whose preview lists it all: its plans, customer emails, notices and billing connections, its theme, rules and people, and the records of its name servers and its addresses, which go back to the server. Undoing the change set brings all of it back. A plain delete of a reseller that still has any of these is refused, so nothing is left behind that belongs to nobody.

## Customer emails

Customers get an email when an account is opened, comes close to a limit, goes over one, is slowed down or back to full speed, is suspended, unsuspended, terminated or reinstated, and for every notice you send. Each comes in the customer's language when the panel has it, from whoever sells them hosting: it wears their theme, comes from their name, is signed with it and says where to get help, and replies go to their support address. A reseller's customers hear from the reseller alone, never from the server: their emails link to the panel at the reseller's panel host name, and while the reseller has none, they tell the customer to sign in to the panel without giving the server's address. The server's own customers get the server's theme and brand name, or the module's **brandName** setting when the theme has none.

Under **Settings → Customer emails** you can reword any of them, for every language or for one, such as `de`. The server's admins reword them for the server's own customers, and resellers for theirs; a reseller's customers get the reseller's words or Racksail's, never the server's. The subject and text take the email's variables in braces, such as `{name}`, `{account}`, `{plan}`, `{what}`, `{used}`, `{limit}` or `{panelUrl}`, and the form lists those each email has; a variable an email doesn't have is refused. The form starts from the words the email has now and shows how it reads as a customer gets it, with made-up values, while you type; `POST /api/v1/hosting/emails/preview` does the same for one of your customers, and answers with the email dressed in your theme too. **Use Racksail's words** goes back to the panel's own words.

To tell customers about an incident or planned maintenance, write a **notice**: **Notices → New customer notice**, where the notices are listed with when each was last sent, the command bar's **New customer notice**, or `hosting.notice` in the API. A notice goes to every customer of whoever sends it, or only to those on some plans or some accounts, chosen from those you have, and leaves out suspended and terminated accounts unless asked. **Send**, on the notice's screen, emails it after a preview; the notice keeps when it was sent and to how many accounts.

## Billing systems

### FOSSBilling

Racksail comes with a server manager for [FOSSBilling](https://fossbilling.org), in `integrations/fossbilling` of the repository. Copy `Racksail.php` into FOSSBilling, add the Racksail server there with an [API token](../../security/api-tokens/), and FOSSBilling opens, suspends, unsuspends, cancels and moves accounts between plans as its orders do. Its README explains each step and what each FOSSBilling action does here.

### The provisioning API

Any billing system can open and change accounts with three requests, signed in with an API token:

| Request | What it does |
|---|---|
| `POST /api/v1/hosting/provisioning/accounts` | Opens an account on a plan, by the plan's ID or code, with its owner and where the billing system keeps it, as one change set |
| `GET /api/v1/hosting/provisioning/accounts/{ref}` | Answers with the account's state, plan, usage, owners and where its people sign in |
| `POST /api/v1/hosting/provisioning/accounts/{ref}` | `suspend`, `unsuspend`, `terminate`, `reinstate` or `change_plan` |

`{ref}` is the account's ID, its customer's ID, its short name, or `service:` and the billing system's own reference of the service, such as `service:7781`. Two billing systems may number their services alike, so a service reference finds only the accounts the token may see, and `?system=` narrows it to those one billing system opened, as it named itself in `billing.system`, such as `service:7781?system=fossbilling`. A service reference that more than one account has is refused with `hosting.service_ambiguous` rather than taken to mean any of them.

```sh
curl -X POST https://panel.example.com:8443/api/v1/hosting/provisioning/accounts \
  -H "Authorization: Bearer $RACKSAIL_TOKEN" \
  -H "Idempotency-Key: order-7781" \
  -H "Content-Type: application/json" \
  -d '{"slug": "acme", "name": "Acme", "plan": "business-pro",
       "owner": {"username": "acme", "email": "jo@example.com"},
       "billing": {"system": "mybilling", "service": "7781"}}'
```

Send an `Idempotency-Key` with each request, as [idempotency keys](../../api/overview/#idempotency-keys) describes, so a retry after a network failure opens the account once. The owner signs in with a link the billing system gets with `POST /api/v1/core/users/{id}/link`, or the password it sets with `PUT /api/v1/core/users/{id}/password`. A reseller's token opens accounts as that reseller's customers.

### Billing connections and webhooks

Billing add-ons from the catalog connect billing systems that want to be told what happens to the accounts they bill. Add one under **Settings → Billing → Connect a billing system**: it is told about suspensions, plan changes and limits reached, the hosting events it asks for, and, if you turn on **usage reports**, every account's highest usage of each month when the month ends, for billing by usage. A connection that can't reach its billing system shows in the inbox, and what it couldn't be told is sent again, after 15 minutes and then with pauses that double up to 6 hours, for a week before it is given up; each notice keeps its ID however often it is sent, so the billing system can drop one it got twice. The connection says how many notices it got, how many wait to be sent again and how many were given up.

Anything else can follow the module's events through a signed [webhook](../../api/webhooks/):

| Event | When |
|---|---|
| `hosting.customer.suspended`, `.unsuspended`, `.terminated`, `.reinstated` | An account changed state |
| `hosting.customer.throttled`, `.unthrottled` | An account was slowed down, or put back to full speed |
| `hosting.usage.warning`, `.exceeded`, `.recovered` | An account came close to a limit, went over it, or is back within it |
| `hosting.usage.monthly` | A month ended, with each account's highest usage of each meter |
| `hosting.account.removed` | A terminated account was removed for good |

## Monitoring

With the monitoring module on, every customer's account is one of the services it watches: the CPU, memory, disk traffic and pressure of the account's slice, which everything of the account runs in. The module's own metrics go with it, for the monitoring module to chart and export:

| Metric | What it is |
|---|---|
| `racksail_hosting_accounts` | Accounts with hosting, by `state`: active, suspended or terminated |
| `racksail_hosting_usage`, `racksail_hosting_limit` | What each account uses of a `meter`, and its limit, in the meter's unit |
| `racksail_hosting_over_limit_accounts`, `racksail_hosting_throttled_accounts` | Accounts over a limit, and slowed down |
| `racksail_hosting_usage_rounds_total`, `racksail_hosting_usage_round_seconds` | The rounds that measure every account, and how long the last one took |

The panel's health report has `hosting.usage`, which fails when the rounds stop, since limits aren't kept then.

## Settings

The module's settings are part of its `core.module` resource, which you change like any other: **Edit** on the module's screen under **Panel → Modules**, or `PUT /api/v1/core/modules/{id}`.

| Setting | Default | What it does |
|---|---|---|
| `usageIntervalMinutes` | 15 | How often every account is measured and its limits checked, from 5 minutes to a day |
| `retentionDays` | 30 | How many days a terminated account's data is kept when the termination doesn't say |
| `brandName` | | The name that signs the server's own customers' emails when the server's theme names no brand |
| `supportEmail`, `supportUrl` | | Where the server's own customers get help, which their emails and suspension pages show |
| `noWelcome` | off | Leaves out the welcome email new accounts get |

## Who can do what

The server's admins do everything. Resellers manage their own plans, customers, customer emails and brand, within their allocation, but don't change their allocation or addresses. An account's own people see their plan, limits and usage on the account's **Hosting** tab, and the emails they get, but can't change the plan, suspend or reinstate the account, or give it more. An account's limits come from its plan: only the server's admins give an account limits other than its plan's, and an account of a reseller's never gets more than the reseller's allocation allows. A reseller can undo moving a customer to another plan, changing a plan, or the address a plan dedicates, as any change: the account's limits and address go back with it.

## Moving accounts

An account's plan and its hosting go with it in the account's portable archive, so an account moved to another Racksail server keeps its plan and limits there, under whoever sells it on the new server.

With the [Multi-server](../cluster/) module, an account runs on one server of the cluster and its hosting runs there with it, and goes along when the account moves to another: its disk quota, slowdown and suspension apply on that server, the suspension page is served by that server's edge, and its disk, memory and CPU use and its domains are read there. Bandwidth counts what the edge of every server of the cluster sends for the account, so what its sites served before a move still counts for the month. A round that can't reach a server's edge counts what that edge sent once it reaches it again.

## Hooks

Besides the hook points every kind has, such as `hosting.customer.suspend.validate`, the module adds two:

| Hook point | What hooks get |
|---|---|
| `hosting.usage.measured` | Every measurement of an account, each meter's value with its limit, for observe hooks, such as to bill by usage in a system of your own |
| `hosting.account.remove` | A terminated account whose data retention ended, before Racksail removes it; a validate hook that refuses holds the removal back, as for a legal hold, until the next round |
