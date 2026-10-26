package mailauth

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// What the mail service and the mail tool read comes from outside: Postfix
// and Cyrus pass on what clients send, and imports read what other servers
// answer. Reading it never panics or hangs, whatever it holds.

// converse feeds a server's handler a client's bytes, reading what it
// answers, until it hangs up.
func converse(t *testing.T, handle func(context.Context, net.Conn), input []byte) {
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handle(context.Background(), server)
	}()
	go func() { _, _ = io.Copy(io.Discard, client) }()
	go func() {
		_, _ = client.Write(input)
		client.Close()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the handler didn't finish on %q", input)
	}
}

func FuzzSASL(f *testing.F) {
	_, st := fixture(f)
	a := &Authenticator{Store: st, Log: quiet}
	var b bytes.Buffer
	_ = WriteSASLRequest(&b, SASLRequest{Login: "jo", Password: "correct horse", Service: "smtp", Realm: "example.com"})
	f.Add(b.Bytes())
	f.Add([]byte{0xff, 0xff, 'a'})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		converse(t, func(ctx context.Context, c net.Conn) { serveSASL(ctx, a, Public, c) }, data)
	})
}

func FuzzSocketmap(f *testing.F) {
	_, st := fixture(f)
	m := &Maps{Store: st, Log: quiet}
	for _, req := range []string{MapDomain + " example.com", MapSenders + " jo@example.com", MapSRSOut + " out@elsewhere.example", MapSRSIn + " SRS0=abcd=ZZ=elsewhere.example=out@mail.example.net", MapRelayAuth + " @example.com"} {
		f.Add([]byte(Netstring(req)))
	}
	f.Add([]byte("99999999999999999999:x,"))
	f.Add([]byte("5:ab"))
	f.Fuzz(func(t *testing.T, data []byte) {
		converse(t, func(ctx context.Context, c net.Conn) { serveMaps(ctx, m, c) }, data)
	})
}

func FuzzPolicy(f *testing.F) {
	_, st := fixture(f)
	p := &Policy{Store: st, Rates: NewRates(), Log: quiet}
	f.Add([]byte("request=smtpd_access_policy\nprotocol_state=END-OF-MESSAGE\nsasl_username=jo@example.com\nsender=jo@example.com\nrecipient_count=3\n\n"))
	f.Add([]byte("sasl_username=racksail-platform\nrecipient_count=-1\n\nsasl_username=JO@EXAMPLE.COM\nrecipient_count=99999999999999999999\n\n"))
	f.Add([]byte("=\n=\n\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		converse(t, func(ctx context.Context, c net.Conn) { servePolicy(ctx, p, c) }, data)
		attrs, err := ParsePolicyRequest(bufio.NewReader(bytes.NewReader(data)))
		if err == nil && attrs != nil {
			_ = p.Decide(attrs, time.Now())
		}
	})
}

func FuzzLMTP(f *testing.F) {
	_, st := fixture(f)
	rp := &Reports{Store: st, Dir: f.TempDir(), MaxQueued: 5, Log: quiet}
	f.Add([]byte("LHLO mail.example.net\r\nMAIL FROM:<noreply@google.com>\r\nRCPT TO:<reports@mail.example.net>\r\nDATA\r\nSubject: report\r\n\r\n..dotted\r\n.\r\nQUIT\r\n"))
	f.Add([]byte("RCPT TO:<REPORTS@mail.example.net> SIZE=1\r\nDATA\r\n.\r\nRSET\r\nNOOP\r\nRCPT TO:\r\nRCPT\r\nMAIL\r\n"))
	f.Add([]byte("DATA\r\n\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		converse(t, func(ctx context.Context, c net.Conn) { serveLMTP(ctx, rp, c) }, data)
	})
}

// scripted is a connection to a server that answers with a script,
// whatever it is sent.
type scripted struct {
	io.Reader
	net.Conn
}

func (s scripted) Read(p []byte) (int, error)     { return s.Reader.Read(p) }
func (scripted) Write(p []byte) (int, error)      { return len(p), nil }
func (scripted) Close() error                     { return nil }
func (scripted) SetDeadline(time.Time) error      { return nil }
func (scripted) SetReadDeadline(time.Time) error  { return nil }
func (scripted) SetWriteDeadline(time.Time) error { return nil }
func (scripted) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (scripted) RemoteAddr() net.Addr             { return &net.TCPAddr{} }

// FuzzIMAPClient answers the IMAP client, as the server an import copies
// from does, with anything at all.
func FuzzIMAPClient(f *testing.F) {
	f.Add([]byte("* CAPABILITY IMAP4rev1 LITERAL+\r\na1 OK done\r\n* LIST (\\HasNoChildren) \"/\" INBOX\r\n* LIST (\\Noselect) \".\" {4}\r\nWork\r\na2 OK\r\n" +
		"* 2 EXISTS\r\na3 OK [READ-ONLY]\r\n* 1 FETCH (UID 7 FLAGS (\\Seen) INTERNALDATE \"01-Jan-2024 10:00:00 +0000\" BODY[] {5}\r\nhello)\r\na4 OK\r\n"))
	f.Add([]byte("a1\r\n"))
	f.Add([]byte("* )\r\n"))
	f.Add([]byte("* {-5}\r\n"))
	f.Add([]byte("* {99999999999}\r\n"))
	f.Add([]byte("* ((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((((x\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		conn := scripted{Reader: bytes.NewReader(data)}
		c := &IMAPClient{conn: conn, r: bufio.NewReader(conn), w: bufio.NewWriter(conn), timeout: time.Second}
		if c.capabilities() != nil {
			return
		}
		if _, err := c.List(); err != nil {
			return
		}
		if _, err := c.Select("INBOX", true); err != nil {
			return
		}
		_, _ = c.UIDFetch("1:*", "(UID FLAGS INTERNALDATE BODY.PEEK[])")
	})
}

func FuzzParseIMAP(f *testing.F) {
	f.Add([]byte(`* 1 FETCH (UID 7 BODY[HEADER.FIELDS (MESSAGE-ID)] {4}` + "\r\nab\r\n" + `)`))
	f.Add([]byte(`* LIST (\HasNoChildren) "/" "a \"quoted\" name"`))
	f.Add([]byte(`* )`))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = parseIMAP(data)
		_, _ = literalLength(data)
	})
}
