package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// mailServer stands in for the server's mail as other machines reach it. It
// keeps the messages it takes from them in files named by their subject's
// first word, as they would arrive. Its certificate is httptest's, which
// names example.com.
type mailServer struct {
	panel *siteMailPanel
	taken string
	// fault is the one thing it gets wrong, if any.
	fault string
	tls   *tls.Config
	at    map[int]string
}

func newMailServer(t *testing.T, panel *siteMailPanel, fault string) *mailServer {
	t.Helper()
	m := &mailServer{panel: panel, taken: t.TempDir(), fault: fault, at: map[int]string{}}
	web := httptest.NewTLSServer(http.HandlerFunc(m.jmap))
	t.Cleanup(web.Close)
	m.tls = &tls.Config{Certificates: web.TLS.Certificates}
	m.at[portHTTPS] = web.Listener.Addr().String()
	for port, serve := range map[int]func(net.Conn){
		portSMTP:        func(c net.Conn) { m.smtp(c, false) },
		portSubmissions: func(c net.Conn) { m.smtp(tls.Server(c, m.tls), true) },
		portIMAPS:       func(c net.Conn) { m.imap(tls.Server(c, m.tls)) },
		portPOP3S:       func(c net.Conn) { m.pop3(tls.Server(c, m.tls)) },
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		m.at[port] = l.Addr().String()
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				go serve(conn)
			}
		}()
	}
	return m
}

func (m *mailServer) dial(ctx context.Context, port int) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", m.at[port])
}

// converse reads a client's lines and answers each, until the answer says
// that was the last.
func converse(conn net.Conn, greeting string, answer func(c *textproto.Conn, line string) (last bool)) {
	defer conn.Close()
	c := textproto.NewConn(conn)
	if c.PrintfLine("%s", greeting) != nil {
		return
	}
	for {
		line, err := c.ReadLine()
		if err != nil || answer(c, line) {
			return
		}
	}
}

var (
	mailPath    = regexp.MustCompile(`<([^>]*)>`)
	mailSubject = regexp.MustCompile(`(?m)^Subject: (\S+)`)
)

func (m *mailServer) smtp(conn net.Conn, submission bool) {
	var from string
	signedIn := false
	path := func(line string) string {
		if found := mailPath.FindStringSubmatch(line); found != nil {
			return found[1]
		}
		return "?"
	}
	var answer func(c *textproto.Conn, line string) bool
	answer = func(c *textproto.Conn, line string) bool {
		say := "250 2.0.0 Ok"
		switch verb, rest, _ := strings.Cut(line, " "); verb {
		case "EHLO":
			offer := "STARTTLS"
			if submission {
				offer = "AUTH PLAIN LOGIN"
			} else if _, secured := conn.(*tls.Conn); secured {
				offer = "ENHANCEDSTATUSCODES"
			}
			c.PrintfLine("250-example.com")
			say = "250 " + offer
		case "STARTTLS":
			c.PrintfLine("220 2.0.0 Ready to start TLS")
			conn = tls.Server(conn, m.tls)
			secured := textproto.NewConn(conn)
			for {
				line, err := secured.ReadLine()
				if err != nil || answer(secured, line) {
					return true
				}
			}
		case "AUTH":
			signedIn = submission && rest == "PLAIN "+base64.StdEncoding.EncodeToString([]byte("\x00"+siteMailbox+"\x00"+m.panel.mailboxPassword()))
			if say = "235 2.7.0 Authentication successful"; !signedIn {
				say = "535 5.7.8 Error: authentication failed"
			}
		case "MAIL":
			from = path(rest)
		case "RCPT":
			switch to := path(rest); {
			case submission && !signedIn:
				say = "554 5.7.1 Access denied"
			case submission && from != siteMailbox && m.fault != "a mailbox sending as anyone":
				say = "553 5.7.1 Sender address rejected: not owned by user " + siteMailbox
			case !strings.HasSuffix(to, "@"+siteMailDomain) && m.fault != "an open relay":
				say = "554 5.7.1 Relay access denied"
			case strings.HasSuffix(to, "@"+siteMailDomain) && to != siteMailbox && m.fault != "mail for nobody":
				say = "550 5.1.1 Recipient address rejected: User unknown in virtual mailbox table"
			}
		case "DATA":
			c.PrintfLine("354 End data with <CR><LF>.<CR><LF>")
			message, err := c.ReadDotBytes()
			if err != nil {
				return true
			}
			m.take(string(message), signedIn)
			say = "250 2.0.0 Ok: queued as 4F0B1C"
		case "QUIT":
			c.PrintfLine("221 2.0.0 Bye")
			return true
		}
		c.PrintfLine("%s", say)
		return false
	}
	converse(conn, "220 example.com ESMTP", answer)
}

// take has a message arrive as the server would.
func (m *mailServer) take(message string, signedIn bool) {
	headers, _, _ := strings.Cut(message, "\n\n")
	var kept []string
	if signedIn && m.fault != "mail that isn't signed" {
		kept = append(kept, "DKIM-Signature: v=1; a=rsa-sha256; c=relaxed/relaxed; d="+siteMailDomain+";", "\ts=racksail; t=1; h=from:from:to:to;")
	}
	for line := range strings.Lines(headers) {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "X-Racksail-") || m.fault == "a claim that stays" {
			kept = append(kept, line)
		}
	}
	name := mailSubject.FindStringSubmatch(message)[1]
	os.WriteFile(filepath.Join(m.taken, name), []byte(strings.Join(kept, "\r\n")+"\r\n\r\n"), 0o600)
}

func (m *mailServer) imap(conn net.Conn) {
	message := "Subject: mail() token\r\n\r\nSent with mail().\r\n"
	converse(conn, "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN] example.com Cyrus IMAP server ready", func(c *textproto.Conn, line string) bool {
		tag, command, _ := strings.Cut(line, " ")
		say := "OK Completed"
		switch {
		case command == fmt.Sprintf("LOGIN %q %q", siteMailbox, m.panel.mailboxPassword()):
		case command == "SELECT INBOX":
			c.PrintfLine("* 4 EXISTS")
		case strings.HasPrefix(command, `SEARCH SUBJECT "mail() `):
			if m.fault == "an empty inbox" {
				c.PrintfLine("* SEARCH")
			} else {
				c.PrintfLine("* SEARCH 2 3")
			}
		case command == "FETCH 2 BODY.PEEK[]":
			c.PrintfLine("* 2 FETCH (BODY[] {%d}\r\n%s)", len(message), message)
		case command == "LOGOUT":
			c.PrintfLine("* BYE LOGOUT received")
		default:
			say = "NO Login failed: authentication failure"
		}
		c.PrintfLine("%s %s", tag, say)
		return command == "LOGOUT"
	})
}

func (m *mailServer) pop3(conn net.Conn) {
	converse(conn, "+OK example.com Cyrus POP3 server ready", func(c *textproto.Conn, line string) bool {
		say := "+OK"
		switch {
		case line == "USER "+siteMailbox, line == "PASS "+m.panel.mailboxPassword() && m.fault != "POP3 that signs nobody in":
		case line == "RETR 1":
			say = "+OK Message follows\r\nSubject: mail() token\r\n\r\nSent with mail().\r\n."
		case line == "QUIT":
			return true
		default:
			say = "-ERR [AUTH] Invalid login"
		}
		c.PrintfLine("%s", say)
		return false
	})
}

func (m *mailServer) jmap(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/.well-known/jmap" {
		to := "https://example.com/jmap/"
		if m.fault == "JMAP over http" {
			to = "http://example.com/jmap"
		}
		http.Redirect(w, r, to, http.StatusTemporaryRedirect)
		return
	}
	if user, password, _ := r.BasicAuth(); r.URL.Path != "/jmap/" || user != siteMailbox || password != m.panel.mailboxPassword() {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet {
		fmt.Fprintf(w, `{"username":%q,"apiUrl":"/jmap/","primaryAccounts":{"urn:ietf:params:jmap:mail":"acc1"}}`, siteMailbox)
		return
	}
	var call struct {
		MethodCalls [][]any
	}
	if err := json.NewDecoder(r.Body).Decode(&call); err != nil || len(call.MethodCalls) != 1 || call.MethodCalls[0][0] != "Mailbox/get" {
		fmt.Fprint(w, `{"methodResponses":[["error",{"type":"unknownMethod"},"0"]]}`)
		return
	}
	emails := 4
	if m.fault == "JMAP without the messages" {
		emails = 0
	}
	fmt.Fprintf(w, `{"methodResponses":[["Mailbox/get",{"accountId":"acc1","list":[{"id":"a","role":"junk","totalEmails":1},{"id":"b","role":"inbox","totalEmails":%d}]},"0"]]}`, emails)
}

// A mail server that isn't ready says so when time runs out, and each thing
// it gets wrong for other machines fails the check, however well the rest
// goes.
func TestClientsUseMail(t *testing.T) {
	for _, tc := range []struct{ fault, want string }{
		{"an open relay", "handing the server mail as another mail server: the server took mail for jo@elsewhere.example, someone on another server"},
		{"mail for nobody", "the server took mail for nobody@acme.example, a mailbox that isn't there"},
		{"a claim that stays", `the message "from-outside `},
		{"a mailbox sending as anyone", "signing in to send: jo@acme.example may send as ceo@beta.example"},
		{"mail that isn't signed", "isn't signed as acme.example's alone"},
		{"an empty inbox", "isn't in the inbox: the search answered: * SEARCH"},
		{"POP3 that signs nobody in", "reading mail over POP3: signing in as jo@acme.example: -ERR [AUTH] Invalid login"},
		{"JMAP over http", `reading mail over JMAP: Get "http://example.com/jmap": the server leads to example.com:80`},
		{"JMAP without the messages", "the inbox has no messages"},
	} {
		_, err := checkSite(t, siteMailRun{fault: tc.fault})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s must fail with %q: %v", tc.fault, tc.want, err)
		}
	}

	p := &siteMailPanel{hostname: "mail.example.net"}
	if _, err := checkSite(t, siteMailRun{panel: p}); err == nil || strings.Count(err.Error(), "not mail.example.net") != len(mailPorts) {
		t.Errorf("a certificate for another name must fail at every port: %v", err)
	}
	ctx, giveUp := context.WithCancel(t.Context())
	p = &siteMailPanel{unready: 3, giveUp: giveUp}
	if _, err := checkSite(t, siteMailRun{ctx: ctx, panel: p}); err == nil || !strings.Contains(err.Error(), "the mail server isn't ready, and the panel lists []: context canceled") {
		t.Errorf("a mail server that never comes: %v", err)
	}

	// One run says all that's wrong.
	p = &siteMailPanel{sent: siteMailResult{Postfix: siteMailSent.Postfix}}
	_, err := checkSite(t, siteMailRun{panel: p, fault: "POP3 that signs nobody in"})
	for _, want := range []string{"mail() didn't send", "reading mail over POP3", "the mail server logged"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a run with two faults must say %q: %v", want, err)
		}
	}
}
