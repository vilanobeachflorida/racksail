package mailauth

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"os"
	"strings"
	"syscall"
	"time"
)

// Racksail's sendmail, racksail sendmail, as sites run it: the options of
// Postfix's sendmail that send mail, with the message on stdin, or, with
// -bs, an SMTP session on stdin and stdout, as Symfony's and Laravel's
// sendmail transports hold one. It hands each message to the mail
// service's sendmail socket (sendmail.go) and ends once Postfix took the
// message or refused it, with sendmail's exit statuses: 0 when Postfix
// took it, 75 when it can be tried again later, and the reason on stderr.

// SendmailClient runs Racksail's sendmail.
type SendmailClient struct {
	// Socket is the service's sendmail socket; SocketPath(SocketSendmail)
	// when empty.
	Socket string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// RunSendmail runs Racksail's sendmail with the arguments given, and
// returns its exit status.
func RunSendmail(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return (&SendmailClient{Stdin: stdin, Stdout: stdout, Stderr: stderr}).Run(ctx, args)
}

// Limits of what Racksail's sendmail reads.
const (
	// maxHeaders bounds a message's headers, which are read ahead of the
	// rest for -t.
	maxHeaders = 1 << 20
	// replyWithin is how long the service has to answer the request, and
	// lastReplyWithin to answer the message.
	replyWithin     = time.Minute
	lastReplyWithin = messageWithin + time.Minute
)

// sendmailOptions are the options sendmail was given.
type sendmailOptions struct {
	// from is the envelope sender, when -f or -r named one.
	from    string
	fromSet bool
	// fullName is -F's, for a From header the message lacks.
	fullName string
	// extract is -t: the recipients come from the message's headers too.
	extract bool
	// dots is false with -i or -oi: a line holding a dot alone doesn't
	// end the message.
	dots bool
	// smtp is -bs: an SMTP session on stdin and stdout.
	smtp bool
	to   []string
}

// Postfix's sendmail options, as its getopt reads them: those that take a
// value, and those that don't.
const (
	optionsWithValue = "BCFLNORVXbefhopqr"
	optionsAlone     = "GIUcimntvx"
)

// parseSendmailArgs reads sendmail's arguments as Postfix's sendmail does,
// options and recipients in any order up to --.
func parseSendmailArgs(args []string) (sendmailOptions, error) {
	o := sendmailOptions{dots: true}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			o.to = append(o.to, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			o.to = append(o.to, a)
			continue
		}
		for j := 1; j < len(a); j++ {
			c := a[j]
			switch {
			case strings.IndexByte(optionsWithValue, c) >= 0:
				value := a[j+1:]
				if value == "" {
					if i+1 == len(args) {
						return o, fmt.Errorf("option -%c needs a value", c)
					}
					i++
					value = args[i]
				}
				if err := o.set(c, value); err != nil {
					return o, err
				}
				j = len(a)
			case strings.IndexByte(optionsAlone, c) >= 0:
				if err := o.flag(c); err != nil {
					return o, err
				}
			default:
				return o, fmt.Errorf("unknown option -%c", c)
			}
		}
	}
	return o, nil
}

// set takes an option with its value.
func (o *sendmailOptions) set(c byte, value string) error {
	switch c {
	case 'f', 'r':
		o.from, o.fromSet = value, true
	case 'F':
		o.fullName = value
	case 'b':
		switch value {
		case "m":
		case "s":
			o.smtp = true
		default:
			return fmt.Errorf("-b%s: Racksail's sendmail only sends mail, with -bm or -bs", value)
		}
	case 'o':
		// -oi; the other -o options of Sendmail's Postfix ignores too.
		if value == "i" {
			o.dots = false
		}
	case 'C':
		return errors.New("-C: Racksail's sendmail sends with the server's own settings")
	case 'q':
		return errors.New("-q: the mail queue is the server's to run")
	}
	// -B, -L, -N, -O, -R, -V, -X, -e, -h and -p change nothing here.
	return nil
}

// flag takes an option without a value.
func (o *sendmailOptions) flag(c byte) error {
	switch c {
	case 't':
		o.extract = true
	case 'i':
		o.dots = false
	case 'I':
		return errors.New("-I: Racksail's sendmail only sends mail")
	}
	// -G, -U, -c, -m, -n, -v and -x change nothing here.
	return nil
}

// Run runs Racksail's sendmail and returns its exit status.
func (c *SendmailClient) Run(ctx context.Context, args []string) int {
	o, err := parseSendmailArgs(args)
	if err != nil {
		return c.fail(exitUsage, err.Error())
	}
	if o.smtp {
		return c.serveSMTP(ctx)
	}
	return c.send(ctx, o)
}

func (c *SendmailClient) fail(code int, msg string) int {
	fmt.Fprintf(c.Stderr, "sendmail: %s\n", msg)
	return code
}

// send sends the message on stdin.
func (c *SendmailClient) send(ctx context.Context, o sendmailOptions) int {
	in := bufio.NewReaderSize(c.Stdin, 64<<10)
	m, err := readHeaders(in, o.dots)
	if err != nil {
		return c.fail(exitDataErr, err.Error())
	}
	to := o.to
	if o.extract {
		to = append(to, m.recipients()...)
		m.drop("Bcc", "Resent-Bcc")
	}
	if len(to) == 0 {
		if o.extract {
			return c.fail(exitUsage, "no recipients specified, here or in the message's To, Cc and Bcc headers")
		}
		return c.fail(exitUsage, "no recipients specified")
	}
	from := ""
	if o.fromSet {
		from = senderOf(o.from)
	}
	t, r := c.open(ctx, sendRequest{From: from, To: to})
	if r.Exit != exitOK {
		return c.fail(r.Exit, "nothing was sent: "+r.Error)
	}
	defer t.close()
	w := &chunkWriter{w: t.conn}
	if o.fullName != "" && r.From != "" && !m.has("From") {
		addr := mail.Address{Name: o.fullName, Address: r.From}
		fmt.Fprintf(w, "From: %s\n", addr.String())
	}
	m.writeTo(w)
	if !m.ended {
		// What fails writing, w keeps, for close to say.
		if err := copyBody(w, in, o.dots); err != nil && w.err == nil {
			return c.fail(exitIOErr, "nothing was sent: reading the message: "+err.Error())
		}
	}
	if err := w.close(); err != nil {
		r := t.lost(err)
		return c.fail(r.Exit, "nothing was sent: "+r.Error)
	}
	last := t.reply(lastReplyWithin)
	if last.Exit != exitOK {
		return c.fail(last.Exit, "nothing was sent: "+last.Error)
	}
	return exitOK
}

// senderOf is the address -f or -r named: <> or nothing for none, an
// address in angle brackets, or a name and address as a From header has
// them.
func senderOf(s string) string {
	s = strings.TrimSpace(s)
	switch {
	case s == "" || s == "<>":
		return "<>"
	case strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">"):
		return s[1 : len(s)-1]
	case strings.ContainsRune(s, '<'):
		if a, err := addressParser.Parse(s); err == nil {
			return a.Address
		}
	}
	return s
}

// transfer is a message on its way to the service.
type transfer struct {
	conn net.Conn
	r    *bufio.Reader
	// stop forgets the context, whose end closes conn.
	stop func() bool
}

// open asks the service to send a message from and to the addresses
// asked for, and returns its answer.
func (c *SendmailClient) open(ctx context.Context, req sendRequest) (*transfer, sendReply) {
	socket := c.Socket
	if socket == "" {
		socket = SocketPath(SocketSendmail)
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, unreachable(err)
	}
	t := &transfer{conn: conn, r: bufio.NewReader(conn), stop: context.AfterFunc(ctx, func() { conn.Close() })}
	data, err := json.Marshal(req)
	if err != nil {
		t.close()
		return nil, sendReply{Exit: exitSoftware, Error: err.Error()}
	}
	_ = conn.SetWriteDeadline(time.Now().Add(replyWithin))
	if _, err := conn.Write(append(data, '\n')); err != nil {
		t.close()
		return nil, sendReply{Exit: exitTempFail, Error: "the mail service went away: " + err.Error()}
	}
	r := t.reply(replyWithin)
	if r.Exit != exitOK {
		t.close()
		return nil, r
	}
	_ = conn.SetWriteDeadline(time.Now().Add(messageWithin))
	return t, r
}

// reply reads the service's next answer.
func (t *transfer) reply(within time.Duration) sendReply {
	r, err := t.read(within)
	if err != nil {
		return sendReply{Exit: exitTempFail, Error: "the mail service didn't answer; try again later"}
	}
	return r
}

func (t *transfer) read(within time.Duration) (sendReply, error) {
	_ = t.conn.SetReadDeadline(time.Now().Add(within))
	line, err := readLine(t.r, maxRequest)
	if err != nil {
		return sendReply{}, err
	}
	var r sendReply
	if err := json.Unmarshal(line, &r); err != nil {
		return sendReply{Exit: exitSoftware, Error: "the mail service's answer can't be read"}, nil
	}
	if r.Exit != exitOK && r.Error == "" {
		r.Error = "the mail service refused the message"
	}
	return r, nil
}

// lost is the answer when the service stopped taking the message, as it
// does once it refused it: the reason it gave, when it gave one.
func (t *transfer) lost(err error) sendReply {
	if r, rerr := t.read(5 * time.Second); rerr == nil && r.Exit != exitOK {
		return r
	}
	return sendReply{Exit: exitTempFail, Error: "the mail service went away: " + err.Error()}
}

func (t *transfer) close() {
	t.stop()
	t.conn.Close()
}

// unreachable is the answer when the sendmail socket can't be reached:
// there is no mail server here, or it isn't running.
func unreachable(err error) sendReply {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return sendReply{Exit: exitUnavailable, Error: "this server has no mail server for its sites to send through; send over SMTP instead, signed in to a mailbox"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return sendReply{Exit: exitTempFail, Error: "the mail service isn't running; try again later"}
	case errors.Is(err, os.ErrPermission):
		return sendReply{Exit: exitNoPerm, Error: "this user may not reach the mail service"}
	}
	return sendReply{Exit: exitTempFail, Error: "the mail service can't be reached: " + err.Error()}
}

// chunkWriter writes the message to the service in chunks.
type chunkWriter struct {
	w   io.Writer
	buf []byte
	err error
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	w.buf = append(w.buf, p...)
	for len(w.buf) >= 64<<10 && w.err == nil {
		w.err = writeChunk(w.w, w.buf[:64<<10])
		w.buf = w.buf[64<<10:]
	}
	return len(p), w.err
}

// close sends what is left, then the empty chunk that ends the message.
func (w *chunkWriter) close() error {
	if w.err == nil && len(w.buf) > 0 {
		w.err = writeChunk(w.w, w.buf)
		w.buf = nil
	}
	if w.err == nil {
		w.err = writeChunk(w.w, nil)
	}
	return w.err
}

// headers are a message's header section as it came, each field with its
// folded lines and line endings.
type headers struct {
	fields [][]byte
	// sep is the empty line that ends the headers; nil when the message
	// ended first, or its body starts with a line that isn't a header.
	sep []byte
	// body is that first line of the body.
	body []byte
	// ended says the message ended within its headers.
	ended bool
}

// readHeaders reads a message's headers, skipping the From_ line of a
// mailbox file that may come first. With dots, a line holding a dot alone
// ends the message.
func readHeaders(in *bufio.Reader, dots bool) (*headers, error) {
	h := &headers{}
	size := 0
	for first := true; ; first = false {
		line, err := readFullLine(in, maxHeaders-size)
		if errors.Is(err, errLongLine) {
			return nil, errors.New("the message's headers are too long")
		} else if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		size += len(line)
		switch {
		case len(line) == 0:
		case dots && isDotLine(line):
			h.ended = true
			return h, nil
		case first && bytes.HasPrefix(line, []byte("From ")):
		case isBlankLine(line):
			h.sep = line
			return h, nil
		case (line[0] == ' ' || line[0] == '\t') && len(h.fields) > 0:
			h.fields[len(h.fields)-1] = append(h.fields[len(h.fields)-1], line...)
		case fieldName(line) != "":
			h.fields = append(h.fields, line)
		default:
			h.body = line
			return h, nil
		}
		if errors.Is(err, io.EOF) {
			h.ended = true
			return h, nil
		}
	}
}

// errLongLine is a line longer than its reader takes.
var errLongLine = errors.New("the message has a line too long")

// readFullLine reads a line with its line ending, or what is left at the
// end of the input, of at most max bytes.
func readFullLine(in *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > max {
			return nil, errLongLine
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func isDotLine(line []byte) bool {
	return string(line) == "." || string(line) == ".\n" || string(line) == ".\r\n"
}

func isBlankLine(line []byte) bool { return len(bytes.TrimRight(line, "\r\n")) == 0 }

// fieldName is the name of the header field a line starts, empty when it
// starts none.
func fieldName(line []byte) string {
	i := bytes.IndexByte(line, ':')
	if i <= 0 {
		return ""
	}
	for _, c := range line[:i] {
		if c < 0x21 || c > 0x7e {
			return ""
		}
	}
	return string(line[:i])
}

// field is the value of a field, unfolded.
func field(f []byte) string {
	_, value, _ := bytes.Cut(f, []byte(":"))
	return strings.TrimSpace(strings.NewReplacer("\r\n", "", "\n", "", "\r", "").Replace(string(value)))
}

func (h *headers) named(names ...string) [][]byte {
	var out [][]byte
	for _, f := range h.fields {
		name := fieldName(f)
		for _, n := range names {
			if strings.EqualFold(name, n) {
				out = append(out, f)
			}
		}
	}
	return out
}

func (h *headers) has(name string) bool { return len(h.named(name)) > 0 }

// drop removes the fields of the names given.
func (h *headers) drop(names ...string) {
	kept := h.fields[:0]
	for _, f := range h.fields {
		drop := false
		for _, n := range names {
			drop = drop || strings.EqualFold(fieldName(f), n)
		}
		if !drop {
			kept = append(kept, f)
		}
	}
	h.fields = kept
}

// recipients are the addresses of the To, Cc and Bcc fields, or of the
// Resent- ones when the message has any, as Postfix's sendmail -t reads
// them.
func (h *headers) recipients() []string {
	fields := h.named("Resent-To", "Resent-Cc", "Resent-Bcc")
	if len(fields) == 0 {
		fields = h.named("To", "Cc", "Bcc")
	}
	var out []string
	for _, f := range fields {
		out = append(out, addressesIn(field(f))...)
	}
	return out
}

// addressParser reads addresses whatever charset their names are in,
// which only the addresses matter for.
var addressParser = &mail.AddressParser{WordDecoder: &mime.WordDecoder{
	CharsetReader: func(_ string, input io.Reader) (io.Reader, error) { return input, nil },
}}

// addressesIn reads the addresses of a field's value, those of groups
// too, and as many as can be read of one that is malformed.
func addressesIn(value string) []string {
	if value == "" {
		return nil
	}
	if list, err := addressParser.ParseList(value); err == nil {
		out := make([]string, 0, len(list))
		for _, a := range list {
			out = append(out, a.Address)
		}
		return out
	}
	var out []string
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if i := strings.LastIndexByte(part, ':'); i >= 0 && !strings.Contains(part[:i], "@") && !strings.Contains(part[:i], "<") {
			part = strings.TrimSpace(part[i+1:]) // a group's name
		}
		part = strings.TrimSuffix(part, ";")
		if a, err := addressParser.Parse(part); err == nil {
			out = append(out, a.Address)
		} else if i, j := strings.LastIndexByte(part, '<'), strings.LastIndexByte(part, '>'); i >= 0 && j > i+1 {
			out = append(out, part[i+1:j])
		} else if strings.Contains(part, "@") && !strings.ContainsAny(part, " \t") {
			out = append(out, part)
		}
	}
	return out
}

// writeTo writes the headers as they came, less what was dropped.
func (h *headers) writeTo(w io.Writer) {
	for _, f := range h.fields {
		_, _ = w.Write(f)
	}
	_, _ = w.Write(h.sep)
	_, _ = w.Write(h.body)
}

// copyBody copies the rest of the message. With dots, a line holding a dot
// alone ends it.
func copyBody(w io.Writer, in *bufio.Reader, dots bool) error {
	if !dots {
		_, err := io.Copy(w, in)
		return err
	}
	start := true
	for {
		part, err := in.ReadSlice('\n')
		if start && isDotLine(part) && (err == nil || errors.Is(err, io.EOF)) {
			return nil
		}
		if _, werr := w.Write(part); werr != nil {
			return werr
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case errors.Is(err, bufio.ErrBufferFull):
			start = false
		case err != nil:
			return err
		default:
			start = true
		}
	}
}

// serveSMTP holds an SMTP session on stdin and stdout, as Postfix's
// sendmail -bs does, handing each message to the service at DATA.
func (c *SendmailClient) serveSMTP(ctx context.Context) int {
	in := bufio.NewReaderSize(c.Stdin, 64<<10)
	out := bufio.NewWriter(c.Stdout)
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "localhost"
	}
	say := func(lines ...string) bool {
		for _, l := range lines {
			out.WriteString(l + "\r\n")
		}
		return out.Flush() == nil
	}
	if !say("220 " + host + " ESMTP Racksail's sendmail") {
		return exitIOErr
	}
	var from *string
	var to []string
	for {
		line, err := readLine(in, 4096)
		if err != nil {
			return exitOK
		}
		verb, arg, _ := strings.Cut(strings.TrimRight(string(line), "\r"), " ")
		var ok bool
		switch strings.ToUpper(verb) {
		case "EHLO":
			from, to = nil, nil
			ok = say("250-"+host, "250-8BITMIME", "250-SMTPUTF8", "250 ENHANCEDSTATUSCODES")
		case "HELO":
			from, to = nil, nil
			ok = say("250 " + host)
		case "MAIL":
			a, found := smtpPath(arg, "FROM:")
			switch {
			case !found:
				ok = say("501 5.5.4 Syntax: MAIL FROM:<address>")
			case from != nil:
				ok = say("503 5.5.1 Error: nested MAIL command")
			default:
				if a == "" {
					a = "<>"
				}
				from = &a
				ok = say("250 2.1.0 Ok")
			}
		case "RCPT":
			a, found := smtpPath(arg, "TO:")
			switch {
			case !found || a == "":
				ok = say("501 5.5.4 Syntax: RCPT TO:<address>")
			case from == nil:
				ok = say("503 5.5.1 Error: need MAIL command")
			default:
				to = append(to, a)
				ok = say("250 2.1.5 Ok")
			}
		case "DATA":
			if from == nil || len(to) == 0 {
				ok = say("503 5.5.1 Error: need RCPT command")
				break
			}
			var r sendReply
			ok, r = c.smtpData(ctx, in, say, *from, to)
			if ok {
				ok = say(smtpReply(r))
			}
			from, to = nil, nil
		case "RSET":
			from, to = nil, nil
			ok = say("250 2.0.0 Ok")
		case "NOOP":
			ok = say("250 2.0.0 Ok")
		case "VRFY":
			ok = say("252 2.0.0 Send some mail, and Postfix will try its best")
		case "HELP":
			ok = say("214 2.0.0 Commands: EHLO HELO MAIL RCPT DATA RSET NOOP QUIT")
		case "QUIT":
			say("221 2.0.0 Bye")
			return exitOK
		default:
			ok = say("502 5.5.2 Error: command not recognized")
		}
		if !ok {
			return exitIOErr
		}
	}
}

// smtpPath reads the address of a MAIL or RCPT command's argument.
func smtpPath(arg, prefix string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if len(arg) < len(prefix) || !strings.EqualFold(arg[:len(prefix)], prefix) {
		return "", false
	}
	arg = strings.TrimSpace(arg[len(prefix):])
	if strings.HasPrefix(arg, "<") {
		end := strings.IndexByte(arg, '>')
		if end < 0 {
			return "", false
		}
		return arg[1:end], true
	}
	a, _, _ := strings.Cut(arg, " ")
	return a, a != ""
}

// smtpData takes a message after DATA and hands it to the service. It
// reports false when the session can't go on.
func (c *SendmailClient) smtpData(ctx context.Context, in *bufio.Reader, say func(...string) bool, from string, to []string) (bool, sendReply) {
	t, r := c.open(ctx, sendRequest{From: senderOf(from), To: to})
	if r.Exit != exitOK {
		return true, r
	}
	defer t.close()
	if !say("354 End data with <CR><LF>.<CR><LF>") {
		return false, r
	}
	w := &chunkWriter{w: t.conn}
	// What fails writing, w keeps, and the message is read to its end all
	// the same, for the session to go on.
	if err := copyDotted(w, in); err != nil {
		return false, sendReply{}
	}
	if err := w.close(); err != nil {
		return true, t.lost(err)
	}
	return true, t.reply(lastReplyWithin)
}

// copyDotted copies the message of an SMTP session's DATA, which a line
// holding a dot alone ends, less the dot SMTP doubles at the start of a
// line. It fails when the session ends first.
func copyDotted(w io.Writer, in *bufio.Reader) error {
	start := true
	for {
		part, err := in.ReadSlice('\n')
		if start && err == nil && isDotLine(part) {
			return nil
		}
		if start && len(part) > 0 && part[0] == '.' {
			part = part[1:]
		}
		_, _ = w.Write(part)
		switch {
		case err == nil:
			start = true
		case errors.Is(err, bufio.ErrBufferFull):
			start = false
		case errors.Is(err, io.EOF):
			return io.ErrUnexpectedEOF
		default:
			return err
		}
	}
}

// smtpReply is the SMTP reply for an answer of the service's.
func smtpReply(r sendReply) string {
	if r.Exit == exitOK {
		if r.ID != "" {
			return "250 2.0.0 Ok: queued as " + r.ID
		}
		return "250 2.0.0 Ok"
	}
	code, status := 451, "4.3.0"
	switch {
	case r.Code >= 500:
		code, status = r.Code, "5.0.0"
	case r.Code >= 400:
		code = r.Code
	case r.Exit == exitNoPerm:
		code, status = 550, "5.7.1"
	case r.Exit == exitUsage || r.Exit == exitDataErr || r.Exit == exitUnavailable || r.Exit == exitNoUser:
		code, status = 554, "5.0.0"
	}
	return fmt.Sprintf("%d %s %s", code, status, strings.ReplaceAll(r.Error, "\n", " "))
}
