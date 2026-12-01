// Package motd holds the script that adds Racksail's status to the message
// SSH logins show, and the getty drop-in that puts the status screen on the
// server's own screen.
package motd

import (
	_ "embed"
	"path"
	"strings"
)

// Path is where Debian's pam_motd runs the script from.
const Path = "/etc/update-motd.d/50-racksail"

// Script runs racksail motd at each SSH login.
//
//go:embed 50-racksail
var Script []byte

// ConsoleDropInPath is the drop-in that replaces the first console's login
// prompt with Racksail's status screen on servers the installer image or
// the install script set up. It is kept with their other local files, such
// as /usr/local/bin/racksail, and brought up to date by the console when it
// starts after an update, while /etc stays for administrators' own
// drop-ins, which override it. The Debian package ships the same file in
// /usr/lib/systemd/system, and refuses to install where this one is.
const ConsoleDropInPath = "/usr/local/lib/systemd/system/getty@tty1.service.d/racksail-console.conf"

// ConsoleUnit is the first console's unit, which the drop-in has show the
// status screen.
const ConsoleUnit = "getty@tty1.service"

// consoleCommand is how the drop-in's ExecStart line ends.
const consoleCommand = " console"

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
		"ExecStart=-" + binary + consoleCommand + "\n" +
		"StandardInput=tty\n" +
		"StandardOutput=tty\n" +
		"StandardError=journal\n" +
		"Environment=TERM=linux LANG=C.UTF-8\n" +
		"Slice=racksail.slice\n" +
		"RestartSec=1\n")
}

// ConsoleBinary reads which racksail binary a console drop-in runs, so the
// drop-in can be written again for the same one; false when it doesn't run
// racksail console as ConsoleDropIn writes it.
func ConsoleBinary(dropIn []byte) (string, bool) {
	for _, line := range strings.Split(string(dropIn), "\n") {
		rest, ok := strings.CutPrefix(line, "ExecStart=-")
		if !ok {
			continue
		}
		binary, ok := strings.CutSuffix(rest, consoleCommand)
		if ok && path.IsAbs(binary) && path.Clean(binary) == binary && !strings.ContainsAny(binary, " \t") {
			return binary, true
		}
	}
	return "", false
}
