package system

import (
	"slices"
	"strings"
)

// HostsFile is the file the fully qualified name is set in, as Debian's
// installer does: 127.0.1.1 followed by the full name and the host name.
const HostsFile = "/etc/hosts"

// HostsMarker ends the line Racksail keeps, so it finds it again.
const HostsMarker = "# racksail"

// RenderHosts sets the server's names in a hosts file: Racksail's line for
// 127.0.1.1 replaces any other line for that address, and every other line
// stays as it was. Without a full name the line names the host name alone.
func RenderHosts(current []byte, hostname, fqdn string) []byte {
	names := hostname
	if fqdn != "" && fqdn != hostname {
		names = fqdn + " " + hostname
	}
	line := "127.0.1.1\t" + names + "\t" + HostsMarker
	var out []string
	placed := false
	for _, l := range strings.Split(strings.TrimRight(string(current), "\n"), "\n") {
		fields := strings.Fields(l)
		if len(fields) > 0 && fields[0] == "127.0.1.1" {
			if !placed {
				out = append(out, line)
				placed = true
			}
			continue
		}
		if l == "" && len(out) == 0 {
			continue
		}
		out = append(out, l)
	}
	if !placed {
		// After the localhost lines, as the installer writes it.
		at := 0
		for i, l := range out {
			if f := strings.Fields(l); len(f) > 0 && (f[0] == "127.0.0.1" || f[0] == "::1") {
				at = i + 1
				break
			}
		}
		out = slices.Insert(out, at, line)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}
