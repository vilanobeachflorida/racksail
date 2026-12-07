---
title: "Install from a browser"
description: "Drive the installer from another computer with a one-time code."
---

When the server's screen is hard to reach, or you'd rather type on your own computer, the installer can be driven from a browser. It asks the same questions as on the screen, and installs the same way.

## Start it

1. Boot the server from the [ISO](../iso/). Its network must come up; DHCP is enough.
2. On the installer's **Welcome** screen, choose **Install from a browser**.
3. The screen, and the serial console, show the installer's address, such as `https://192.0.2.20`, a **one-time code** such as `K7QM-W2XD`, and the **fingerprint** of the installer's certificate.
4. Open the address on a computer on the same network and sign in with the code.

Your browser warns that the certificate isn't trusted: the installer made it a moment ago, and nothing has vouched for it yet. Compare the fingerprint the browser shows for it with the one on the server's screen, and go ahead only if they match. A different fingerprint means something between you and the server answered instead.

The page speaks your browser's language, wherever the installer has a translation, and offers the language chosen on the server's screen for the installed server; the screen keeps its own. While you work in the browser, the server's screen follows along: which address signed in, wrong codes tried, and the install's steps as they run. <kbd>Esc</kbd> on the server's screen stops the browser mode and goes back to the **Welcome** screen.

## The one-time code

Type the code in any case, with or without its dash. It has no `0`, `1`, `I` or `O`, so none of its characters can be taken for another. The code is the only way in, and it signs in one browser. Once a browser has used it, the code is gone, and that browser stays signed in for up to twelve hours. Another browser that tries it is told someone else signed in; for a new code, stop the browser mode on the server's screen and start it again.

Wrong codes are limited: five from one address, and twenty in all, after which the installer refuses every code until the browser mode is started again from the server's screen. The code is only ever shown on the server's own consoles, so someone who can reach the address but not the screen can't sign in.

Use browser mode on a network you trust. The installer's address answers anything on that network until the browser mode stops or the install finishes.

## When something fails

The browser shows which step failed and why, with the same choices as the screen: try again, export the log to a USB stick plugged into the server, or change the answers.

## When it's done

The browser says Racksail is installed, and can restart or shut down the server. Remove the USB stick and restart; once the server is up, its screen shows the panel's address. Sign in there as the admin you gave the installer, and the panel opens the [setup wizard](../../getting-started/setup-wizard/).
