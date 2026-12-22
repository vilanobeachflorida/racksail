package mailauth

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/textproto"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What sites send with the sendmail command. A site's processes run in a
// sandbox that keeps them from gaining privileges, so Postfix's own
// sendmail can't start postdrop, which needs the postdrop group to write
// the queue, and giving sites that group would also let them reach
// Postfix's cleanup service directly, past the checks below. Racksail's
// sendmail, racksail sendmail, which sites find as sendmail on their path
// and PHP as its sendmail_path, hands each message to the service on the
// sendmail socket, which every user may connect to.
//
// The service takes the user from the kernel's record of who connected,
// never from what the client says, and serves accounts' users alone. It
// submits the message to Postfix on a loopback port where only it signs in
// (SitesSubmission), as SitesSender with a password it makes as it starts
// and checks itself, and puts the user first in the message (UIDHeader),
// as Postfix's pickup does for its own sendmail. Rspamd then holds the
// message to the user's account just as it holds what Postfix's sendmail
// takes: tagged with the account, counted toward its sending rate, refused
// when it claims another account's domain, signed only as the account's
// own domains. Postfix answers while the client waits, so a site learns at
// once that its message was refused or that Postfix isn't running, rather
// than hanging, and nothing waits in a queue unchecked.
//
// The protocol on the socket: the client sends a sendRequest as one line
// of JSON; the service answers with a sendReply line once Postfix has
// taken the envelope; the client then sends the message in chunks, each a
// four-byte big-endian length and that many bytes, ending with an empty
// chunk; and the service answers with a last sendReply line. A message
// that ends without its empty chunk is never sent.

// SitesSubmission is where the service submits what sites send.
const SitesSubmission = "127.0.0.1:10589"

// SitesSender is the name the service signs in to SitesSubmission with,
// which nothing else signs in with anywhere.
const SitesSender = "racksail-sites"

// UIDHeader names the user who sent a message with a sendmail command, as
// the message's first header: Postfix's own sendmail through pickup, and
// Racksail's through the service.
const UIDHeader = "X-Racksail-Uid"

// sendmail's exit statuses, as sysexits.h names them.
const (
	exitOK          = 0
	exitUsage       = 64 // EX_USAGE
	exitDataErr     = 65 // EX_DATAERR
	exitNoUser      = 67 // EX_NOUSER
	exitUnavailable = 69 // EX_UNAVAILABLE
	exitSoftware    = 70 // EX_SOFTWARE
	exitIOErr       = 74 // EX_IOERR
	exitTempFail    = 75 // EX_TEMPFAIL
	exitNoPerm      = 77 // EX_NOPERM
)

// Limits of what the socket takes.
const (
	// maxRequest bounds the request line.
	maxRequest = 256 << 10
	// maxRecipients bounds the recipients of one message when the mail
	// server's settings don't.
	maxRecipients = 1000
	// maxSiteMessage bounds a message: the largest the mail server's
	// settings allow, and some for the headers Postfix adds. Postfix
	// refuses one larger than the settings allow itself.
	maxSiteMessage = 201 << 20
	// maxChunk bounds a chunk of the message.
	maxChunk = 1 << 20
	// perUser bounds the messages one user hands over at once.
	perUser = 8
	// requestWithin is how long a client has to say what it sends, and
	// answerWithin to take an answer.
	requestWithin = 30 * time.Second
	answerWithin  = 10 * time.Second
	// connectWithin is how long Postfix, on this same server, has to take a
	// connection, and postfixWithin to take the envelope after that. The
	// client waits longer than the two together (replyWithin), so it hears
	// that Postfix didn't answer.
	connectWithin = 5 * time.Second
	postfixWithin = 30 * time.Second
	// messageWithin is how long the message may take, Rspamd's look at it
	// included.
	messageWithin = 10 * time.Minute
)

// sendRequest is what Racksail's sendmail asks first: whom the message is
// from and for.
type sendRequest struct {
	// From is the envelope sender: empty for the user's own address at
	// the mail hostname, <> for none.
	From string   `json:"from,omitempty"`
	To   []string `json:"to"`
}

// sendReply answers the request, and then the message.
type sendReply struct {
	// Exit is the status Racksail's sendmail ends with: 0 when all is
	// well.
	Exit int `json:"exit"`
	// Code is Postfix's reply code when Postfix refused the message.
	Code  int    `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
	// From is the envelope sender the message goes out with.
	From string `json:"from,omitempty"`
	// ID is Postfix's queue ID for the message, in the last answer.
	ID string `json:"id,omitempty"`
}

// Sendmail takes what sites send on the sendmail socket and submits it to
// Postfix.
type Sendmail struct {
	Store *Store
	Log   *slog.Logger
	// Token is SitesSender's password.
	Token string
	// Dial reaches Postfix's port for sites; SitesSubmission when nil.
	Dial func(ctx context.Context) (net.Conn, error)
	// Users are the first and last user ID whose mail the socket takes;
	// accounts' when zero.
	Users [2]uint32
	// PeerUID says who connected; the kernel's record when nil.
	PeerUID func(net.Conn) (uint32, error)
	// Login names a user; the system's user database when nil.
	Login func(uid uint32) (string, error)

	mu   sync.Mutex
	busy map[uint32]int
}

func (g *Sendmail) log() *slog.Logger {
	if g.Log != nil {
		return g.Log
	}
	return slog.Default()
}

func (g *Sendmail) users() (uint32, uint32) {
	if g.Users[1] != 0 {
		return g.Users[0], g.Users[1]
	}
	return system.AccountUIDMin, system.AccountUIDMax
}

func (g *Sendmail) peer(c net.Conn) (uint32, error) {
	if g.PeerUID != nil {
		return g.PeerUID(c)
	}
	return peerUID(c)
}

func (g *Sendmail) login(uid uint32) (string, error) {
	if g.Login != nil {
		return g.Login(uid)
	}
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

func (g *Sendmail) dial(ctx context.Context) (net.Conn, error) {
	if g.Dial != nil {
		return g.Dial(ctx)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", SitesSubmission)
}

// acquire counts a message of a user's in, false when the user hands over
// as many as it may at once.
func (g *Sendmail) acquire(uid uint32) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy == nil {
		g.busy = map[uint32]int{}
	}
	if g.busy[uid] >= perUser {
		return false
	}
	g.busy[uid]++
	return true
}

func (g *Sendmail) release(uid uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy[uid]--; g.busy[uid] <= 0 {
		delete(g.busy, uid)
	}
}

// serve takes one message on a connection to the sendmail socket.
func (g *Sendmail) serve(ctx context.Context, c net.Conn) {
	defer c.Close()
	// An answer has its own time to go out, or the client wouldn't hear what
	// went wrong when something before it took all the time it had.
	answer := func(r sendReply) {
		_ = c.SetWriteDeadline(time.Now().Add(answerWithin))
		writeReply(c, r)
	}
	uid, err := g.peer(c)
	if err != nil {
		g.log().Error("telling who connected to the sendmail socket", "error", err)
		answer(sendReply{Exit: exitSoftware, Error: "the mail service couldn't tell which user you are"})
		return
	}
	if first, last := g.users(); uid < first || uid > last {
		answer(sendReply{Exit: exitNoPerm, Error: "only the users of the server's accounts send through Racksail's sendmail; the server's own users send with /usr/sbin/sendmail"})
		return
	}
	if !g.acquire(uid) {
		answer(sendReply{Exit: exitTempFail, Error: "you hand over too many messages at once; try again in a moment"})
		return
	}
	defer g.release(uid)

	_ = c.SetDeadline(time.Now().Add(requestWithin))
	r := bufio.NewReaderSize(c, 64<<10)
	line, err := readLine(r, maxRequest)
	if err != nil {
		answer(sendReply{Exit: exitUsage, Error: "the request didn't come: " + err.Error()})
		return
	}
	var req sendRequest
	if err := json.Unmarshal(line, &req); err != nil {
		answer(sendReply{Exit: exitUsage, Error: "the request isn't one Racksail's sendmail sends"})
		return
	}
	srv, err := g.Store.Server()
	if err != nil {
		answer(sendReply{Exit: exitTempFail, Error: "the mail server isn't set up yet; try again later"})
		return
	}
	login, err := g.login(uid)
	if err != nil || login == "" {
		answer(sendReply{Exit: exitNoUser, Error: fmt.Sprintf("user %d has no name on this server", uid)})
		return
	}
	from, err := envelopeSender(req.From, login, srv.Hostname)
	if err != nil {
		answer(sendReply{Exit: exitUsage, Error: err.Error()})
		return
	}
	limit := maxRecipients
	if n := srv.Limits.RecipientsPerMessage; n > 0 && n < limit {
		limit = n
	}
	to, err := envelopeRecipients(req.To, srv.Hostname, limit)
	if err != nil {
		answer(sendReply{Exit: exitUsage, Error: err.Error()})
		return
	}

	dialCtx, cancel := context.WithTimeout(ctx, connectWithin)
	pc, err := g.dial(dialCtx)
	cancel()
	if err != nil {
		g.log().Warn("Postfix doesn't take sites' mail", "error", err)
		answer(sendReply{Exit: exitTempFail, Error: "Postfix isn't taking mail; try again later"})
		return
	}
	defer pc.Close()
	_ = pc.SetDeadline(time.Now().Add(postfixWithin))
	s, err := openSubmission(pc, SitesSender, g.Token)
	if err != nil {
		g.log().Error("signing in to Postfix's port for sites", "error", err)
		answer(postfixRefused(err, "Postfix didn't take the mail service's sign-in"))
		return
	}
	if err := s.envelope(from, to); err != nil {
		answer(postfixRefused(err, "Postfix refused the message"))
		return
	}
	answer(sendReply{From: from})

	_ = c.SetDeadline(time.Now().Add(messageWithin))
	_ = pc.SetDeadline(time.Now().Add(messageWithin))
	id, err := s.data(uid, r)
	if err != nil {
		// Unless Postfix refused it, pc closes before the end of the
		// message, so Postfix sends nothing.
		var refused *textproto.Error
		var bad *messageError
		switch {
		case errors.As(err, &refused):
			g.log().Warn("Postfix refused a site's message", "uid", uid, "from", from, "reply", refused.Error())
			answer(postfixRefused(err, "Postfix refused the message"))
		case errors.As(err, &bad):
			answer(sendReply{Exit: exitDataErr, Error: err.Error()})
		default:
			g.log().Warn("Postfix stopped taking a site's message", "uid", uid, "error", err)
			answer(sendReply{Exit: exitTempFail, Error: "Postfix stopped taking the message; try again later"})
		}
		return
	}
	s.quit()
	g.log().Info("a site's message was handed to Postfix", "uid", uid, "from", from, "recipients", len(to), "queue", id)
	answer(sendReply{From: from, ID: id})
}

// postfixRefused is the answer for what went wrong talking to Postfix:
// its own reply when it gave one.
func postfixRefused(err error, what string) sendReply {
	var refused *textproto.Error
	if !errors.As(err, &refused) {
		return sendReply{Exit: exitTempFail, Error: what + ": " + err.Error() + "; try again later"}
	}
	r := sendReply{Code: refused.Code, Error: fmt.Sprintf("%s: %d %s", what, refused.Code, oneReply(refused.Msg))}
	switch {
	case refused.Code < 500:
		r.Exit = exitTempFail
		if !strings.Contains(strings.ToLower(refused.Msg), "try again") {
			r.Error += "; try again later"
		}
	case strings.HasPrefix(refused.Msg, "5.7."):
		r.Exit = exitNoPerm
	default:
		r.Exit = exitUnavailable
	}
	return r
}

// oneReply joins the lines of a multi-line reply.
func oneReply(msg string) string { return strings.Join(strings.Fields(msg), " ") }

// envelopeSender is the envelope sender of a message a user sends: the
// one asked for, at the mail hostname when it names no domain, or the
// user's own address there.
func envelopeSender(asked, login, hostname string) (string, error) {
	switch asked {
	case "":
		return login + "@" + hostname, nil
	case "<>":
		return "", nil
	}
	a, err := envelopeAddress(asked, hostname)
	if err != nil {
		return "", fmt.Errorf("the sender %s", err)
	}
	return a, nil
}

// envelopeRecipients checks the recipients of a message.
func envelopeRecipients(asked []string, hostname string, limit int) ([]string, error) {
	switch {
	case len(asked) == 0:
		return nil, errors.New("no recipients specified")
	case len(asked) > limit:
		return nil, fmt.Errorf("a message goes to %d recipients at most, not %d", limit, len(asked))
	}
	out := make([]string, 0, len(asked))
	for _, a := range asked {
		rcpt, err := envelopeAddress(a, hostname)
		if err != nil {
			return nil, fmt.Errorf("the recipient %s", err)
		}
		out = append(out, rcpt)
	}
	return out, nil
}

// envelopeAddress checks an address for the envelope, at the mail
// hostname when it names no domain, as Postfix's sendmail has it.
func envelopeAddress(a, hostname string) (string, error) {
	quoted := strconv.Quote(a)
	if len(quoted) > 80 {
		quoted = quoted[:77] + `..."`
	}
	switch {
	case a == "" || len(a) > 512:
		return "", fmt.Errorf("%s isn't an address", quoted)
	case !utf8.ValidString(a) || strings.ContainsFunc(a, func(r rune) bool { return r < 0x21 || r == 0x7f || r == '<' || r == '>' }):
		return "", fmt.Errorf("%s isn't an address: it has spaces, angle brackets or control characters", quoted)
	}
	at := strings.LastIndexByte(a, '@')
	switch {
	case at < 0:
		return a + "@" + hostname, nil
	case at == 0 || at == len(a)-1:
		return "", fmt.Errorf("%s isn't an address", quoted)
	}
	return a, nil
}

// readLine reads a line of at most max bytes, without its line ending.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		part, more, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, part...)
		if len(line) > max {
			return nil, errors.New("the line is too long")
		}
		if !more {
			return line, nil
		}
	}
}

// writeReply writes an answer as a line of JSON.
func writeReply(w io.Writer, r sendReply) {
	data, err := json.Marshal(r)
	if err != nil {
		return
	}
	_, _ = w.Write(append(data, '\n'))
}

// writeChunk writes a chunk of the message; an empty one ends it. It writes
// once: the service may have taken the message and hung up as soon as it
// has the empty chunk, and a write after that would fail, as if the message
// hadn't been sent.
func writeChunk(w io.Writer, p []byte) error {
	b := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(p)), uint32(len(p)))
	_, err := w.Write(append(b, p...))
	return err
}

// messageError is what is wrong with the message a client sends, rather
// than with Postfix.
type messageError struct{ err error }

func (e *messageError) Error() string { return e.err.Error() }
func (e *messageError) Unwrap() error { return e.err }

// chunks reads the message's chunks as a stream, which fails unless the
// empty chunk ends them.
type chunks struct {
	r    *bufio.Reader
	left uint32
	done bool
	// total counts what was read, which max bounds.
	total, max int64
}

func (c *chunks) Read(p []byte) (int, error) {
	for c.left == 0 {
		if c.done {
			return 0, io.EOF
		}
		var n [4]byte
		if _, err := io.ReadFull(c.r, n[:]); err != nil {
			return 0, &messageError{fmt.Errorf("the message ended before its end: %w", unexpected(err))}
		}
		c.left = binary.BigEndian.Uint32(n[:])
		switch {
		case c.left == 0:
			c.done = true
		case c.left > maxChunk:
			return 0, &messageError{errors.New("the message came in a chunk too large")}
		}
	}
	if uint32(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= uint32(n)
	if c.total += int64(n); c.total > c.max {
		return n, &messageError{fmt.Errorf("the message is larger than the %d MB the mail server takes", c.max>>20)}
	}
	if err != nil {
		err = &messageError{fmt.Errorf("the message ended before its end: %w", unexpected(err))}
	}
	return n, err
}

func unexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// submission is an SMTP session with Postfix on its port for sites.
type submission struct {
	text *textproto.Conn
	// ext are the extensions Postfix offers, in capitals.
	ext map[string]bool
}

// openSubmission greets Postfix and signs in.
func openSubmission(c net.Conn, user, password string) (*submission, error) {
	s := &submission{text: textproto.NewConn(c), ext: map[string]bool{}}
	if _, _, err := s.text.ReadResponse(220); err != nil {
		return nil, err
	}
	_, msg, err := s.cmd(250, "EHLO localhost")
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(msg, "\n")[1:] {
		if word, _, _ := strings.Cut(strings.TrimSpace(line), " "); word != "" {
			s.ext[strings.ToUpper(word)] = true
		}
	}
	plain := base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + password))
	if _, _, err := s.cmd(235, "AUTH PLAIN %s", plain); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *submission) cmd(expect int, format string, args ...any) (int, string, error) {
	id, err := s.text.Cmd(format, args...)
	if err != nil {
		return 0, "", err
	}
	s.text.StartResponse(id)
	defer s.text.EndResponse(id)
	return s.text.ReadResponse(expect)
}

// envelope gives Postfix the sender and the recipients, all of whom it
// must take.
func (s *submission) envelope(from string, to []string) error {
	var params string
	if s.ext["8BITMIME"] {
		params += " BODY=8BITMIME"
	}
	if s.ext["SMTPUTF8"] && !ascii(from, to) {
		params += " SMTPUTF8"
	}
	if _, _, err := s.cmd(250, "MAIL FROM:<%s>%s", from, params); err != nil {
		return err
	}
	for _, rcpt := range to {
		if _, _, err := s.cmd(25, "RCPT TO:<%s>", rcpt); err != nil {
			return err
		}
	}
	return nil
}

// data sends the message from its chunks, its user named first, and
// returns Postfix's queue ID once Postfix took it. A message that doesn't
// end as it should isn't finished, so Postfix drops it.
func (s *submission) data(uid uint32, r *bufio.Reader) (string, error) {
	if _, _, err := s.cmd(354, "DATA"); err != nil {
		return "", err
	}
	msg := bufio.NewReader(&chunks{r: r, max: maxSiteMessage})
	// A folded line first would continue the header that names the
	// user.
	if b, err := msg.Peek(1); err == nil && (b[0] == ' ' || b[0] == '\t') {
		return "", &messageError{errors.New("the message starts with a folded line, which no header comes before")}
	} else if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	w := s.text.DotWriter()
	if _, err := fmt.Fprintf(w, "%s: %d\n", UIDHeader, uid); err != nil {
		return "", err
	}
	if _, err := io.Copy(w, msg); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	_, reply, err := s.text.ReadResponse(250)
	if err != nil {
		return "", err
	}
	_, id, _ := strings.Cut(reply, "queued as ")
	return strings.TrimSpace(id), nil
}

func (s *submission) quit() {
	_, _, _ = s.cmd(221, "QUIT")
}

func ascii(from string, to []string) bool {
	for _, a := range append([]string{from}, to...) {
		for i := 0; i < len(a); i++ {
			if a[i] >= utf8.RuneSelf {
				return false
			}
		}
	}
	return true
}

// controlSocket runs f with the file descriptor of a connection's socket.
func controlSocket(c net.Conn, f func(fd int) error) error {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return fmt.Errorf("%T isn't a socket", c)
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := raw.Control(func(fd uintptr) { ferr = f(int(fd)) }); err != nil {
		return err
	}
	return ferr
}
