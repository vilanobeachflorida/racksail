---
title: "Automations"
description: "Workflows that run on a schedule, on events, from a signed webhook or by hand, with approvals, previews and a full history."
---

The automations module runs workflows for you. A workflow has triggers, which start a run, and steps, which the run takes one after another: actions on the panel's resources, reads, conditions, waits, approvals, notifications and recipe runs. Every change a step makes goes through the change pipeline like a change made on a screen, so it's previewed, recorded and can be undone, and every run is in the audit log.

The module runs inside the panel and installs nothing on the server. It works with whatever modules are on: a step can take any action the panel offers. With the assistant module on, you can describe a workflow in plain words and have it drafted for you, and with the marketplace on, you can start from a template.

## Making a workflow

**Automations → New automation** opens the step editor. Give the workflow a name, choose where it belongs when you may add workflows in more than one place, among the server, the resellers and the accounts your access reaches, and then:

- **Triggers**: what starts a run, described below. A workflow can always be run by hand as well.
- **Inputs and variables**: the values a run asks for when someone starts it, and values worked out when a run starts. An input can be text, a number, a yes or no, or a resource of a kind you name, which is chosen from a list.
- **Steps**: added with the buttons under the list, reordered with the arrows, and each set up in its own card.
- **How it runs**: who is responsible for its runs, what they may do, how many may run at once, how long a run may take and who hears when one fails.

**Preview and add** checks every step, expression and schedule before anything is saved, and shows the change. A workflow with a mistake isn't saved; the preview says which field is wrong and why. Editing a workflow later works the same way, from **Edit steps** on its page.

Workflows are resources like any other, so the API, the command line and the assistant make and change them too, as `automations.workflow` resources.

### Describing it in plain words

With the assistant module on, the automations screen has a box to describe what should happen and when, such as *every night at 2, optimise the shop's database, and email me if it fails*. The assistant drafts the workflow with the panel's own actions as its steps and only the permissions they need, previews it and shows it to you, and saves it only once you agree. Nothing is saved without that preview.

### Templates

With the marketplace on, the automations screen lists the workflow templates the catalogs offer. Choosing one opens it in the marketplace, which asks for what it needs, such as the database to optimise or the address to email, and installs the workflow. The official catalog has:

| Template | What it does |
|---|---|
| Staged WordPress updates | Every week, copies production to its staging site, updates WordPress, its plugins and its themes there and checks its files, then asks you to approve pushing the files to production and updates production's database |
| Uptime alerts | Emails you when a site is found unreachable, at most once every ten minutes |
| Monthly restore test | On the first of each month, asks you to approve a check of a backup destination, then checks it and test-restores its newest backup |
| Certificate watch | Every morning, emails you the certificates that HTTPS and TLS checks saw, or that the panel keeps for services such as mail, which expire within the days you choose |
| Weekly database optimisation | Optimises a database every week at the hour you choose, tries again after ten minutes, and emails you when it still fails |
| Backup failure alerts | Emails you when a backup fails or only partly works, a repository check or restore test fails, or a copy to a standby doesn't arrive |

Installed templates are ordinary workflows: change them in the step editor like any other.

## Triggers

- **By hand**: someone presses **Run now**, or takes the workflow's `run` action through the API or the command line. Every workflow can be run by hand.
- **Schedule**: cron's five fields, minute, hour, day of the month, month and day of the week, such as `0 6 * * 1-5` for 6 in the morning on weekdays. Names such as `mon` and `jan`, ranges, steps such as `*/15` and lists work, as do `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly` and `@every 15m`, which is at least a minute. A time zone such as `Europe/Madrid` can be given; schedules without one run in UTC. On the night a clock moves forward, a time the clock skips, such as 2:30, fires the next day. On the night it goes back, a time the clock shows twice, such as 1:30, fires the first time only, while a schedule whose minute or hour starts with `*`, such as `*/15 * * * *` or `@hourly`, fires through both hours as through any other. A schedule missed while the panel was down fires once when it's back, not once for each time it missed. A workflow that restarts the server or shuts it down doesn't make up for what it missed: when the server was off at that time, or the panel down for more than ten minutes, the run is skipped and says so. Otherwise a server that was to shut down at night would do so as soon as you turn it on in the morning. The workflow's page shows when each schedule runs next.
- **Event**: events on the panel's timeline, by type, such as `backups.run.failed`; `*` stands for one part, so `backups.*.failed` matches every backup failure. A minimum severity and a filter narrow it down: the filter is an expression over `event`, such as `event.subject == "site_01..."`. A workflow never starts on events about itself or caused by its own runs, and events start at most as many runs of one workflow in a minute as the module's settings allow, so workflows that set each other off stay bounded. Events from before the server started again don't restart it or shut it down either.
- **Webhook**: an address anything can post to. The address carries a signature, which is the credential: whoever has it can start runs. So a webhook has no address until someone who may change the workflow presses **Make an address** on the workflow's page, which previews the change and then shows the address once, to copy. The panel never shows it again, not to you and not to anyone who can read the workflow; when it's lost or leaked, **Make a new address**, and the old one stops working once the change is applied. Each post starts a run and is answered with `202 Accepted` and the run's ID. The body is in the run as `trigger.data.body`, parsed when it's JSON, and `trigger.data.headers` has its `contentType`, its `userAgent` and, as `event`, its `X-Event-Type` header. Bodies over the module's limit are refused.

```sh
curl -X POST -H 'Content-Type: application/json' \
  -d '{"ref": "refs/heads/main"}' \
  'https://panel.example.com/api/v1/automations/webhooks/auwf_01.../push?signature=...'
```

## Steps

| Step | What it does |
|---|---|
| Action | Adds, changes or removes a resource, or takes one of its actions, such as a site's deploy or a database's optimize. A change merges the settings given into the resource's current ones. The step waits until its change set is applied; its result names the change set and the resource, with what the action returned |
| Read | Reads one resource, or a kind's resources with the labels given, for later steps to look at: those the workflow may read, up to a limit, 100 unless set otherwise |
| Condition | Goes on when an expression holds. Otherwise it ends the run, fails it, or goes on anyway, as you choose; when it holds, it can skip ahead to a later step |
| Wait | Waits for a while, such as `10m` or `1d`, until a time, or until an expression holds, checked again and again up to a limit |
| Approval | Asks people to approve or reject the run before it goes on, with a message. Only the people it names may decide, or anyone allowed to approve when it names nobody; the editor offers them by name from the users you may see. The run fails when nobody decides in time, a day unless set otherwise |
| Notify | Sends a notification to people, email addresses or notification channels, with a title, a message and a severity; the editor offers people and channels by name. See [Who a workflow tells](#who-a-workflow-tells) |
| Recipe | Runs a recipe from a catalog or a module, with its inputs, as installing it would |

Each step also has, under **When it runs, retries and time limits**:

- **Only if**: an expression; the step is skipped when it's false.
- **Then set variables**: variables to set once the step is done, from its result.
- **Tries** and **seconds before trying again**: a step that fails is tried again, waiting twice as long each time, before the run fails.
- **A time limit**, waiting included.
- **Go on when it fails**: the run carries on to the next step rather than failing.

### Expressions

Text fields may hold expressions between `{{` and `}}`, written in CEL, such as `{{ inputs.site }}` or `{{ steps.check.result.status == 200 ? "up" : "down" }}`. Conditions, filters and **Only if** are expressions without the braces. A field that is one expression keeps its value's type, so `{{ inputs.count + 1 }}` is a number. Expressions read:

| Name | What it holds |
|---|---|
| `inputs` | The run's inputs |
| `vars` | The workflow's variables, as steps have set them |
| `steps.<id>` | An earlier step's `state`, `result`, `error` and `changeSet` |
| `trigger` | What started the run: its `type`, `id`, who started it as `by`, and `data` |
| `event` | The event that started the run, with its `type`, `message`, `subject`, `kind`, `severity`, `time` and `data`; `null` for a run that didn't start from an event |
| `run`, `workflow`, `now` | The run's ID and whether it is a dry run, the workflow's ID and name, and the time |

Expressions are checked when the workflow is saved, and a run can't spend unbounded time on one.

## What runs act as

A run never acts as the person who made the workflow, nor as whoever started it. It acts as the workflow's own identity, inside what the workflow belongs to, with the permissions given under **How it runs**, such as `web.site.deploy` or `databases.*`, besides reading. Nobody can give a workflow permissions they don't have themselves: the preview refuses it. Nor can anyone change what its runs do, its steps, triggers, inputs or variables, unless they could give it its permissions; pausing, resuming or renaming it, or changing who hears of failures, needs only the permission to change workflows. An action step can do no more than the same change sent through the API with those permissions: it can't set the labels Racksail sets itself, change what Racksail keeps for something else, such as the publication of an app's web interface, or say where a database server keeps its replica. Each change a run makes is recorded with the workflow as its actor, and the audit log has every run, how it ended and what started it.

A run keeps the identity it started with. Changing the workflow's permissions doesn't widen what its queued and waiting runs may do: each of their steps acts with the permissions the run started with, narrowed to those the workflow has now, so a permission taken away applies to them at once.

Each workflow names a person responsible for its runs, `identity.owner` in the API, shown on its page and chosen under **How it runs**. It's whoever adds the workflow unless they name someone else, and changes made later keep it, whoever makes them; a change can name someone else, but not leave the workflow without anyone. You can name yourself, or someone you may manage, whose access you could give, who may see the workflow; the preview refuses anyone else. The audit log names that person beside the workflow for each change its runs make. Being named lends a run nothing: it reads no more of their user than the workflow's own permissions allow, as it reads anyone else's.

Steps can't approve, reject or cancel runs, and no run decides an approval, not even one that names the person responsible for it: decisions are for people.

## Running it

**Run now** asks for the run's inputs, with a list of the resources of its kind for a resource input, those of the account for an account's workflow, and whether to only preview it, with **Preview only**. Once the run has started, **Open the run** goes to its page. A preview goes through every step and sends no notification: each action step's preview shows what it would do, and nothing changes. Try a new workflow with a preview first.

**Runs at once** limits how many runs of the workflow go on at the same time, waiting ones included; a run past the limit waits for its turn, or is skipped, as you choose. The module's settings limit how many runs go on across every workflow, and a run past that limit waits for its turn too. A run waiting for its turn is queued, and its page says so. **Time limit for a run** bounds a whole run, waits and approvals included, a day unless set otherwise.

**Pause** stops the workflow's triggers until **Resume**; a paused workflow can't be run by hand either. Schedules pass while it is paused: on **Resume**, each one waits for its next time rather than making up for the times it missed.

## Run history

Each workflow's page lists its runs, and **Automations → Run history** lists every run you may see, newest first, with a filter by state; **Show older runs** under the list goes further back. The home screen's automations card says how many runs wait for approval and how many failed in the last day, counted over every run, however many there are. A run's page shows what started it, each step's state, how long it took, how many tries it needed, what it logged, its result and a link to its change set, and the run's inputs and variables. Runs waiting for approval are listed at the top of the automations screen, the newest 50 with how many more wait, and approved or rejected from the run's page, with a comment kept with the decision. **Cancel run** stops a run before its next step; what its finished steps changed stays, and each change can be undone from its change set.

A run reads with the workflow's identity, which may read everything where the workflow belongs, so its steps' results, its variables, what its trigger handed it and whatever its expressions put into words, such as an approval's message or a notification's title, can hold what you may not read. Someone who may see the workflow but not all of that sees how each step went, what it logged and why it failed, without those: log lines leave out what expressions gave them, and they see an approval's message only when they may decide it. The run's page says when something is left out. Why a step failed never quotes what an expression gave; the log line beside it does, for those who may see it.

The module's settings say for how many days the history of runs that ended is kept, and how many runs that ended each workflow keeps at most, older ones going first. Runs that haven't ended are kept, however old.

Deleting a workflow cancels its runs that haven't ended and keeps its run history, which lists of runs leave out while the workflow is gone, for as long as the settings keep history. Undoing the deletion brings the workflow back with its runs; its schedules start counting again rather than making up for the time it was gone.

### Failure alerts

**When a run fails, tell** names who hears about failed runs: people, email addresses or notification channels. The message says why it failed and links to the run. Failed previews tell nobody. Failures are also on the event timeline as `automations.run.failed`, which notification rules and other workflows can follow.

### Who a workflow tells

A notification says what the workflow's author wrote and links to the run, so a workflow tells only people who may see it:

- **People** must be allowed to see the workflow, and the approvers an approval step names must be allowed to approve its runs.
- **Email addresses** in a server workflow can be any address. An account's workflow emails only its own people who may see it, by the address on their user. A reseller's workflow tells people, who get it by their notification settings, rather than addresses.
- **Notification channels** are the server's, so only the server's own workflows use them.

Saving a workflow refuses a recipient it may not tell, with why; a change checks the recipients it adds, and the approvers it asks, and not those named before, so pausing a workflow isn't held up by someone whose access changed since. People's access changes, so each message is checked again as a run sends it: someone who may no longer see the workflow isn't told, the step's log says so, and a notify step that told nobody fails.

## Import and export

**Export as YAML** on a workflow's page downloads it as a file. **Automations → Import** takes such a file back, from this panel or another, and shows the change before anything is saved; a workflow of the same name where it goes is updated rather than added twice, and keeps its webhooks' addresses. Webhook addresses aren't exported, so a workflow imported anew has none until you make them on its page. Nor is the person responsible for its runs: an import that updates a workflow keeps the person it names, and a workflow imported anew names whoever imports it. From a terminal, `racksail automations workflow export ID > workflow.yaml` saves the file, and `racksail automations workflow import --scope server --set-file yaml=workflow.yaml` brings it back.

```yaml
# A Racksail workflow.
format: 1
kind: automations.workflow
workflow:
  name: Nightly optimise
  triggers:
    - {id: nightly, type: schedule, schedule: "0 2 * * *"}
  identity: {permissions: [databases.database.optimize]}
  onFailure: [{email: ops@example.com}]
  steps:
    - id: optimize
      type: action
      action: {kind: databases.database, op: action, resource: db_01..., name: optimize}
      retry: {attempts: 2, delaySeconds: 600}
```

## Settings

The module's settings are part of its `core.module` resource, which you change like any other: **Edit** on the module's screen under **Panel → Modules**, or `PUT /api/v1/core/modules/{id}`.

| Setting | What it does |
|---|---|
| `maxRunning` | How many runs may go on at once across every workflow, waiting ones included, from 1 to 100; more wait for their turn. 10 unless changed |
| `keepDays` | How long the history of runs that ended is kept, from 1 to 365 days; 30 unless changed |
| `keepRuns` | How many runs that ended each workflow keeps at most, from 10 to 100000; older ones go first, however few days old. 1000 unless changed |
| `eventsPerMinute` | How many runs events may start for one workflow in a minute, from 1 to 600; 30 unless changed |
| `webhooksPerMinute` | How many deliveries one workflow's webhooks take in a minute, from 1 to 600; 60 unless changed. More are answered with 429 Too Many Requests |
| `webhookKB` | The largest body a webhook takes, in KB, up to 4096; 256 unless changed |
| `queueLimit` | How many runs of one workflow may wait in the queue, from 1 to 1000; 100 unless changed. Past it, new runs are refused, and webhook deliveries are answered with 429, until the queue drains |

## Health, metrics and events

The module's health check says whether runs are being moved on, and warns when a run has been due for more than ten minutes without moving. Its metrics give the number of workflows, active and paused, the runs going on by state, the runs waiting for approval, and the runs that ended in the last day by how they ended. It sends events when a run starts, succeeds, fails, is canceled or skipped, and when an approval is asked for or expires without a decision. An approval's events name the run, the workflow, the step and who may decide, and leave out what the step asks, which the run's page shows only to those allowed to see it.

## For add-ons

Two hook points let add-ons take part in runs. `automations.run.before` runs before a run is recorded, with the workflow, what started it and whether it is a dry run; a validate hook can hold the run back, such as during a maintenance window, and the run is recorded as skipped. `automations.run.after` runs once a run ended, with how it ended and why. Changes runs make reach the hook points of the kinds they change, as every change does.

## Turning the module off

Turning the module off stops every trigger and pauses runs where they are, and keeps the workflows and their history. Webhooks stop answering while it is off, as if they didn't exist, and nothing can start a run. Turning it on again carries on the runs that were going on; schedules missed meanwhile fire once, and events that happened meanwhile don't start runs. Removing the module deletes the workflows and the run history, that of workflows deleted before included, unless you choose to keep them.
