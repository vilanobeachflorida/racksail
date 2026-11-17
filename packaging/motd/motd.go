// Package motd holds the script that adds Racksail's status to the message
// SSH logins show, and the getty drop-in that puts the status screen on the
// server's own screen.
package motd

import _ "embed"

// Path is where Debian's pam_motd runs the script from.
const Path = "/etc/update-motd.d/50-racksail"

// Script runs racksail motd at each SSH login.
//
//go:embed 50-racksail
var Script []byte

// ConsoleDropInPath is the drop-in that replaces the first console's login
// prompt with Racksail's status screen.
const ConsoleDropInPath = "/etc/systemd/system/getty@tty1.service.d/racksail-console.conf"

// ConsoleDropIn runs the status screen of the racksail at binary on the
// first console. The other consoles, serial ones included, keep their login
// prompts, which the status screen points to. The screen runs in Racksail's
// own slice, so its memory counts toward what Racksail takes; its menu asks
// for an admin's password before it does anything.
func ConsoleDropIn(binary string) []byte {
	return []byte("# The server's own screen shows Racksail's status and its menu instead of\n" +
		"# a login prompt; Alt+F2 switches to one.\n" +
		"[Service]\n" +
		"ExecStart=\n" +
		"ExecStart=-" + binary + " console\n" +
		"StandardInput=tty\n" +
		"StandardOutput=tty\n" +
		"StandardError=journal\n" +
		"Environment=TERM=linux LANG=C.UTF-8\n" +
		"Slice=racksail.slice\n" +
		"RestartSec=1\n")
}
