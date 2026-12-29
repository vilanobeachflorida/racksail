---
title: "The console"
description: "The status screen and the menu on the server's own screen, and the SSH login message."
---

A Racksail server's own screen shows a status screen instead of a login prompt. It's what you see on a monitor plugged into the server, in a virtual machine's console, or through IPMI. The other consoles, serial ones included, keep their login prompts: <kbd>Alt</kbd>+<kbd>F2</kbd> switches to one.

The first console runs it through a systemd drop-in, `getty@tty1.service.d/racksail-console.conf`: in `/usr/local/lib/systemd/system` on a server the installer image or the install script set up, and in `/usr/lib/systemd/system` from the Debian package. Racksail keeps it up to date: the package with each upgrade, and otherwise the status screen itself each time it starts after an update. The package restarts the first console after its first install and after an upgrade that changed the drop-in, but never while a session is open there, such as the shell the menu opens, which may be running the upgrade itself; the console then takes the new drop-in when it next starts. To change it, or to have a login prompt back, add a drop-in of your own in `/etc/systemd/system/getty@tty1.service.d/`, which takes precedence.

## The status screen

- **The panel's address**, such as `https://203.0.113.10:8443`, with a QR code that opens it on your phone, and the server's other addresses beneath it
- **The setup code**, while the panel has no admin yet: the panel asks for it when you make its first admin
- **Racksail's services**: the agent, the panel and the edge, each running, ready (started on the first connection) or not running, with the reason

It updates every few seconds on its own, so it's the first place to look when the panel doesn't answer. When the server has no network address, it says so instead of showing one.

A server that runs from a [USB stick](../usb-stick/#the-pool-with-the-data-isnt-there) and waits for the pool with its data says here which disks are missing, and shows the code the panel's address asks for.

The status screen, the menu and the login message speak the server's language, the one it was installed in, which `LANG` names in `/etc/default/locale`, wherever there's a translation, and English otherwise.

## The menu

Press <kbd>Enter</kbd> on the status screen to open the menu. It asks for the Linux login and password of one of the server's admins, a member of its `sudo` group, such as the admin the installer made. Three wrong passwords are free; after that each one doubles the wait before the next try, up to five minutes. The screen doesn't say whether the login or the password was wrong.

| Item | What it does |
|---|---|
| Network | Changes the server's uplink: the port, DHCP or a static address, IPv6 and a VLAN. The change is kept only if you press <kbd>Enter</kbd> within a minute, once you've checked the server can still be reached; otherwise the old network comes back on its own. <kbd>Esc</kbd> puts it back at once |
| Reset a panel password | Makes a sign-in link with which a panel user chooses a new password, with a QR code of it when the screen has room. It lifts a lockout, can remove the user's second sign-in steps too, and works once, for a limited time |
| Shell | A shell as the admin who signed in, not as root: `sudo` gives root |
| Safe mode | Stops every add-on within seconds, after asking, for an add-on that keeps the panel from working. The menu shows when it's on |
| Restart | Restarts the server, after asking. [The panel does too](../restart/), and says first what that breaks into |
| Shut down | Turns the server off, after asking |
| Sign out | Closes the menu and shows the status screen |

The agent, not the screen, keeps the minute a network change has: the old network comes back when it runs out whatever happens at the console, even when the console restarts or stops. Until then the status screen says whose change is waiting and until when, and the next admin to sign in goes straight to keeping it or putting the old network back.

The menu closes by itself after five minutes without a key pressed. What an admin does in it is recorded in the panel's audit log under their Linux login, because whoever stands at the console shouldn't be able to change the server unseen. Sign-in links and those records come from the panel, so the panel's health report says when it stops answering the console (`console_requests`), and when the status screen itself stopped and systemd no longer starts it (`console`). The panel also reports `racksail_console_requests_serving`, `racksail_console_requests_answered_total`, `racksail_console_requests_dropped_total` for requests found after the console stopped waiting, and `racksail_console_running`.

Safe mode also comes on from the `racksail.safe_mode` boot option, for an add-on that keeps the panel from starting, and by itself when an add-on keeps crashing as it starts. Turn it off again in the panel, or with `sudo racksail safe-mode off`.

## Over SSH

When you sign in over SSH, the login message shows the same status as text, beside the small Racksail mark: the server's name and Racksail's version, the panel's addresses and the services, with anything that needs attention below them, such as a service that isn't running with the command that says why.

```text
        █▄         web1 runs Racksail 1.2.3.
      ▄ ███▄
     ██ ████▄      The panel:
   ▄██▀ █████▄       https://203.0.113.10:8443
      ▄▄▄▄▄▄▄▄▄      https://[2001:db8::10]:8443
  ▀▀▀▀▀▀▀▀▀███▀
 ▄▀▀▀▀▀▀█▄▄▄▄▄     Services:
                     Agent  running
                     Panel  ready, starts on the first connection
                     Edge   ready, starts on the first connection
```

The login message is written without a terminal, so the mark has no color in it.

`racksail motd` shows the same message at any time, with the mark in color in a terminal that has it.

The menu's sign-in link has a command of its own for a shell: `sudo racksail console reset-password ada` asks the panel for the link with which `ada` chooses a new password, and writes it with the time it stops working. Like the menu's, it works once and lifts a lockout, and `--remove-two-factor` also removes the user's second sign-in steps. It takes root, as the menu takes one of the server's admins, and the panel's audit log records it under the login that ran `sudo`. An admin the installer made with only SSH keys has no password for the menu or the panel, so this is how they choose their first panel password.
