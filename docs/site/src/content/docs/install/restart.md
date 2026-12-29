---
title: "Restarting and shutting down"
description: "How to restart a server or turn it off from the panel, what that breaks into, and how to turn it on again."
---

The power button at the top right of the panel restarts the server and turns it off. On a phone, both are in the menu under your initials. They're also in **Settings → Restart or shut down**, which says when the server started, and in the command bar: type "restart" or "shut down".

Either way you see the [change preview](../../getting-started/panel-tour/#change-previews) first, and nothing happens until you choose **Apply** and confirm it. The preview names the work under way that stopping the server breaks into, and what becomes of each piece:

- **Goes on by itself once the server is back**: the first build of a pool's parity, a disk's rebuild, or a backup
- **Stops, and goes on at its next scheduled time**: a scrub, or bringing a pool's parity up to date
- **Is cut short, and has to be started again**: a disk's burn-in test, or an app that is being installed
- **Stays off once the server is back, until someone starts it**: a virtual machine that runs now and isn't set to [start with the server](../../modules/vms/#starting-with-the-server)

Sites, apps, shares and virtual machines stop in order, so what they write is safe, and everything else that was running starts again with the server. The page waits for the server and opens the panel again once it's back, which takes a few minutes.

## When it's refused

- **While packages are being installed or updated.** Stopping then could leave the system half updated. Try again when it's done, usually a few minutes later.
- **Right after Racksail was updated.** The server stays on until the new release has shown that it works, or the one before is back, which takes a few minutes.
- **Right after a server that runs from a [USB stick](../usb-stick/) started a new system image.** It stays on until the image has shown that it works, usually within ten minutes, since the next start would bring back the one before.
- **When the USB stick isn't plugged in**, on a server that [runs from one](../usb-stick/). It couldn't start again without it. Such a server can still be shut down.

## Turning it on again

A server that is shut down stays off until someone turns it on. Press its power button, or for a virtual server, start it where you rent it or in the program that runs it. A server whose firmware is set to start when the power comes back also starts when you unplug it and plug it in again.

It's off, and safe to unplug, once its power light is out.

## Who may do it

Restarting needs the permission `core.server.restart` and shutting down `core.server.shut_down`, which the server's admins have. Resellers' and accounts' roles never have either. Both are in the audit log, with who did it.

## Elsewhere

- [The console](../console/), on the server's own screen, has **Restart** and **Shut down** in its menu, for when the panel doesn't answer.
- The `racksail` command has `racksail server restart` and `racksail server shut-down`, which take the server's ID from `racksail server list`. Add `--dry-run` to see what it would break into.
- An [automation](../../modules/automations/) can restart the server on a schedule or shut it down when something happens.
- Updates restart the server by themselves only when [the update settings](../updates/) allow it, at the reboot time set there. It's in UTC.
