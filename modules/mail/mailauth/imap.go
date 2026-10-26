package mailauth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// A small IMAP client: what the mail tool needs to keep Cyrus's mailboxes
// as its administrator and to copy mail from another server. It speaks
// IMAP4rev1 with LITERAL+ when the server offers it.

// Where Cyrus listens for the tool and webmail, on loopback only, where it
// takes passwords without TLS.
const (
	LocalIMAP  = "127.0.0.1:10143"
	LocalSieve = "127.0.0.1:14190"
)

// Connection security.
const (
	SecurityNone     = "none"
	SecuritySTARTTLS = "starttls"
	SecurityTLS      = "tls"
)

// maxLiteral bounds one literal the client reads, a message or a script.
const maxLiteral = 256 << 20

// IMAPClient is a connection to an IMAP server.
type IMAPClient struct {
	conn    net.Conn
	r       *bufio.Reader
	w       *bufio.Writer
	tag     int
	caps    map[string]bool
	timeout time.Duration
}

// IMAPError is a NO or BAD answer.
type IMAPError struct {
	Status, Text string
}

func (e *IMAPError) Error() string { return "IMAP " + e.Status + ": " + e.Text }

// DialIMAP connects to an IMAP server. serverName is the name the
// server's certificate must be for; insecure skips checking it, as for
// Cyrus on loopback.
func DialIMAP(ctx context.Context, addr, security, serverName string, insecure bool) (*IMAPClient, error) {
	d := net.Dialer{Timeout: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{ServerName: serverName, InsecureSkipVerify: insecure, MinVersion: tls.VersionTLS12}
	if security == SecurityTLS {
		tc := tls.Client(conn, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, err
		}
		conn = tc
	}
	c := &IMAPClient{conn: conn, r: bufio.NewReader(conn), w: bufio.NewWriter(conn), timeout: 5 * time.Minute}
	greeting, err := c.readLine()
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !strings.HasPrefix(string(greeting), "* OK") && !strings.HasPrefix(string(greeting), "* PREAUTH") {
		conn.Close()
		return nil, errors.New("the server didn't greet as an IMAP server does")
	}
	if err := c.capabilities(); err != nil {
		c.Close()
		return nil, err
	}
	if security == SecuritySTARTTLS {
		if _, err := c.Do("STARTTLS"); err != nil {
			c.Close()
			return nil, err
		}
		tc := tls.Client(c.conn, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			c.Close()
			return nil, err
		}
		c.conn, c.r, c.w = tc, bufio.NewReader(tc), bufio.NewWriter(tc)
		if err := c.capabilities(); err != nil {
			c.Close()
			return nil, err
		}
	}
	return c, nil
}

// Close ends the connection, logging out first.
func (c *IMAPClient) Close() error {
	_, _ = c.Do("LOGOUT")
	return c.conn.Close()
}

func (c *IMAPClient) capabilities() error {
	lines, err := c.Do("CAPABILITY")
	if err != nil {
		return err
	}
	c.caps = map[string]bool{}
	for _, l := range lines {
		if len(l) > 1 && strings.EqualFold(atom(l[1]), "CAPABILITY") {
			for _, v := range l[2:] {
				c.caps[strings.ToUpper(atom(v))] = true
			}
		}
	}
	return nil
}

// Has reports whether the server offers a capability.
func (c *IMAPClient) Has(capability string) bool { return c.caps[strings.ToUpper(capability)] }

// Login signs in with SASL PLAIN, as authcid, acting as authzid when it is
// set and the server lets authcid act for others.
func (c *IMAPClient) Login(authzid, authcid, password string) error {
	resp := base64.StdEncoding.EncodeToString([]byte(authzid + "\x00" + authcid + "\x00" + password))
	if c.Has("SASL-IR") {
		_, err := c.Do("AUTHENTICATE PLAIN " + resp)
		return err
	}
	if authzid == "" {
		_, err := c.Do("LOGIN", Quote(authcid), Quote(password))
		return err
	}
	tag := c.nextTag()
	if err := c.send(tag + " AUTHENTICATE PLAIN\r\n"); err != nil {
		return err
	}
	line, err := c.readLine()
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(line, []byte("+")) {
		return &IMAPError{Status: "NO", Text: string(line)}
	}
	if err := c.send(resp + "\r\n"); err != nil {
		return err
	}
	_, err = c.wait(tag)
	return err
}

// Literal is a command argument sent as a literal, such as a message.
type Literal []byte

// Quoted is a command argument quoted as a string, or sent as a literal
// when it can't be quoted.
type quoted string

// Quote quotes a string argument.
func Quote(s string) any { return quoted(s) }

func (c *IMAPClient) nextTag() string {
	c.tag++
	return "r" + strconv.Itoa(c.tag)
}

func (c *IMAPClient) send(s string) error {
	_ = c.conn.SetDeadline(time.Now().Add(c.timeout))
	if _, err := c.w.WriteString(s); err != nil {
		return err
	}
	return c.w.Flush()
}

// Do sends a command made of its arguments, separated by spaces, and
// returns the untagged responses it got, each parsed into values: atoms
// and quoted strings as strings, literals as []byte, lists as []any and
// NIL as nil. A NO or BAD answer is an *IMAPError.
func (c *IMAPClient) Do(verb string, args ...any) ([][]any, error) {
	tag := c.nextTag()
	line := tag + " " + verb
	for _, a := range args {
		switch v := a.(type) {
		case quoted:
			if needsLiteral(string(v)) {
				if err := c.literal(&line, []byte(v)); err != nil {
					return nil, err
				}
				continue
			}
			line += ` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(string(v)) + `"`
		case Literal:
			if err := c.literal(&line, v); err != nil {
				return nil, err
			}
		case string:
			line += " " + v
		default:
			return nil, fmt.Errorf("an IMAP argument of type %T", a)
		}
	}
	if err := c.send(line + "\r\n"); err != nil {
		return nil, err
	}
	return c.wait(tag)
}

// literal sends what the command has so far with a literal, waiting for
// the server to ask for it unless it takes LITERAL+.
func (c *IMAPClient) literal(line *string, data []byte) error {
	if c.Has("LITERAL+") {
		*line += fmt.Sprintf(" {%d+}\r\n", len(data)) + string(data)
		return nil
	}
	if err := c.send(*line + fmt.Sprintf(" {%d}\r\n", len(data))); err != nil {
		return err
	}
	resp, err := c.readLine()
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(resp, []byte("+")) {
		return &IMAPError{Status: "NO", Text: string(resp)}
	}
	if err := c.send(string(data)); err != nil {
		return err
	}
	*line = ""
	return nil
}

func needsLiteral(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return true
		}
	}
	return false
}

// wait reads responses up to the tagged one.
func (c *IMAPClient) wait(tag string) ([][]any, error) {
	var untagged [][]any
	for {
		line, err := c.readLine()
		if err != nil {
			return nil, err
		}
		values, err := parseIMAP(line)
		if err != nil {
			return nil, err
		}
		if len(values) == 0 {
			continue
		}
		first := atom(values[0])
		switch {
		case first == "*":
			untagged = append(untagged, values)
		case first == "+":
		case first == tag:
			if len(values) < 2 {
				return untagged, &IMAPError{Status: "BAD", Text: "a response without its status"}
			}
			status := strings.ToUpper(atom(values[1]))
			if status == "OK" {
				return untagged, nil
			}
			return untagged, &IMAPError{Status: status, Text: textAfter(line, 2)}
		}
	}
}

// textAfter returns a response line from its nth space on.
func textAfter(line []byte, n int) string {
	s := string(line)
	for range n {
		_, s, _ = strings.Cut(s, " ")
	}
	return clip(s)
}

// readLine reads a logical line: a line and the literals it announces,
// with what follows each.
func (c *IMAPClient) readLine() ([]byte, error) {
	_ = c.conn.SetDeadline(time.Now().Add(c.timeout))
	var out []byte
	for {
		part, err := c.r.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		part = bytes.TrimRight(part, "\r\n")
		out = append(out, part...)
		n, ok := literalLength(part)
		if !ok {
			return out, nil
		}
		if n > maxLiteral || len(out)+n > maxLiteral {
			return nil, fmt.Errorf("the IMAP server sent a literal of %d bytes", n)
		}
		// The buffer grows with what arrives rather than with what the
		// server announced.
		var lit bytes.Buffer
		if _, err := io.CopyN(&lit, c.r, int64(n)); err != nil {
			return nil, err
		}
		out = append(out, "\r\n"...)
		out = append(out, lit.Bytes()...)
	}
}

// literalLength reads a {n} at the end of a line.
func literalLength(line []byte) (int, bool) {
	if len(line) < 3 || line[len(line)-1] != '}' {
		return 0, false
	}
	open := bytes.LastIndexByte(line, '{')
	if open < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(string(line[open+1:len(line)-1]), "+"))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// maxNesting bounds how deep lists nest in a response.
const maxNesting = 64

// parseIMAP parses a logical line into values.
func parseIMAP(line []byte) ([]any, error) {
	p := &imapParser{s: line}
	var out []any
	for {
		p.skipSpaces()
		if p.i >= len(p.s) {
			return out, nil
		}
		v, err := p.value()
		if err != nil {
			return out, err
		}
		out = append(out, v)
	}
}

type imapParser struct {
	s     []byte
	i     int
	depth int
}

func (p *imapParser) skipSpaces() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func (p *imapParser) value() (any, error) {
	if p.i >= len(p.s) {
		return nil, errors.New("IMAP response ended early")
	}
	switch p.s[p.i] {
	case ')':
		return nil, errors.New("IMAP list ended that didn't begin")
	case '(':
		if p.depth >= maxNesting {
			return nil, errors.New("IMAP lists nested too deep")
		}
		p.depth++
		defer func() { p.depth-- }()
		p.i++
		var list []any
		for {
			p.skipSpaces()
			if p.i >= len(p.s) {
				return nil, errors.New("IMAP list without its end")
			}
			if p.s[p.i] == ')' {
				p.i++
				return list, nil
			}
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
	case '"':
		p.i++
		var b []byte
		for p.i < len(p.s) {
			ch := p.s[p.i]
			p.i++
			switch ch {
			case '\\':
				if p.i < len(p.s) {
					b = append(b, p.s[p.i])
					p.i++
				}
			case '"':
				return string(b), nil
			default:
				b = append(b, ch)
			}
		}
		return nil, errors.New("IMAP string without its end")
	case '{':
		end := bytes.IndexByte(p.s[p.i:], '}')
		if end < 0 {
			return nil, errors.New("IMAP literal without its length")
		}
		n, err := strconv.Atoi(strings.TrimSuffix(string(p.s[p.i+1:p.i+end]), "+"))
		if err != nil || n < 0 {
			return nil, errors.New("IMAP literal with a length that isn't one")
		}
		start := p.i + end + 1 + 2
		if start+n > len(p.s) {
			return nil, errors.New("IMAP literal shorter than announced")
		}
		p.i = start + n
		return bytes.Clone(p.s[start : start+n]), nil
	}
	// An atom runs to a space or a parenthesis, except inside brackets, as
	// in BODY[HEADER.FIELDS (MESSAGE-ID)].
	start := p.i
	depth := 0
	for p.i < len(p.s) {
		ch := p.s[p.i]
		switch {
		case ch == '[':
			depth++
		case ch == ']' && depth > 0:
			depth--
		case depth == 0 && (ch == ' ' || ch == ')' || ch == '('):
			word := string(p.s[start:p.i])
			if strings.EqualFold(word, "NIL") {
				return nil, nil
			}
			return word, nil
		}
		p.i++
	}
	word := string(p.s[start:p.i])
	if strings.EqualFold(word, "NIL") {
		return nil, nil
	}
	return word, nil
}

// atom returns a value as a string, empty for anything else.
func atom(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	}
	return ""
}

// Folder is a folder an IMAP server lists.
type Folder struct {
	Name      string
	Delimiter string
	Flags     []string
}

// List lists the folders.
func (c *IMAPClient) List() ([]Folder, error) {
	lines, err := c.Do("LIST", Quote(""), Quote("*"))
	if err != nil {
		return nil, err
	}
	var out []Folder
	for _, l := range lines {
		if len(l) < 5 || !strings.EqualFold(atom(l[1]), "LIST") {
			continue
		}
		mb := Folder{Delimiter: atom(l[3]), Name: atom(l[4])}
		if flags, ok := l[2].([]any); ok {
			for _, f := range flags {
				mb.Flags = append(mb.Flags, atom(f))
			}
		}
		out = append(out, mb)
	}
	return out, nil
}

// Select opens a folder, read-only with examine, and returns how many
// messages it has.
func (c *IMAPClient) Select(name string, examine bool) (int, error) {
	verb := "SELECT"
	if examine {
		verb = "EXAMINE"
	}
	lines, err := c.Do(verb, Quote(name))
	if err != nil {
		return 0, err
	}
	for _, l := range lines {
		if len(l) >= 3 && strings.EqualFold(atom(l[2]), "EXISTS") {
			n, _ := strconv.Atoi(atom(l[1]))
			return n, nil
		}
	}
	return 0, nil
}

// FetchedMessage is what a FETCH answered about one message.
type FetchedMessage struct {
	UID       int
	Flags     []string
	Date      string
	Size      int
	MessageID string
	Body      []byte
}

// UIDFetch fetches items of the messages in a UID set, such as 1:*.
func (c *IMAPClient) UIDFetch(set, items string) ([]FetchedMessage, error) {
	lines, err := c.Do("UID FETCH", set, items)
	if err != nil {
		return nil, err
	}
	var out []FetchedMessage
	for _, l := range lines {
		if len(l) < 4 || !strings.EqualFold(atom(l[2]), "FETCH") {
			continue
		}
		data, ok := l[3].([]any)
		if !ok {
			continue
		}
		var m FetchedMessage
		for i := 0; i+1 < len(data); i += 2 {
			key := strings.ToUpper(atom(data[i]))
			switch {
			case key == "UID":
				m.UID, _ = strconv.Atoi(atom(data[i+1]))
			case key == "FLAGS":
				if flags, ok := data[i+1].([]any); ok {
					for _, f := range flags {
						m.Flags = append(m.Flags, atom(f))
					}
				}
			case key == "INTERNALDATE":
				m.Date = atom(data[i+1])
			case key == "RFC822.SIZE":
				m.Size, _ = strconv.Atoi(atom(data[i+1]))
			case strings.HasPrefix(key, "BODY[HEADER.FIELDS"):
				m.MessageID = headerValue(data[i+1], "Message-ID")
			case key == "BODY[]":
				switch b := data[i+1].(type) {
				case []byte:
					m.Body = b
				case string:
					m.Body = []byte(b)
				}
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// headerValue finds a header in fetched header fields.
func headerValue(v any, name string) string {
	raw := atom(v)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		k, val, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), name) {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

// Append adds a message to a folder with its flags and date.
func (c *IMAPClient) Append(folder string, flags []string, date string, message []byte) error {
	args := []any{Quote(folder)}
	var keep []string
	for _, f := range flags {
		if !strings.EqualFold(f, `\Recent`) && f != "" {
			keep = append(keep, f)
		}
	}
	args = append(args, "("+strings.Join(keep, " ")+")")
	if date != "" {
		args = append(args, Quote(date))
	}
	args = append(args, Literal(message))
	_, err := c.Do("APPEND", args...)
	return err
}
