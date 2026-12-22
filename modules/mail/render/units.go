package render

import (
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// The systemd units of the mail service and of webmail.

// Names of the units.
const (
	AuthService = "racksail-mail-auth.service"
	// WebmailBase names webmail's socket, wake proxy and PHP service.
	WebmailBase = "racksail-mail-webmail"
	// WebmailUser runs webmail's PHP.
	WebmailUser = "racksail-webmail"
	// WebmailState keeps webmail's database and temporary files.
	WebmailState = "/var/lib/racksail-webmail"
	// WebmailSocket is where the edge reaches webmail's PHP.
	WebmailSocket = "/run/racksail-webmail-edge/php.sock"
	// WebmailPHP is the PHP that runs Roundcube, Debian's own, as a FastCGI
	// server.
	WebmailPHP = "/usr/bin/php-cgi8.4"
	// CyrusUser runs Cyrus, whose package adds it with the first mailbox.
	CyrusUser = "cyrus"
)

// whose says who connects to each of the service's sockets: Postfix for
// its lookups, policy, reports and sign-ins, and Cyrus for its sign-ins.
// Every user connects to the sendmail socket, which the service tells
// them apart on by what the kernel says of each connection.
var whose = map[string]string{
	mailauth.SocketPostfixSASL:      "postfix",
	mailauth.SocketPostfixLocalSASL: "postfix",
	mailauth.SocketPostfixCyrusSASL: "postfix",
	mailauth.SocketPostfixSitesSASL: "postfix",
	mailauth.SocketCyrusSASL:        CyrusUser,
	mailauth.SocketCyrusLocalSASL:   CyrusUser,
	mailauth.SocketMaps:             "postfix",
	mailauth.SocketPolicy:           "postfix",
	mailauth.SocketReports:          "postfix",
}

// AuthSocketUnit names the socket unit of one of the service's sockets.
func AuthSocketUnit(name string) string { return "racksail-mail-auth-" + name + ".socket" }

// authSockets lists the service's sockets, with Cyrus's when cyrus is set.
func authSockets(cyrus bool) []string {
	return slices.DeleteFunc(slices.Clone(mailauth.Sockets), func(s string) bool { return !cyrus && whose[s] == CyrusUser })
}

// AuthUnitNames lists the units of the mail service, with those of Cyrus's
// sockets when cyrus is set.
func AuthUnitNames(cyrus bool) []string {
	out := []string{AuthService}
	for _, s := range authSockets(cyrus) {
		out = append(out, AuthSocketUnit(s))
	}
	return out
}

// AuthUnits renders the mail service and its sockets, by unit name. The
// service runs from binary, racksail, as racksail-mail in a sandbox that
// reads the data directory and writes its state; each socket is its
// client's alone but the sendmail socket, which sites reach from their
// sandboxes. That one goes when it stops, so Racksail's sendmail tells a
// server whose mail is off from one whose mail service is down. Cyrus's
// sockets come with cyrus, once its user exists: systemd can't open a
// socket for a user who doesn't. Starting the service starts the sockets
// it names first.
func AuthUnits(binary string, cyrus bool) (map[string][]byte, error) {
	out := map[string][]byte{}
	var sockets []string
	for _, name := range authSockets(cyrus) {
		var u system.UnitFile
		u.Section("Unit").Add("Description", "Racksail mail service ("+name+" socket)").Add("PartOf", AuthService)
		sock := u.Section("Socket").Add("ListenStream", mailauth.SocketPath(name))
		if name == mailauth.SocketSendmail {
			sock.Add("SocketMode", fmt.Sprintf("%04o", uint32(fs.FileMode(0o666)))).Add("RemoveOnStop", "yes")
		} else {
			sock.Add("SocketUser", whose[name]).Add("SocketMode", fmt.Sprintf("%04o", uint32(fs.FileMode(0o600))))
		}
		sock.Add("FileDescriptorName", name).Add("Service", AuthService)
		u.Section("Install").Add("WantedBy", "sockets.target")
		data, err := u.Render()
		if err != nil {
			return nil, err
		}
		unit := AuthSocketUnit(name)
		out[unit] = data
		sockets = append(sockets, unit)
	}
	svc := system.ServiceSpec{
		Description: "Racksail mail service: sign-ins, lookups and sending limits for Postfix and Cyrus IMAP",
		After:       []string{"network.target"},
		ExecStart:   []string{binary, "mail-auth", "serve", "--data", mailauth.DataDir, "--state", mailauth.StateDir},
		Restart:     "always", RestartDelay: 2 * time.Second, StopTimeout: 30 * time.Second,
		SyslogIdentifier: "racksail-mail-auth",
		Sandbox: &system.Sandbox{
			User: mailauth.ServiceUser, Group: mailauth.ServiceUser,
			BindPaths: []string{mailauth.StateDir},
		},
		WantedBy: []string{"multi-user.target"},
	}
	unit, err := svc.Unit()
	if err != nil {
		return nil, err
	}
	for _, s := range sockets {
		unit.Section("Service").Add("Sockets", s)
	}
	data, err := unit.Render()
	if err != nil {
		return nil, err
	}
	out[AuthService] = data
	return out, nil
}

// WebmailUnits renders webmail's socket, wake proxy and PHP, by unit name:
// systemd holds the socket the edge connects to, and the first request
// starts PHP, which stops again once nobody has used webmail for a while.
func WebmailUnits(binary string) (map[string][]byte, error) {
	return system.WakeSpec{
		Name: WebmailBase, Description: "Racksail webmail",
		Socket: WebmailSocket, SocketGroup: "racksail-edge",
		Upstream:    "/run/racksail-webmail/php-cgi.sock",
		IdleTimeout: 15 * time.Minute, StartTimeout: 30 * time.Second,
		Binary: binary,
		App: system.ServiceSpec{
			Description:      "Racksail webmail (Roundcube)",
			ExecStart:        []string{WebmailPHP, "-b", "/run/racksail-webmail/php-cgi.sock", "-c", Generated + "/webmail/php.ini"},
			Environment:      map[string]string{"PHP_FCGI_CHILDREN": "4", "PHP_FCGI_MAX_REQUESTS": "1000"},
			RuntimeDirectory: "racksail-webmail",
			Restart:          "on-failure", StopTimeout: 30 * time.Second,
			SyslogIdentifier: "racksail-webmail",
			Sandbox: &system.Sandbox{
				User: WebmailUser, Group: WebmailUser,
				BindPaths: []string{WebmailState},
			},
		},
	}.Units()
}

// WebmailUnitNames lists webmail's units.
func WebmailUnitNames() []string { return system.WakeUnitNames(WebmailBase) }
