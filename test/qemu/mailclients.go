package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"time"
)

// What other machines do with the mail server, checked from one: QEMU
// forwards the ports of the server's mail, and what comes through them
// reaches it from another address of its network. Another mail server hands
// it a message, and nothing for elsewhere or for nobody. The mailbox's owner
// signs in to send, signed with their domain's key, and reads their mail
// over IMAP, POP3 and JMAP. Each connection is shown a certificate for the
// mail hostname; nobody vouches for it on a server without a public name.

// The ports of the server's mail the harness connects to.
const (
	portSMTP        = 25
	portHTTPS       = 443
	portSubmissions = 465
	portIMAPS       = 993
	portPOP3S       = 995
)

// mailPorts are those ports, for QEMU to forward.
var mailPorts = []int{portSMTP, portHTTPS, portSubmissions, portIMAPS, portPOP3S}

const (
	// mailReady is how long the mail server may take to be ready once
	// there are mail domains.
	mailReady = 3 * time.Minute
	// mailAnswers is how long one try to use the mail server may take.
	mailAnswers = 30 * time.Second
	// mailTries is how often the harness tries: Cyrus and Postfix take a
	// moment after their settings change. The server bans an address that
	// gets eight passwords wrong, and SSH comes from the same one.
	mailTries = 2
	// jmapMail is what a JMAP server says it can do when it has mail.
	jmapMail = "urn:ietf:params:jmap:mail"
)

// dialer connects to one of the server's ports.
type dialer func(ctx context.Context, port int) (net.Conn, error)

// mailClient is a machine beside the server, and what the mailbox's owner
// signs in with there.
type mailClient struct {
	dial dialer
	// host is the mail hostname.
	host     string
	password string
}

// clientsUseMail turns on the ways to read mail that are off at first, and
// has another machine use them all.
func clientsUseMail(ctx context.Context, s SSH, p *session, dial dialer, password, token string, every time.Duration) error {
	host, err := p.offerAllMail(ctx, every)
	if err != nil {
		return err
	}
	c := mailClient{dial: dial, host: host, password: password}
	outside, own := "from-outside "+token, "signed-in "+token
	var errs []error
	for _, use := range []struct {
		how string
		do  func(context.Context) error
	}{
		{"handing the server mail as another mail server", func(ctx context.Context) error { return c.handsOver(ctx, outside) }},
		{"signing in to send", func(ctx context.Context) error { return c.sends(ctx, own) }},
		{"reading mail over IMAP", func(ctx context.Context) error { return c.readsIMAP(ctx, "mail() "+token, "Sent with mail().") }},
		{"reading mail over POP3", c.readsPOP3},
		{"reading mail over JMAP", c.readsJMAP},
	} {
		if err := tryMail(ctx, use.do); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", use.how, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	// Only the server says which site sent a message, so the header that
	// came with this one is gone.
	headers, err := arrived(ctx, s, outside, every)
	if err != nil {
		return err
	}
	if strings.Contains(headers, "\nX-Racksail-") {
		return fmt.Errorf("the message %q arrived with the headers\n%s", outside, headers)
	}
	if headers, err = arrived(ctx, s, own, every); err != nil {
		return err
	}
	if !strings.Contains(headers, "\nDKIM-Signature:") || !strings.Contains(headers, "d="+siteMailDomain+";") || strings.Contains(headers, "\nX-Racksail-") {
		return fmt.Errorf("the message %q isn't signed as %s's alone, with the headers\n%s", own, siteMailDomain, headers)
	}
	return nil
}

// offerAllMail turns POP3 and JMAP on, and returns the mail hostname. The
// mail server's own settings come right after the first mail domain.
func (p *session) offerAllMail(ctx context.Context, every time.Duration) (string, error) {
	type server struct {
		ID     string
		Spec   map[string]any
		Status struct{ Phase, Hostname, Message string }
	}
	ready := func(s []server) bool {
		return len(s) == 1 && slices.Contains([]string{"ready", "degraded"}, s[0].Status.Phase) && s[0].Status.Hostname != ""
	}
	wait, cancel := context.WithTimeout(ctx, mailReady)
	defer cancel()
	var list struct{ Items []server }
	for {
		var now struct{ Items []server }
		if err := p.call(wait, http.MethodGet, "/mail/servers", nil, &now); err == nil {
			list = now
		} else if wait.Err() == nil {
			return "", fmt.Errorf("asking for the mail server's settings: %w", err)
		}
		if ready(list.Items) {
			break
		}
		select {
		case <-wait.Done():
			return "", fmt.Errorf("the mail server isn't ready, and the panel lists %+v: %w", list.Items, context.Cause(wait))
		case <-time.After(every):
		}
	}
	srv := list.Items[0]
	if srv.Status.Phase == "degraded" {
		log.Printf("the mail server works in part: %s", srv.Status.Message)
	}
	srv.Spec["protocols"] = map[string]any{"pop3": true, "jmap": true}
	if err := p.apply(ctx, http.MethodPut, "/mail/servers/"+srv.ID, map[string]any{"spec": srv.Spec}, every); err != nil {
		return "", fmt.Errorf("turning POP3 and JMAP on: %w", err)
	}
	return srv.Status.Hostname, nil
}

// tryMail does something with the mail server until it works, mailTries
// times at most.
func tryMail(ctx context.Context, do func(context.Context) error) error {
	for tries := 1; ; tries++ {
		one, cancel := context.WithTimeout(ctx, mailAnswers)
		err := do(one)
		cancel()
		if err == nil || tries == mailTries || ctx.Err() != nil {
			return err
		}
		log.Printf("the mail server isn't answering as it should yet: %v", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(siteMailRetry):
		}
	}
}

// tls takes any certificate for the mail hostname.
func (c mailClient) tls() *tls.Config {
	return &tls.Config{ServerName: c.host, InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		return cs.PeerCertificates[0].VerifyHostname(c.host)
	}}
}

// connect connects to a port, for as long as ctx has.
func (c mailClient) connect(ctx context.Context, port int) (net.Conn, error) {
	conn, err := c.dial(ctx, port)
	if err != nil {
		return nil, err
	}
	if until, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(until); err != nil {
			conn.Close()
			return nil, err
		}
	}
	return conn, nil
}

// secure connects to a port that speaks TLS from the start.
func (c mailClient) secure(ctx context.Context, port int) (net.Conn, error) {
	conn, err := c.connect(ctx, port)
	if err != nil {
		return nil, err
	}
	secured := tls.Client(conn, c.tls())
	if err := secured.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("starting TLS: %w", err)
	}
	return secured, nil
}

// handsOver hands the server a message for the mailbox, as another mail
// server would: a bounce, whose sender has no domain to look up. It claims
// to be from a site here.
func (c mailClient) handsOver(ctx context.Context, subject string) error {
	conn, err := c.connect(ctx, portSMTP)
	if err != nil {
		return err
	}
	defer conn.Close()
	client, err := smtp.NewClient(conn, c.host)
	if err != nil {
		return fmt.Errorf("greeting: %w", err)
	}
	if err := client.Hello("mail.elsewhere.example"); err != nil {
		return fmt.Errorf("greeting: %w", err)
	}
	if err := client.StartTLS(c.tls()); err != nil {
		return fmt.Errorf("starting TLS: %w", err)
	}
	if err := client.Mail(""); err != nil {
		return fmt.Errorf("naming no sender: %w", err)
	}
	for _, r := range []struct{ to, who string }{
		{"jo@elsewhere.example", "someone on another server"},
		{"nobody@" + siteMailDomain, "a mailbox that isn't there"},
	} {
		if err := client.Rcpt(r.to); err == nil {
			return fmt.Errorf("the server took mail for %s, %s", r.to, r.who)
		} else if !refusedMail(err) {
			return fmt.Errorf("naming %s, %s: %w", r.to, r.who, err)
		}
	}
	if err := client.Rcpt(siteMailbox); err != nil {
		return fmt.Errorf("naming %s: %w", siteMailbox, err)
	}
	return hand(client, "Mail Delivery System <mailer-daemon@elsewhere.example>", subject, "X-Racksail-Account: "+siteMailOther+"\r\n")
}

// sends sends the mailbox a message from its own address, signed in as its
// owner's mail app does. The server holds the mailbox to that address.
func (c mailClient) sends(ctx context.Context, subject string) error {
	conn, err := c.secure(ctx, portSubmissions)
	if err != nil {
		return err
	}
	defer conn.Close()
	client, err := smtp.NewClient(conn, c.host)
	if err != nil {
		return fmt.Errorf("greeting: %w", err)
	}
	if err := client.Hello("phone.elsewhere.example"); err != nil {
		return fmt.Errorf("greeting: %w", err)
	}
	if err := client.Auth(smtp.PlainAuth("", siteMailbox, c.password, c.host)); err != nil {
		return fmt.Errorf("signing in as %s: %w", siteMailbox, err)
	}
	// Postfix answers for the sender once it knows the recipient.
	other := "ceo@" + siteMailOtherDomain
	err = client.Mail(other)
	if err == nil {
		err = client.Rcpt(siteMailbox)
	}
	if err == nil {
		return fmt.Errorf("%s may send as %s", siteMailbox, other)
	} else if !refusedMail(err) {
		return fmt.Errorf("sending as %s: %w", other, err)
	}
	if err := client.Reset(); err != nil {
		return err
	}
	if err := client.Mail(siteMailbox); err != nil {
		return fmt.Errorf("sending as %s: %w", siteMailbox, err)
	}
	if err := client.Rcpt(siteMailbox); err != nil {
		return fmt.Errorf("sending to %s: %w", siteMailbox, err)
	}
	return hand(client, "Jo <"+siteMailbox+">", subject, "")
}

// hand hands over the message itself.
func hand(client *smtp.Client, from, subject, headers string) error {
	w, err := client.Data()
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%sFrom: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@elsewhere.example>\r\n\r\nSent from another machine.\r\n",
		headers, from, siteMailbox, subject, time.Now().Format(time.RFC1123Z), strings.ReplaceAll(subject, " ", "."))
	if err := w.Close(); err != nil {
		return fmt.Errorf("handing the message over: %w", err)
	}
	return client.Quit()
}

// refusedMail reports whether a mail server refused something for good.
func refusedMail(err error) bool {
	var e *textproto.Error
	return errors.As(err, &e) && e.Code >= 500 && e.Code < 600
}

// readsIMAP reads the message with a subject, whose text has what is given.
func (c mailClient) readsIMAP(ctx context.Context, subject, text string) error {
	conn, err := c.secure(ctx, portIMAPS)
	if err != nil {
		return err
	}
	defer conn.Close()
	r := textproto.NewConn(conn)
	if greeting, err := r.ReadLine(); err != nil || !strings.HasPrefix(greeting, "* OK") {
		return fmt.Errorf("the greeting was %q: %v", greeting, err)
	}
	asked := 0
	ask := func(what, command string) ([]string, error) {
		asked++
		tag := fmt.Sprintf("a%d ", asked)
		if err := r.PrintfLine("%s%s", tag, command); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		var lines []string
		for {
			line, err := r.ReadLine()
			if err != nil {
				return nil, fmt.Errorf("%s: %w, after%s", what, err, quote(lines))
			}
			if answer, last := strings.CutPrefix(line, tag); !last {
				lines = append(lines, line)
			} else if strings.HasPrefix(answer, "OK") {
				return lines, nil
			} else {
				return nil, fmt.Errorf("%s: %s", what, answer)
			}
		}
	}
	if _, err := ask("signing in as "+siteMailbox, fmt.Sprintf("LOGIN %q %q", siteMailbox, c.password)); err != nil {
		return err
	}
	if _, err := ask("opening the inbox", "SELECT INBOX"); err != nil {
		return err
	}
	found, err := ask("looking for the message", fmt.Sprintf("SEARCH SUBJECT %q", subject))
	if err != nil {
		return err
	}
	at := slices.IndexFunc(found, func(l string) bool { return strings.HasPrefix(l, "* SEARCH ") })
	if at < 0 {
		return fmt.Errorf("the message %q isn't in the inbox: the search answered%s", subject, quote(found))
	}
	message, err := ask("reading the message", "FETCH "+strings.Fields(found[at])[2]+" BODY.PEEK[]")
	if err != nil {
		return err
	}
	if !slices.Contains(message, text) {
		return fmt.Errorf("the message %q reads%s", subject, quote(message))
	}
	_, err = ask("signing out", "LOGOUT")
	return err
}

// readsPOP3 reads the mailbox's first message.
func (c mailClient) readsPOP3(ctx context.Context) error {
	conn, err := c.secure(ctx, portPOP3S)
	if err != nil {
		return err
	}
	defer conn.Close()
	r := textproto.NewConn(conn)
	answer := func(what string) error {
		line, err := r.ReadLine()
		if err == nil && !strings.HasPrefix(line, "+OK") {
			err = errors.New(line)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
	if err := answer("greeting"); err != nil {
		return err
	}
	for _, step := range [][2]string{
		{"naming " + siteMailbox, "USER " + siteMailbox}, {"signing in as " + siteMailbox, "PASS " + c.password}, {"reading the first message", "RETR 1"},
	} {
		if err := r.PrintfLine("%s", step[1]); err != nil {
			return fmt.Errorf("%s: %w", step[0], err)
		}
		if err := answer(step[0]); err != nil {
			return err
		}
	}
	message, err := r.ReadDotLines()
	if err != nil {
		return fmt.Errorf("reading the first message: %w", err)
	}
	if !slices.ContainsFunc(message, func(l string) bool { return strings.HasPrefix(l, "Subject: ") }) {
		return fmt.Errorf("the first message reads%s", quote(message))
	}
	return r.PrintfLine("QUIT")
}

// readsJMAP signs in to JMAP the way a mail app finds it, from the mail
// hostname alone, and counts the inbox's messages.
func (c mailClient) readsJMAP(ctx context.Context) error {
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: c.tls(),
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			if address != net.JoinHostPort(c.host, "443") {
				return nil, fmt.Errorf("the server leads to %s", address)
			}
			return c.dial(ctx, portHTTPS)
		},
	}}
	defer client.CloseIdleConnections()
	ask := func(method, at, body string, out any) error {
		req, err := http.NewRequestWithContext(ctx, method, at, strings.NewReader(body))
		if err != nil {
			return err
		}
		req.SetBasicAuth(siteMailbox, c.password)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answers %s", resp.Request.URL, resp.Status)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("%s: %w", resp.Request.URL, err)
		}
		return nil
	}
	start := &url.URL{Scheme: "https", Host: c.host, Path: "/.well-known/jmap"}
	var session struct {
		APIURL          string `json:"apiUrl"`
		PrimaryAccounts map[string]string
	}
	if err := ask(http.MethodGet, start.String(), "", &session); err != nil {
		return err
	}
	account := session.PrimaryAccounts[jmapMail]
	api, err := start.Parse(session.APIURL)
	if err != nil || account == "" {
		return fmt.Errorf("signed in, the server offers %+v: %v", session, err)
	}
	var answer struct{ MethodResponses [][]json.RawMessage }
	call := fmt.Sprintf(`{"using":["urn:ietf:params:jmap:core",%q],"methodCalls":[["Mailbox/get",{"accountId":%q,"ids":null},"0"]]}`, jmapMail, account)
	if err := ask(http.MethodPost, api.String(), call, &answer); err != nil {
		return err
	}
	if len(answer.MethodResponses) != 1 || len(answer.MethodResponses[0]) != 3 {
		return fmt.Errorf("asked for the folders, the server answers %s", answer.MethodResponses)
	}
	var folders struct {
		List []struct {
			Role        string
			TotalEmails int
		}
	}
	if err := json.Unmarshal(answer.MethodResponses[0][1], &folders); err != nil {
		return err
	}
	for _, f := range folders.List {
		if f.Role == "inbox" && f.TotalEmails > 0 {
			return nil
		}
	}
	return fmt.Errorf("the inbox has no messages: the server answers %s", answer.MethodResponses[0])
}
