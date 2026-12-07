package mail

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// What the simulated server's mail servers answer on their ports while
// they run: Postfix greets on SMTP and submission and Cyrus on IMAP, as the
// real ones do, so what checks that a server answers, such as monitoring
// in racksail dev, finds them there. Mail itself reaches the simulated
// server through sendmail and mailboxes through the module's tool, so
// neither takes more than what a client asks before it sends or signs in.

func init() {
	for _, port := range []string{"25", "587"} {
		sim.RegisterStream("postfix.service", "tcp", net.JoinHostPort("0.0.0.0", port), simSMTP)
	}
	sim.RegisterStream("cyrus-imapd.service", "tcp", "0.0.0.0:143", simIMAP)
}

// simQuiet is how long the simulated servers wait for a client that says
// nothing before they hang up, as the real ones do in time.
const simQuiet = time.Minute

// simCyrusCapabilities are what the simulated Cyrus offers before sign-in.
const simCyrusCapabilities = "IMAP4rev1 LITERAL+ ID ENABLE"

// simSetting reads a setting of a configuration file whose lines are a
// name, sep and a value, as main.cf's and imapd.conf's are, or the
// machine's hostname, which both servers fall back on.
func simSetting(ctx context.Context, m *sim.Machine, file, sep, name string) string {
	if data, err := m.Backend().Files.ReadFile(ctx, file, 0); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			k, v, ok := strings.Cut(line, sep)
			if ok && strings.TrimSpace(k) == name && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	host, _ := m.Backend().Network.Hostname(ctx)
	return host
}

// simLines reads a client's lines, each without its line ending, until it
// hangs up or goes quiet.
func simLines(conn net.Conn, each func(line string) bool) {
	r := bufio.NewReader(conn)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(simQuiet)); err != nil {
			return
		}
		line, err := r.ReadString('\n')
		if err != nil || !each(strings.TrimRight(line, "\r\n")) {
			return
		}
	}
}

// simSMTP greets as Postfix does, with smtpd_banner's $myhostname ESMTP,
// and answers EHLO, HELO, NOOP, RSET and QUIT.
func simSMTP(m *sim.Machine, conn net.Conn) {
	host := simSetting(context.Background(), m, render.PostfixDir+"/main.cf", "=", "myhostname")
	if _, err := fmt.Fprintf(conn, "220 %s ESMTP\r\n", host); err != nil {
		return
	}
	simLines(conn, func(line string) bool {
		verb, _, _ := strings.Cut(line, " ")
		var err error
		switch strings.ToUpper(verb) {
		case "EHLO":
			_, err = fmt.Fprintf(conn, "250-%s\r\n250-PIPELINING\r\n250-8BITMIME\r\n250 SMTPUTF8\r\n", host)
		case "HELO":
			_, err = fmt.Fprintf(conn, "250 %s\r\n", host)
		case "NOOP", "RSET":
			_, err = fmt.Fprint(conn, "250 2.0.0 Ok\r\n")
		case "QUIT":
			fmt.Fprint(conn, "221 2.0.0 Bye\r\n")
			return false
		default:
			_, err = fmt.Fprint(conn, "502 5.5.2 Error: command not recognized\r\n")
		}
		return err == nil
	})
}

// simIMAP greets as Cyrus does, with imapd.conf's servername, and answers
// CAPABILITY, NOOP and LOGOUT.
func simIMAP(m *sim.Machine, conn net.Conn) {
	host := simSetting(context.Background(), m, render.IMAPDConf, ":", "servername")
	if _, err := fmt.Fprintf(conn, "* OK [CAPABILITY %s] %s Cyrus IMAP server ready\r\n", simCyrusCapabilities, host); err != nil {
		return
	}
	simLines(conn, func(line string) bool {
		tag, rest, _ := strings.Cut(line, " ")
		command, _, _ := strings.Cut(rest, " ")
		var err error
		switch strings.ToUpper(command) {
		case "CAPABILITY":
			_, err = fmt.Fprintf(conn, "* CAPABILITY %s\r\n%s OK Completed\r\n", simCyrusCapabilities, tag)
		case "NOOP":
			_, err = fmt.Fprintf(conn, "%s OK Completed\r\n", tag)
		case "LOGOUT":
			fmt.Fprintf(conn, "* BYE LOGOUT received\r\n%s OK Completed\r\n", tag)
			return false
		default:
			_, err = fmt.Fprintf(conn, "%s BAD Unrecognized command\r\n", tag)
		}
		return err == nil
	})
}
