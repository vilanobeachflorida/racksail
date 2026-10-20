package mailauth

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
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
		return "DEFER_IF_PERMIT 4.3.0 The mail service isn't ready; try again later"
	}
	if user == srv.Platform.Username {
		return "DUNNO"
	}
	count, _ := strconv.Atoi(attrs["recipient_count"])
	if count < 1 {
		count = 1
	}
	if srv.Limits.RecipientsPerMessage > 0 && count > srv.Limits.RecipientsPerMessage {
		return fmt.Sprintf("REJECT 5.7.1 A message may go to %d recipients at most", srv.Limits.RecipientsPerMessage)
	}
	mb, ok, err := p.Store.Mailbox(user)
	if err != nil || !ok {
		return "DUNNO"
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
		p.log().Warn("mail sending rate reached", "user", user, "limit", which)
		return "DEFER_IF_PERMIT 4.7.1 The sending rate for this mailbox or account is used up for now; try again later"
	}
	return "DUNNO"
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
