package mailauth

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Postfix's policy delegation protocol: the client sends name=value lines
// ended by an empty line, and the server answers with action=... and an
// empty line. Postfix asks at the end of each message signed-in senders
// submit, so the service holds mailboxes and accounts to their sending
// rates there, counting each recipient as one message. It asks about the
// mail port 25 takes too, which the service refuses when it comes from one
// of the server's own addresses.
//
// Cyrus IMAP sends its mailboxes' mail on a port of its own, signed in as
// itself, and names the mailbox each message is for as MAIL FROM's AUTH=
// parameter, which Postfix passes on as sasl_sender. There Postfix asks at
// DATA too: the service refuses mail for a mailbox that may not send,
// holds what mail apps submit over JMAP to the mailbox's own addresses,
// and puts the mailbox in the message's first header for Rspamd, which
// holds its From header to the mailbox's account. At the end of the
// message the mailbox's and its account's rates count it, as they count
// what the mailbox submits itself.

// Policy decides whether a submitted message may go out.
type Policy struct {
	Store *Store
	Rates *Rates
	Log   *slog.Logger
	// Own says whether an address is one of the server's own; nil looks
	// at the server's interfaces.
	Own func(netip.Addr) bool
}

// OwnRefused is the answer to mail from the server's own addresses that
// no one signed in to send: what runs on the server sends with the
// sendmail command or a submission port, where its account is known.
const OwnRefused = "REJECT 5.7.1 Send with the sendmail command or a submission port"

// MailboxHeader is the header the service puts first in each message
// Cyrus sends, naming the mailbox it sends for. Rspamd trusts it only
// first, where nothing but Postfix writes, and removes every one before
// the message leaves.
const MailboxHeader = "X-Racksail-Mailbox"

// ParsePolicyRequest reads one request, nil at the end of the stream.
func ParsePolicyRequest(r *bufio.Reader) (map[string]string, error) {
	attrs := map[string]string{}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if err == io.EOF && len(attrs) == 0 && line == "" {
				return nil, nil
			}
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			return attrs, nil
		}
		if len(attrs) > 100 || len(line) > 4096 {
			return nil, fmt.Errorf("policy request too large")
		}
		k, v, _ := strings.Cut(line, "=")
		attrs[k] = v
	}
}

// Decide answers a request with Postfix's action.
func (p *Policy) Decide(attrs map[string]string, now time.Time) string {
	user := strings.ToLower(attrs["sasl_username"])
	if user == "" {
		if p.own(attrs["client_address"]) {
			return OwnRefused
		}
		return "DUNNO"
	}
	srv, err := p.Store.Server()
	if err != nil {
		return notReady
	}
	if login, ok := srv.Cyrus.login(user); ok {
		return p.cyrus(srv, login, attrs, now)
	}
	// Only Cyrus's port asks at DATA; elsewhere the end of the message
	// decides. Rspamd counts what sites send through the service toward
	// their accounts' rates.
	if user == srv.Platform.Username || user == SitesSender || attrs["protocol_state"] == "DATA" {
		return "DUNNO"
	}
	mb, ok, err := p.Store.Mailbox(user)
	if err != nil || !ok {
		return "DUNNO"
	}
	return p.charge(srv, mb, attrs, now)
}

// notReady is the answer while the service can't read its settings.
const notReady = "DEFER_IF_PERMIT 4.3.0 The mail service isn't ready; try again later"

// cyrus decides about a message Cyrus sends for one of its mailboxes.
func (p *Policy) cyrus(srv *Server, login Login, attrs map[string]string, now time.Time) string {
	address, ok := decodeXtext(attrs["sasl_sender"])
	if !ok || !ValidAddress(strings.ToLower(address)) {
		return "REJECT 5.7.1 Name the mailbox the message is sent for"
	}
	address = strings.ToLower(address)
	mb, ok, err := p.Store.Mailbox(address)
	if err != nil {
		return notReady
	}
	if !ok {
		return "REJECT 5.7.1 <" + address + ">: no such mailbox here"
	}
	suspended, err := p.Store.Suspended(mb)
	if err != nil {
		return notReady
	}
	if suspended {
		return "REJECT 5.7.1 <" + address + ">: the mailbox is suspended and sends nothing"
	}
	if attrs["protocol_state"] != "DATA" {
		return p.charge(srv, mb, attrs, now)
	}
	if sender := strings.ToLower(attrs["sender"]); login.Username == srv.Cyrus.JMAP.Username && sender != "" {
		owners, err := p.Store.SenderOwners(srv, sender)
		if err != nil {
			return notReady
		}
		if !slices.Contains(owners, mb.Address) {
			return "REJECT 5.7.1 <" + sender + ">: Sender address rejected: not owned by " + mb.Address
		}
	}
	return "PREPEND " + MailboxHeader + ": " + mb.Address
}

// charge holds a message a mailbox sends, through a submission port or
// Cyrus, to the recipients a message may have and to the mailbox's and
// its account's rates.
func (p *Policy) charge(srv *Server, mb *Mailbox, attrs map[string]string, now time.Time) string {
	count, _ := strconv.Atoi(attrs["recipient_count"])
	if count < 1 {
		count = 1
	}
	if srv.Limits.RecipientsPerMessage > 0 && count > srv.Limits.RecipientsPerMessage {
		return fmt.Sprintf("REJECT 5.7.1 A message may go to %d recipients at most", srv.Limits.RecipientsPerMessage)
	}
	_, domain, _ := SplitAddress(mb.Address)
	mailboxLimit := srv.Limits.MailboxPerHour
	if d, ok, _ := p.Store.Domain(domain); ok && d.PerHour > 0 {
		mailboxLimit = d.PerHour
	}
	if mb.PerHour > 0 {
		mailboxLimit = mb.PerHour
	}
	accountLimit := srv.Limits.AccountPerHour
	if mb.Account != "" {
		if acct, ok, _ := p.Store.Account(mb.Account); ok && acct.PerHour > 0 {
			accountLimit = acct.PerHour
		}
	}
	keys := []RateKey{{Key: "mailbox:" + mb.Address, Limit: mailboxLimit}}
	if mb.Account != "" {
		keys = append(keys, RateKey{Key: "account:" + mb.Account, Limit: accountLimit})
	}
	if over, which := p.Rates.Take(keys, count, now); over {
		p.log().Warn("mail sending rate reached", "mailbox", mb.Address, "limit", which)
		return "DEFER_IF_PERMIT 4.7.1 The sending rate for this mailbox or account is used up for now; try again later"
	}
	return "DUNNO"
}

// decodeXtext reads an ESMTP parameter's value, in which "+" and two hex
// digits stand for a byte (RFC 3461).
func decodeXtext(s string) (string, bool) {
	if !strings.Contains(s, "+") {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '+' {
			b.WriteByte(s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", false
		}
		v, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
		if err != nil {
			return "", false
		}
		b.WriteByte(byte(v))
		i += 2
	}
	return b.String(), true
}

// own says whether a client's address is one of the server's own.
func (p *Policy) own(addr string) bool {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	ip = ip.Unmap().WithZone("")
	if ip.IsLoopback() {
		return true
	}
	if p.Own != nil {
		return p.Own(ip)
	}
	return interfaces.has(ip)
}

// interfaces are the addresses on the server's interfaces, looked at
// again after a minute, since addresses come and go.
var interfaces ownAddrs

type ownAddrs struct {
	mu    sync.Mutex
	at    time.Time
	addrs map[netip.Addr]bool
}

func (o *ownAddrs) has(ip netip.Addr) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.addrs == nil || time.Since(o.at) > time.Minute {
		if list, err := net.InterfaceAddrs(); err == nil {
			found := map[netip.Addr]bool{}
			for _, a := range list {
				if p, err := netip.ParsePrefix(a.String()); err == nil {
					found[p.Addr().Unmap().WithZone("")] = true
				}
			}
			o.addrs, o.at = found, time.Now()
		}
	}
	return o.addrs[ip]
}

func (p *Policy) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

func servePolicy(ctx context.Context, p *Policy, conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for ctx.Err() == nil {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
		attrs, err := ParsePolicyRequest(r)
		if err != nil || attrs == nil {
			return
		}
		action := p.Decide(attrs, time.Now())
		if _, err := io.WriteString(conn, "action="+action+"\n\n"); err != nil {
			return
		}
	}
}

// RateKey is a counter and its limit for an hour; zero means no limit.
type RateKey struct {
	Key   string
	Limit int
}

// Rates counts what went out in the last hour, by the minute.
type Rates struct {
	mu     sync.Mutex
	counts map[string]*window
}

type window struct {
	minutes [60]int
	stamps  [60]int64
}

func (w *window) total(now int64) int {
	n := 0
	for i := range w.minutes {
		if now-w.stamps[i] < 60 {
			n += w.minutes[i]
		}
	}
	return n
}

func (w *window) add(now int64, n int) {
	i := now % 60
	if w.stamps[i] != now {
		w.stamps[i], w.minutes[i] = now, 0
	}
	w.minutes[i] += n
}

// NewRates returns empty counters.
func NewRates() *Rates { return &Rates{counts: map[string]*window{}} }

// Take counts n messages against every key unless one of them would go
// over its limit, in which case nothing is counted and that key is
// returned.
func (r *Rates) Take(keys []RateKey, n int, at time.Time) (bool, string) {
	now := at.Unix() / 60
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range keys {
		if k.Limit <= 0 {
			continue
		}
		if w := r.counts[k.Key]; w != nil && w.total(now)+n > k.Limit {
			return true, k.Key
		}
	}
	for _, k := range keys {
		w := r.counts[k.Key]
		if w == nil {
			w = &window{}
			r.counts[k.Key] = w
		}
		w.add(now, n)
	}
	return false, ""
}

// Snapshot returns what each key sent in the hour up to at.
func (r *Rates) Snapshot(at time.Time) map[string]int {
	now := at.Unix() / 60
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]int{}
	for k, w := range r.counts {
		if n := w.total(now); n > 0 {
			out[k] = n
		} else {
			delete(r.counts, k)
		}
	}
	return out
}

// Restore puts back counts a snapshot kept, as when the service starts
// again, spread over the minute they were taken in.
func (r *Rates) Restore(counts map[string]int, at time.Time) {
	now := at.Unix() / 60
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, n := range counts {
		w := &window{}
		w.add(now, n)
		r.counts[k] = w
	}
}
