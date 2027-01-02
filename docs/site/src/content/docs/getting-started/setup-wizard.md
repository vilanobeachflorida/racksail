---
title: "The setup wizard"
description: "What the first visit to the panel asks: profile, names, network checks, the assistant, backups and notifications."
---

The first time you sign in to the panel after installing, the setup wizard walks you through what a new server needs. It has seven steps, shown down its side. Every change previews what it does before it's made, and you can change any of it later in **Settings** and on the modules' own screens.

On a server that runs from a USB stick, the wizard begins with one step more, **Data**: the pool the server keeps its own data on, or the server to bring back. [Run from a USB stick](../../install/usb-stick/#the-first-start) describes it.

The wizard keeps its progress on the server, so you can leave it with **Continue later** and pick it up on another computer, and a server restored from a backup of itself keeps it too. **Skip this step** moves on without changing anything. Until the wizard is finished, the home screen offers it with how many steps are done. It's for the server's admins: people without the `core.setup.read` permission don't see it.

Each step marked done or skipped, and finishing the wizard, is kept in the audit log with who did it. Skipping a step and finishing the wizard also show on the **Events** screen, as `core.setup.step_skipped` and `core.setup.finished`, so a notification channel or an automation can follow them: a skipped backups step, say.

## Profile

Choose what the server is for. A profile is a set of modules to turn on; you can turn any module on or off later.

| Profile | Modules turned on |
|---|---|
| All-in-one | Network, web hosting, hosting business, databases, DNS, mail, containers, VMs (when the hardware supports them), storage, shares, marketplace, backups, monitoring, files, performance, automations |
| Web hosting | Network, web hosting, hosting business, databases, DNS, mail, marketplace, backups, monitoring, files, performance, automations |
| Home server | Network, storage, shares, containers, VMs (when supported), home extras, marketplace, backups, monitoring, files, automations |
| Virtualization host | Network, VMs, containers, storage, backups, monitoring, files |
| Mail server | Network, mail, DNS, backups, monitoring |
| DNS server | Network, DNS, backups, monitoring |
| Minimal | Network |

The assistant, migration, multi-server, builder and security scanning are in no profile. The assistant has a step of its own below, the builder turns itself on when a catalog item needs a custom build, and you turn the others on in **Settings → Modules** when you need them, as you can any module. Home extras come only with the Home server profile. Turning a module on installs nothing yet: software comes the first time something needs it.

## Names

Give the server its fully qualified name, such as `panel.example.com`. The mail it sends and its own certificate use it. A server with no sites, mail or domains, such as a home server, can have a short name instead, such as `tower`, which the computers in your network find it by.

As you type a full name, the wizard looks the name up and says whether it points at this server, partly elsewhere, somewhere else or nowhere yet, with the record to create where the domain's DNS is hosted: such as an `A` record for `panel.example.com` with the server's address.

When the DNS module is on, the wizard also sets the name servers the server's domains delegate to, and looks each one up the same way: the ones saved before, or `ns1` and `ns2` of the domain to begin with, which follow the name as you type it until you change one. Each should point at this server: at your registrar, give them host records, also called glue records, with its address.

**Preview and save** saves what you changed, the name first and then the name servers, each with its own preview, and moves on once the last is applied. With nothing changed, **Keep this name**, or **Keep these names** with the DNS module on, moves on.

## Network

How the internet sees the server:

- **Its public address.** When the address is on the server itself, there's nothing to do. Behind NAT, as many home and some cloud servers are, the wizard shows the public address it found and the ports to forward to the server, each with what serves it, as the server's firewall opens them for what is on: the panel's own port (8443 unless `racksail.toml` names another), 80 and 443 for the web, 25, 465, 587, 143, 993 and 4190 for mail, 53 for DNS, and so on. Forward the panel's port to sign in from elsewhere, once your sign-in has [a second step](../../security/public-panel/#before-you-let-people-in). SSH's port isn't among them: forward it too only if you mean to reach SSH from the internet. Behind a provider's shared address (carrier-grade NAT), nothing outside can reach the server, and the wizard says so.
- **Its IPv6 address**, if it has one. A server works without one.
- **Outgoing mail on port 25.** Many providers block it until asked; the wizard says when it's blocked, and what happened when it tried.
- **Reverse DNS** of each public address, compared with the server's name. Mail servers check it before they take mail, and only the provider of the address can set it.

**Check again** runs the checks afresh, such as after you've changed a record or your provider opened port 25.

## Assistant

The assistant is a module of its own: turn it on here, or skip the step. The wizard says which size of local model the server's memory suits, as the assistant's [model picker](../../modules/ai/#the-model-picker) recommends it, and lists the local models the catalogs offer, with how much memory each needs, and picks to begin with the largest one that needs at most half the server's memory. Models that need more memory than the server has can't be chosen. Accept the model's license, and the wizard downloads it.

A server with too little memory for any local model can connect a provider in the assistant's settings instead, and when no catalog that is on offers local models, the wizard leads to those settings and to the catalogs. Catalogs are only fetched while the marketplace is on, so with it off the wizard says so and offers to turn it on instead of leading to the catalogs, and lists the models as soon as their catalogs are fetched. Once a provider is connected, **Continue** goes on without a local model. With a Claude subscription, set up [the assistant terminal](../../modules/ai/#the-assistant-terminal) after the wizard.

## Backups

Turn the backups module on, then:

1. **Make the backup key.** Backups are encrypted with it, and restoring a server whose panel is gone needs it. The wizard shows it **once**: write it down or keep it in a password manager, away from the server. Then type it back, so nobody keeps a key they never saved. Making the key may ask you to confirm your password first.
2. **Choose where backups go**: a disk of this server, an SFTP server, a rest-server, object storage such as S3 or Backblaze B2, or storage an add-on connects. The form asks only for what the place you choose needs, keeps its password or key apart from its settings, and shows under each field what the panel couldn't take. For an SFTP server, read its keys and compare the fingerprint with what the server's owner says before you keep one. Backups are encrypted with the key before they go anywhere, so the wizard asks for a destination once the key is kept.

**Continue** waits until there are both.

If the server was installed with **Restore a server from its backup**, the wizard says so at its top. The restore starts once the backups module is on, from a profile that has it or in this step, and the wizard shows whether it's still waiting or why it didn't start.

## Notifications

Choose where alerts go, such as failed backups, expiring certificates and full disks: email, a webhook, Matrix, ntfy, Telegram, Discord or Slack, with the same form as the notification settings. Leave **Events** empty for the panel's alerts, or type patterns of event types to choose for yourself (see [Notifications](../../notifications/)). Then send a test through each channel, so a mistyped address shows now rather than at the first alert.

## Get started

The wizard ends with a first thing to set up for each module the profile turned on: create a hosting plan, create a site, add a mail domain, add a DNS zone, create a virtual machine or install an app from the marketplace. Sites, mail domains, databases and apps belong to an account, so where any of them is on, **Open an account** comes first. With the hosting business on, as in All-in-one and Web hosting, an account opens on a plan, so **Create a hosting plan** comes before it, and **Open an account** opens one with its hosting on the customers' screen, as the panel's other screens do then. Where sites, mail or DNS are on, **Start a migration** moves accounts from another panel or server; migration is off in every profile, so until you turn it on the choice leads to its screen, which offers to. With none of these modules on, as with Minimal, the wizard offers to choose modules instead. **Finish setup** closes the wizard and takes you home.
