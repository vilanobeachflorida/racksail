---
title: "A tour of the panel"
description: "The sidebar, the command bar, the home screen, resources, change previews, undo, jobs and events."
---

The panel is one page with the same frame around every screen.

![The home screen: the sidebar on the left, the search box of the command bar at the top, a suggestion in the attention inbox, the panel's status, quick actions and the latest backups in the recent activity](../../../assets/screenshots/home.png)

## The frame

- **The sidebar** on the left has a row for each module that's on, under headings:
  - **Storage and files:** storage, shares, files and backups
  - **Apps:** the marketplace, containers and virtual machines
  - **Web hosting:** sites, databases, DNS, mail, builds and the hosting business
  - **System:** monitoring, the network, the terminal, automations, the assistant and the rest
  - **People:** accounts, users and the audit log

  Open a row and its other screens show under it, as disks, pools and volumes do under **Storage**. The arrow beside a row shows them without leaving the page you're on. Press a heading to fold it away: the panel remembers that in this browser. Modules that are off don't appear. The button at the left of the top bar hides the sidebar to give a screen more room, and on a phone opens it.
- **The top bar** holds the command bar, the jobs that are running, the appearance menu, help, the power button that [restarts the server or turns it off](../../install/restart/), for who may, and your own menu, and a breadcrumb of where you are. Help lists the keyboard shortcuts, links to this documentation, and searches it from inside the panel with **Search the documentation**: each section it finds opens here. It is the search the assistant uses, there whether the assistant is on or not.
- **The content area** shows the screen you're on.
- **The assistant dock** takes the right third of the window when the assistant module is on. You can resize it, collapse it, or on a phone pull it up from the bottom.

Every screen works with the keyboard alone. <kbd>Tab</kbd> reaches every control, the first <kbd>Tab</kbd> on a page offers **Skip to content**, and focus is always visible. Press <kbd>?</kbd> for the list of shortcuts.

## The command bar

Press <kbd>⌘K</kbd>, or <kbd>Ctrl+K</kbd> on Windows and Linux, from anywhere. Type to:

- go to any screen: "jobs", "events", "webhooks", "settings", and any settings page: "notifications", "certificates"
- find a resource of any kind by its name, address or ID, and **See every result** on the search screen
- start a new resource of any kind you may create: "new webhook"
- run what the resource on screen offers, such as editing it, an action of its kind or deleting it
- open again what you opened recently
- undo the last change you made
- run an action a module offers: "new site", "restart php"
- restart the server or shut it down
- search the documentation, or, when nothing else matches what you typed, search the documentation for it
- ask the assistant a question, when it's on, or use one of its `/` commands

The command bar only offers what your role allows.

![The command bar open over the home screen, with northwind typed in it, finding a customer's account, database, DNS zone, mail domain, mailboxes and sites, with a link to every result](../../../assets/screenshots/command-bar.png)

## Home

The home screen starts with the **attention inbox**: what needs you, most urgent first. A job that failed, a site that stopped working, an alert, package updates waiting, a restart that would finish installing them, a certificate that couldn't be renewed or expires soon, a sign-in that only your password protects while the panel is [on the internet](../../security/public-panel/), and a module that would help, such as storage for disks nothing uses yet. Each item says what happened, with buttons that do something about it: retry the job, undo the change that failed, open the resource, show the log or the events, or read about it.

Items stay until what they're about is fixed. An alert goes once a later event says it's over, such as a disk that's healthy again or a service that works again, or after three days. One problem shows as one item, however many ways Racksail heard of it. You can dismiss one from its menu, and it stays away until it changes, as the same job failing again does, or snooze it for a day or a week. **Show dismissed** lists them again to bring one back. The inbox keeps itself current while you look at it.

Below are the panel's status, which names the health checks that fail and counts those that pass, quick actions, the things to start in the modules that are on, such as a site, a mail domain or a DNS zone, and a new resource of the kinds you may create, and recent activity across the server, a line for each change. The **Events** screen also lists what each change did to each resource.

## Resources

Everything Racksail manages is a resource of some kind: a site, a mailbox, a DNS zone, a webhook. Each kind has screens, which a module may replace with its own:

- **The list** shows every resource you can see, with the columns that matter for the kind and its state. Search it, filter it, sort it and save the result as a view, which the browser you saved it in keeps. Choose several rows to delete them, or to run one of the kind's actions on all of them at once, with the same input for each when the action asks for some.
- **The detail screen** shows the resource's settings and details, its state with the reason for it and the conditions behind it, the **history** of its settings, each version with what it changed and who changed it, and its **events**. Its actions are in the **Actions** menu.
- **The form** creates a resource or changes it, with help under each field, the fields few people need under **Advanced**, and your own labels. A field that refers to another resource lists the ones you can choose. Secret values, such as a webhook's signing secret, are never shown again; leave them empty when editing to keep them. If someone else changes the resource while you have its form open, the form says what they changed, and the panel won't apply your changes over theirs: choose **Load the latest settings** and make yours again.

**Resources** in the command bar lists every kind, grouped by module.

## Change previews

When you save a form, delete something or run an action, you see the **change preview** before anything happens: the fields that change, and what happens on the server, such as downloads with their sizes, services started and ports opened. Contributions from rules and add-ons are labelled with their source. Choose **Apply** to go ahead. If something changed while you looked at the preview, the panel shows you what the change would do now, so you apply what you saw.

![The preview of adding a DNS zone: the zone and the records the DNS module adds to it, each field it sets, the change's risk and the disk it takes](../../../assets/screenshots/change-preview.png)

## Undo

Applied changes run as jobs, and a notification follows each one: how far it got, and how it ended. When it's done, the notification offers **Undo**. You can also undo a change later from the resource's history, from the **Changes** screen, or from the command bar. Undoing something that would delete what the change created shows you its preview first. Undo shows when your role allows what it takes: undoing a creation deletes what was made, and undoing a deletion creates it again.

## Jobs, changes and events

- The **jobs drawer**, from the top bar or <kbd>⌘J</kbd>, shows running and recent jobs with live logs; you can cancel a running job or retry a failed one. **All jobs** opens the jobs screen, with every job and its whole log.
- The **Changes** screen lists every change made through the panel, the API, the `racksail` command and the assistant: who made it, what it touched, how risky it was, and **Undo** while it can be undone. It can also list previews that were never applied, to apply one later. Previews don't keep secret values, so one that carried a secret, such as a webhook's signing secret, can't be applied later; its screen links to the form to make the change again.
- The **Events** screen is the timeline of everything that happened that you can see, newest first and live. Narrow it by how urgent, by kind, by event type, by resource or by time; the address keeps your filters, so you can share the view.

![The Changes screen, listing the changes made to the server, newest first, with who made them and how risky they were](../../../assets/screenshots/changes.png)

## Your settings

**Settings → General** holds your language, the time zone and clock times show in, whether single-key shortcuts such as <kbd>G</kbd> then <kbd>H</kbd> are on (turn them off if they get in the way of speech input or a screen reader), and whether the command bar remembers what you opened. **Settings → Appearance** holds light, dark or the system's choice, high contrast, density, text size and reduced motion, and shows the themes in effect: Racksail's, the server's and your reseller's when there are any, with your choices on top.

![The home screen in the dark appearance, with the attention inbox, the panel's status, quick actions and recent activity](../../../assets/screenshots/home-dark.png)

Once you're signed in, these settings are kept with your account as well as in the browser, so they follow you to every browser you sign in on. What the command bar remembers you opened, and the views you save of lists, stay in each browser. The panel shows your profile's language, unless you choose another one for a browser in **Settings → General**; saving your profile makes that browser follow the profile again.

Your profile holds your password, passkeys and two-factor sign-in, your sessions and API tokens, your SSH keys, and which notifications you get and where.
