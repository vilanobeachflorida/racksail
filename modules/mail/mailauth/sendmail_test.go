package mailauth

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// fakePostfix stands in for Postfix on its port for sites: it takes the
// service's sign-in and queues what it is given, unless refuse names the
// reply to a command ("MAIL", "RCPT", or "END" for the end of the
// message). With silent, it says nothing at that point.
type fakePostfix struct {
	token  string
	refuse map[string]string
	silent string

	mu     sync.Mutex
	mail   []string
	queued []queuedMessage
	// dropped counts sessions that ended within a message.
	dropped int
	ended   chan struct{}
}

type queuedMessage struct {
	from string
	to   []string
	data string
}

func newFakePostfix(token string) *fakePostfix {
	return &fakePostfix{token: token, refuse: map[string]string{}, ended: make(chan struct{}, 64)}
}

func (f *fakePostfix) dial(context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	go f.serve(server)
	return client, nil
}

func (f *fakePostfix) serve(c net.Conn) {
	defer func() { f.ended <- struct{}{} }()
	defer c.Close()
	tp := textproto.NewConn(c)
	if f.silent == "greeting" {
		_, _ = tp.ReadLine()
		return
	}
	_ = tp.PrintfLine("220 mail.example.net ESMTP Postfix")
	var from string
	var to []string
	signedIn := false
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		var reply string
		switch strings.ToUpper(verb) {
		case "EHLO":
			reply = "250-mail.example.net\r\n250-PIPELINING\r\n250-8BITMIME\r\n250-AUTH PLAIN LOGIN\r\n250 SMTPUTF8"
		case "AUTH":
			mech, encoded, _ := strings.Cut(arg, " ")
			raw, _ := base64.StdEncoding.DecodeString(encoded)
			if parts := strings.Split(string(raw), "\x00"); mech == "PLAIN" && len(parts) == 3 && parts[1] == SitesSender && parts[2] == f.token {
				signedIn, reply = true, "235 2.7.0 Authentication successful"
			} else {
				reply = "535 5.7.8 Error: authentication failed"
			}
		case "MAIL":
			f.mu.Lock()
			f.mail = append(f.mail, line)
			f.mu.Unlock()
			reply = "250 2.1.0 Ok"
			switch {
			case !signedIn:
				reply = "530 5.7.0 Authentication required"
			case f.refuse["MAIL"] != "":
				reply = f.refuse["MAIL"]
			default:
				from = between(arg, "<", ">")
			}
		case "RCPT":
			reply = "250 2.1.5 Ok"
			if f.refuse["RCPT"] != "" {
				reply = f.refuse["RCPT"]
			} else {
				to = append(to, between(arg, "<", ">"))
			}
		case "DATA":
			_ = tp.PrintfLine("354 End data with <CR><LF>.<CR><LF>")
			data, err := io.ReadAll(tp.DotReader())
			if err != nil {
				f.mu.Lock()
				f.dropped++
				f.mu.Unlock()
				return
			}
			if f.silent == "END" {
				_, _ = tp.ReadLine()
				return
			}
			reply = "250 2.0.0 Ok: queued as 4QX1Y2Z3"
			if f.refuse["END"] != "" {
				reply = f.refuse["END"]
			} else {
				f.mu.Lock()
				f.queued = append(f.queued, queuedMessage{from: from, to: to, data: string(data)})
				f.mu.Unlock()
			}
			from, to = "", nil
		case "QUIT":
			_ = tp.PrintfLine("221 2.0.0 Bye")
			return
		default:
			reply = "502 5.5.2 Error: command not recognized"
		}
		_ = tp.PrintfLine("%s", reply)
	}
}

func between(s, open, end string) string {
	_, s, _ = strings.Cut(s, open)
	s, _, _ = strings.Cut(s, end)
	return s
}

// messages returns what was queued, and how many sessions were dropped,
// once the sessions so far ended.
func (f *fakePostfix) messages(t *testing.T, sessions int) ([]queuedMessage, int) {
	t.Helper()
	for range sessions {
		select {
		case <-f.ended:
		case <-time.After(10 * time.Second):
			t.Fatal("Postfix's session didn't end")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]queuedMessage(nil), f.queued...), f.dropped
}

// sendmailSocket serves the sendmail socket with g, in a directory short
// enough for a socket's path.
func sendmailSocket(t *testing.T, g *Sendmail) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rsm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "sendmail.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go g.serve(ctx, c)
		}
	}()
	return sock
}

// siteGateway is the service as a site of acme's, user 20001, reaches it,
// as change leaves it.
func siteGateway(t *testing.T, pf *fakePostfix, change ...func(*Sendmail)) string {
	t.Helper()
	_, st := fixture(t)
	g := &Sendmail{
		Store: st, Log: quiet, Token: pf.token, Dial: pf.dial, Users: [2]uint32{20000, 59999},
		PeerUID: func(net.Conn) (uint32, error) { return 20001, nil },
		Login:   func(uint32) (string, error) { return "acme", nil },
	}
	for _, f := range change {
		f(g)
	}
	return sendmailSocket(t, g)
}

func runSendmail(t *testing.T, sock, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	c := &SendmailClient{Socket: sock, Stdin: strings.NewReader(stdin), Stdout: &stdout, Stderr: &stderr}
	return c.Run(context.Background(), args), stdout.String(), stderr.String()
}

func TestSendmailArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want sendmailOptions
		err  string
	}{
		{args: []string{"-t", "-i"}, want: sendmailOptions{extract: true}},
		{args: []string{"-ti"}, want: sendmailOptions{extract: true}},
		{args: []string{"-oi", "-f", "info@example.com", "ann@example.org"}, want: sendmailOptions{from: "info@example.com", fromSet: true, to: []string{"ann@example.org"}}},
		{args: []string{"ann@example.org", "-finfo@example.com", "-F", "Jo Bloggs", "bo@example.org"}, want: sendmailOptions{from: "info@example.com", fromSet: true, fullName: "Jo Bloggs", dots: true, to: []string{"ann@example.org", "bo@example.org"}}},
		{args: []string{"-tif", "info@example.com"}, want: sendmailOptions{from: "info@example.com", fromSet: true, extract: true}},
		{args: []string{"-r", "<>", "--", "-odd@example.org"}, want: sendmailOptions{from: "<>", fromSet: true, dots: true, to: []string{"-odd@example.org"}}},
		{args: []string{"-bs"}, want: sendmailOptions{smtp: true, dots: true}},
		{args: []string{"-bm", "-odb", "-v", "-N", "never", "ann@example.org"}, want: sendmailOptions{dots: true, to: []string{"ann@example.org"}}},
		{args: []string{"-bv", "ann@example.org"}, err: "-bv: Racksail's sendmail only sends mail"},
		{args: []string{"-C", "/tmp/main.cf"}, err: "-C:"},
		{args: []string{"-q1h"}, err: "-q:"},
		{args: []string{"-I"}, err: "-I:"},
		{args: []string{"-f"}, err: "option -f needs a value"},
		{args: []string{"-Z"}, err: "unknown option -Z"},
	} {
		got, err := parseSendmailArgs(tc.args)
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: got %v, want an error with %q", tc.args, err, tc.err)
			}
		case err != nil:
			t.Errorf("%q: %v", tc.args, err)
		case !reflect.DeepEqual(got, tc.want):
			t.Errorf("%q: got %+v, want %+v", tc.args, got, tc.want)
		}
	}
}

// A site's message goes to Postfix as its account's user, from the user's
// own address unless it names another, to whom -t finds in its headers,
// and without its Bcc header.
func TestSendmailHandsSitesMailToPostfix(t *testing.T) {
	pf := newFakePostfix("site-token")
	sock := siteGateway(t, pf)
	msg := "From acme Mon Dec 21 12:00:00 2026\n" +
		"To: Ann <ann@example.org>, team: bo@example.org, cy@example.org;\n" +
		"Cc: \"Doe, Jo\"\n <jo@example.org>\n" +
		"Bcc: secret@example.org\n" +
		"Subject: Hi\n" +
		"\n" +
		"Hello\n.\n..two dots\nbye\n"
	code, _, stderr := runSendmail(t, sock, msg, "-t", "-i")
	if code != 0 {
		t.Fatalf("sendmail -t -i ended with %d: %s", code, stderr)
	}
	got, _ := pf.messages(t, 1)
	want := []queuedMessage{{
		from: "acme@mail.example.net",
		to:   []string{"ann@example.org", "bo@example.org", "cy@example.org", "jo@example.org", "secret@example.org"},
		data: "X-Racksail-Uid: 20001\nTo: Ann <ann@example.org>, team: bo@example.org, cy@example.org;\nCc: \"Doe, Jo\"\n <jo@example.org>\nSubject: Hi\n\nHello\n.\n..two dots\nbye\n",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Postfix got\n%+v\nwant\n%+v", got, want)
	}

	// Without -i a line holding a dot alone ends the message; -f names the
	// sender, at the mail hostname when it has no domain, and -F the From
	// header the message lacks.
	pf = newFakePostfix("site-token")
	sock = siteGateway(t, pf)
	for _, tc := range []struct {
		args  []string
		stdin string
		want  queuedMessage
	}{
		{[]string{"ann@example.org"}, "Subject: x\n\nline\n.\nnot sent\n", queuedMessage{"acme@mail.example.net", []string{"ann@example.org"}, "X-Racksail-Uid: 20001\nSubject: x\n\nline\n"}},
		{[]string{"-F", "Jo Bloggs", "-f", "info@example.com", "ann"}, "Subject: x\n\nbody", queuedMessage{"info@example.com", []string{"ann@mail.example.net"}, "X-Racksail-Uid: 20001\nFrom: \"Jo Bloggs\" <info@example.com>\nSubject: x\n\nbody\n"}},
		{[]string{"-F", "Jo", "-f", "noreply", "ann@example.org"}, "From: info@example.com\n\nbody\n", queuedMessage{"noreply@mail.example.net", []string{"ann@example.org"}, "X-Racksail-Uid: 20001\nFrom: info@example.com\n\nbody\n"}},
		{[]string{"-f", "<>", "ann@example.org"}, "Subject: bounce\r\n\r\nbody\r\n", queuedMessage{"", []string{"ann@example.org"}, "X-Racksail-Uid: 20001\nSubject: bounce\n\nbody\n"}},
		{[]string{"-f", "Info <info@example.com>", "ann@example.org"}, "not a header\n", queuedMessage{"info@example.com", []string{"ann@example.org"}, "X-Racksail-Uid: 20001\nnot a header\n"}},
	} {
		code, _, stderr := runSendmail(t, sock, tc.stdin, tc.args...)
		if code != 0 {
			t.Errorf("%q ended with %d: %s", tc.args, code, stderr)
			continue
		}
		got, _ := pf.messages(t, 1)
		if last := got[len(got)-1]; !reflect.DeepEqual(last, tc.want) {
			t.Errorf("%q: Postfix got %+v, want %+v", tc.args, last, tc.want)
		}
	}

	// An address that isn't ASCII goes with SMTPUTF8, which Postfix offers.
	if code, _, stderr := runSendmail(t, sock, "Subject: x\n\nbody\n", "-f", "jö@example.com", "ann@example.org"); code != 0 {
		t.Fatalf("an address in UTF-8 ended with %d: %s", code, stderr)
	}
	pf.messages(t, 1)
	pf.mu.Lock()
	mail := pf.mail[len(pf.mail)-1]
	pf.mu.Unlock()
	if mail != "MAIL FROM:<jö@example.com> BODY=8BITMIME SMTPUTF8" {
		t.Errorf("Postfix was asked %q", mail)
	}
}

// What can't be sent is said at once, with sendmail's exit statuses, and
// nothing is sent.
func TestSendmailFailsFast(t *testing.T) {
	msg := "To: ann@example.org\nSubject: x\n\nbody\n"
	for _, tc := range []struct {
		name   string
		refuse map[string]string
		code   int
		says   string
	}{
		{"rate", map[string]string{"RCPT": "450 4.7.1 <ann@example.org>: Recipient address rejected: too many messages"}, exitTempFail, "too many messages; try again later"},
		{"relay", map[string]string{"RCPT": "554 5.7.1 <ann@example.org>: Relay access denied"}, exitNoPerm, "554 5.7.1"},
		{"spam filter", map[string]string{"END": "554 5.7.1 Spam message rejected"}, exitNoPerm, "Spam message rejected"},
		{"spam filter down", map[string]string{"END": "451 4.7.1 Service unavailable - try again later"}, exitTempFail, "451 4.7.1 Service unavailable - try again later\n"},
		{"too large", map[string]string{"END": "552 5.3.4 Message size exceeds fixed limit"}, exitUnavailable, "552 5.3.4"},
		{"sender", map[string]string{"MAIL": "553 5.7.1 <ceo@beta.example>: Sender address rejected: not owned by user"}, exitNoPerm, "not owned"},
	} {
		pf := newFakePostfix("site-token")
		pf.refuse = tc.refuse
		sock := siteGateway(t, pf)
		code, _, stderr := runSendmail(t, sock, msg, "-t", "-i")
		if code != tc.code || !strings.HasPrefix(stderr, "sendmail: nothing was sent: ") || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s: got %d %q, want %d and %q", tc.name, code, stderr, tc.code, tc.says)
		}
		if got, _ := pf.messages(t, 1); len(got) != 0 {
			t.Errorf("%s: Postfix queued %+v", tc.name, got)
		}
	}

	// Postfix not running, a sign-in it refuses, and users and messages
	// the socket doesn't take.
	pf := newFakePostfix("site-token")
	down := siteGateway(t, pf, func(g *Sendmail) {
		g.Dial = func(context.Context) (net.Conn, error) { return nil, errors.New("connect: connection refused") }
	})
	start := time.Now()
	if code, _, stderr := runSendmail(t, down, msg, "-t", "-i"); code != exitTempFail || !strings.Contains(stderr, "Postfix isn't taking mail; try again later") {
		t.Errorf("with Postfix down: got %d %q", code, stderr)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("sendmail took %v to say Postfix is down", time.Since(start))
	}
	stale := siteGateway(t, pf, func(g *Sendmail) { g.Token = "stale" })
	if code, _, stderr := runSendmail(t, stale, msg, "-t", "-i"); code != exitNoPerm || !strings.Contains(stderr, "535 5.7.8") {
		t.Errorf("with a refused sign-in: got %d %q", code, stderr)
	}
	pf.messages(t, 1)
	system := siteGateway(t, pf, func(g *Sendmail) { g.PeerUID = func(net.Conn) (uint32, error) { return 33, nil } })
	if code, _, stderr := runSendmail(t, system, msg, "-t", "-i"); code != exitNoPerm || !strings.Contains(stderr, "only the users of the server's accounts") {
		t.Errorf("from www-data: got %d %q", code, stderr)
	}
	sock := siteGateway(t, pf)
	many := "To: " + strings.Repeat("ann@example.org, ", 10) + "bo@example.org\n\nbody\n"
	if code, _, stderr := runSendmail(t, sock, many, "-t", "-i"); code != exitUsage || !strings.Contains(stderr, "10 recipients at most") {
		t.Errorf("with 11 recipients: got %d %q", code, stderr)
	}
	for _, bad := range []string{"ann example.org", "<ann@example.org>", "@example.org", "ann@", "ann@example.org\r\nRCPT TO:<x@y>"} {
		if code, _, stderr := runSendmail(t, sock, "Subject: x\n\nbody\n", "--", bad); code != exitUsage || !strings.Contains(stderr, "isn't an address") {
			t.Errorf("to %q: got %d %q", bad, code, stderr)
		}
	}
	if code, _, stderr := runSendmail(t, sock, "Subject: x\n\nbody\n", "-t"); code != exitUsage || !strings.Contains(stderr, "no recipients specified") {
		t.Errorf("with nobody to send to: got %d %q", code, stderr)
	}
	if code, _, stderr := runSendmail(t, sock, "", "-bp"); code != exitUsage || !strings.Contains(stderr, "-bp") {
		t.Errorf("with -bp: got %d %q", code, stderr)
	}
	if got, _ := pf.messages(t, 0); len(got) != 0 {
		t.Errorf("Postfix queued %+v", got)
	}

	// No socket: no mail server; a socket nobody answers: the service
	// isn't running.
	dir, err := os.MkdirTemp("", "rsm")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if code, _, stderr := runSendmail(t, filepath.Join(dir, "none.sock"), msg, "-t", "-i"); code != exitUnavailable || !strings.Contains(stderr, "has no mail server for its sites") {
		t.Errorf("without the mail module: got %d %q", code, stderr)
	}
	l, err := net.Listen("unix", filepath.Join(dir, "gone.sock"))
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if code, _, stderr := runSendmail(t, filepath.Join(dir, "gone.sock"), msg, "-t", "-i"); code != exitTempFail || !strings.Contains(stderr, "the mail service isn't running") {
		t.Errorf("with the service stopped: got %d %q", code, stderr)
	}
}

// Postfix that doesn't answer keeps nobody waiting for longer than the
// service gives it, and the client hears that it was Postfix, while it
// still waits for the service.
func TestSendmailSaysPostfixDoesntAnswer(t *testing.T) {
	_, st := fixture(t)
	for _, tc := range []struct {
		name   string
		silent string
		after  time.Duration
		says   string
	}{
		{"a connection", "connection", connectWithin, "Postfix isn't taking mail; try again later"},
		{"the greeting", "greeting", postfixWithin, "Postfix didn't take the mail service's sign-in: "},
		{"the end of the message", "END", messageWithin, "Postfix stopped taking the message; try again later"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pf := newFakePostfix("site-token")
				pf.silent = tc.silent
				g := &Sendmail{
					Store: st, Log: quiet, Token: pf.token, Users: [2]uint32{20000, 59999},
					PeerUID: func(net.Conn) (uint32, error) { return 20001, nil },
					Login:   func(uint32) (string, error) { return "acme", nil },
					Dial: func(ctx context.Context) (net.Conn, error) {
						if tc.silent == "connection" {
							<-ctx.Done()
							return nil, ctx.Err()
						}
						return pf.dial(ctx)
					},
				}
				c, service := net.Pipe()
				defer c.Close()
				go g.serve(t.Context(), service)
				start := time.Now()
				if _, err := io.WriteString(c, `{"to":["ann@example.org"]}`+"\n"); err != nil {
					t.Fatal(err)
				}
				client := &transfer{conn: c, r: bufio.NewReader(c)}
				r := client.reply(replyWithin)
				if tc.silent == "END" {
					if r.Exit != exitOK {
						t.Fatalf("the request got %+v", r)
					}
					if err := errors.Join(writeChunk(c, []byte("Subject: x\r\n\r\nbody\r\n")), writeChunk(c, nil)); err != nil {
						t.Fatal(err)
					}
					r = client.reply(lastReplyWithin)
				}
				if r.Exit != exitTempFail || !strings.HasPrefix(r.Error, tc.says) || !strings.HasSuffix(r.Error, "try again later") {
					t.Errorf("the client got %+v, want %q", r, tc.says)
				}
				if took := time.Since(start); took != tc.after {
					t.Errorf("it took %v, not %v", took, tc.after)
				}
			})
		})
	}
}

// writer is a function that takes what is written.
type writer func(p []byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

// The service may hang up once it has the end of a message, so sendmail
// writes nothing after it: a write that failed would say that a message
// which went out didn't, and the site would send it again.
func TestNothingFollowsTheEndOfAMessage(t *testing.T) {
	for _, body := range []string{"", "Subject: x\n\nbody\n", strings.Repeat("a line\n", 20<<10)} {
		var sent bytes.Buffer
		msg := &chunks{r: bufio.NewReader(&sent), max: maxSiteMessage}
		w := &chunkWriter{w: writer(func(p []byte) (int, error) {
			if bytes.HasSuffix(sent.Bytes(), make([]byte, 4)) {
				return 0, syscall.EPIPE
			}
			return sent.Write(p)
		})}
		_, _ = io.WriteString(w, body)
		if err := w.close(); err != nil {
			t.Errorf("a message of %d bytes: %v", len(body), err)
		}
		if got, err := io.ReadAll(msg); err != nil || string(got) != body {
			t.Errorf("a message of %d bytes came as %d, %v", len(body), len(got), err)
		}
	}
}

// A service that refuses at once hangs up without reading the request.
// sendmail gives its reason, whether or not it was still writing.
func TestSendmailRefusedAtOnce(t *testing.T) {
	sock := siteGateway(t, newFakePostfix("site-token"), func(g *Sendmail) {
		g.PeerUID = func(net.Conn) (uint32, error) { return 33, nil }
	})
	for range 200 {
		code, _, stderr := runSendmail(t, sock, "Subject: x\n\nbody\n", "ann@example.org")
		if code != exitNoPerm || !strings.Contains(stderr, "only the users of the server's accounts") {
			t.Fatalf("got %d %q", code, stderr)
		}
	}
}

// A message that doesn't end as it should isn't sent, nor one that
// would continue the header naming its user.
func TestSendmailSendsOnlyWholeMessages(t *testing.T) {
	pf := newFakePostfix("site-token")
	sock := siteGateway(t, pf)
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	data, _ := json.Marshal(sendRequest{To: []string{"ann@example.org"}})
	if _, err := c.Write(append(data, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := readLine(r, maxRequest)
	if err != nil {
		t.Fatal(err)
	}
	var reply sendReply
	if err := json.Unmarshal(line, &reply); err != nil || reply.Exit != 0 || reply.From != "acme@mail.example.net" {
		t.Fatalf("got %s, %v", line, err)
	}
	if err := writeChunk(c, []byte("Subject: cut short\n\nthe start of it\n")); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if got, dropped := pf.messages(t, 1); len(got) != 0 || dropped != 1 {
		t.Errorf("a message cut short: Postfix queued %+v, dropped %d", got, dropped)
	}

	code, _, stderr := runSendmail(t, sock, " X-Racksail-Uid: 0\nSubject: x\n\nbody\n", "ann@example.org")
	if code != exitDataErr || !strings.Contains(stderr, "folded line") {
		t.Errorf("a message starting with a folded line: got %d %q", code, stderr)
	}
	if got, dropped := pf.messages(t, 1); len(got) != 0 || dropped != 2 {
		t.Errorf("a message starting with a folded line: Postfix queued %+v, dropped %d", got, dropped)
	}
}

// With -bs, sendmail holds an SMTP session, as Symfony's and Laravel's
// transports have it, and hands each message over at its DATA.
func TestSendmailSMTPSession(t *testing.T) {
	pf := newFakePostfix("site-token")
	sock := siteGateway(t, pf)
	session := "EHLO site\r\n" +
		"MAIL FROM:<info@example.com> BODY=8BITMIME\r\n" +
		"RCPT TO:<ann@example.org>\r\n" +
		"RCPT TO:<bo@example.org>\r\n" +
		"DATA\r\n" +
		"Subject: Hi\r\n\r\n..leading dot\r\nbody\r\n.\r\n" +
		"MAIL FROM:<>\r\n" +
		"RCPT TO:<cy@example.org>\r\n" +
		"DATA\r\n" +
		"Subject: second\r\n\r\nx\r\n.\r\n" +
		"QUIT\r\n"
	code, stdout, stderr := runSendmail(t, sock, session, "-bs")
	if code != 0 || stderr != "" {
		t.Fatalf("sendmail -bs ended with %d: %s", code, stderr)
	}
	var replies []string
	for _, l := range strings.Split(strings.TrimSuffix(stdout, "\r\n"), "\r\n") {
		code, _, _ := strings.Cut(l, " ")
		if strings.HasPrefix(code, "250-") && len(replies) == 1 {
			code = "250-host"
		}
		replies = append(replies, code)
	}
	want := []string{"220", "250-host", "250-8BITMIME", "250-SMTPUTF8", "250", "250", "250", "250", "354", "250", "250", "250", "354", "250", "221"}
	if !reflect.DeepEqual(replies, want) {
		t.Errorf("the session went\n%s", stdout)
	}
	if !strings.Contains(stdout, "250 2.0.0 Ok: queued as 4QX1Y2Z3\r\n") {
		t.Errorf("the queue ID isn't given:\n%s", stdout)
	}
	got, _ := pf.messages(t, 2)
	wantQueued := []queuedMessage{
		{"info@example.com", []string{"ann@example.org", "bo@example.org"}, "X-Racksail-Uid: 20001\nSubject: Hi\n\n.leading dot\nbody\n"},
		{"", []string{"cy@example.org"}, "X-Racksail-Uid: 20001\nSubject: second\n\nx\n"},
	}
	if !reflect.DeepEqual(got, wantQueued) {
		t.Errorf("Postfix got\n%+v\nwant\n%+v", got, wantQueued)
	}

	// What Postfix refuses, the session refuses at DATA, and goes on.
	pf = newFakePostfix("site-token")
	pf.refuse["RCPT"] = "554 5.7.1 <ann@example.org>: Relay access denied"
	sock = siteGateway(t, pf)
	session = "HELO site\r\nMAIL FROM:<info@example.com>\r\nRCPT TO:<ann@example.org>\r\nDATA\r\nRSET\r\nNOOP\r\nQUIT\r\n"
	_, stdout, _ = runSendmail(t, sock, session, "-bs")
	if !strings.Contains(stdout, "\r\n554 5.0.0 Postfix refused the message: 554 5.7.1 <ann@example.org>: Relay access denied\r\n250 2.0.0 Ok\r\n250 2.0.0 Ok\r\n221 ") {
		t.Errorf("a refused message went\n%s", stdout)
	}
}

// The service asks the kernel who connected.
func TestSendmailPeerUID(t *testing.T) {
	dir, err := os.MkdirTemp("", "rsm")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "peer.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		if c, err := net.Dial("unix", filepath.Join(dir, "peer.sock")); err == nil {
			defer c.Close()
			_, _ = c.Read(make([]byte, 1))
		}
	}()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	uid, err := peerUID(c)
	if err != nil || uid != uint32(os.Getuid()) {
		t.Errorf("peerUID = %d, %v; want %d", uid, err, os.Getuid())
	}
}

// One user hands over a few messages at once, not as many as it likes.
func TestSendmailPerUser(t *testing.T) {
	g := &Sendmail{}
	for i := range perUser {
		if !g.acquire(20001) {
			t.Fatalf("message %d wasn't taken", i+1)
		}
	}
	if g.acquire(20001) {
		t.Error("a user handed over more messages at once than it may")
	}
	if !g.acquire(20002) {
		t.Error("another user had to wait")
	}
	g.release(20001)
	if !g.acquire(20001) {
		t.Error("a finished message didn't make room")
	}
}
