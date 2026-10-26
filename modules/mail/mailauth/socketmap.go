package mailauth

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Postfix's socketmap protocol: each request is a netstring holding the
// map's name and the key, separated by a space, and each answer a
// netstring of "OK value", "NOTFOUND ", "TEMP reason" or "PERM reason".
// A connection carries any number of requests.

// The maps the service answers, as main.cf names them.
const (
	MapDomain    = "domain"
	MapMailbox   = "mailbox"
	MapAlias     = "alias"
	MapSenders   = "senders"
	MapTransport = "transport"
	MapRelay     = "relay"
	MapRelayAuth = "relay_auth"
	MapSRSOut    = "srs_forward"
	MapSRSAll    = "srs_all"
	MapSRSIn     = "srs_reverse"
	MapRecipient = "recipient_transport"
)

// maxNetstring bounds a request, as Postfix's own server does.
const maxNetstring = 100_000

// ReadNetstring reads one netstring.
func ReadNetstring(r *bufio.Reader) (string, error) {
	head, err := r.ReadString(':')
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(strings.TrimSuffix(head, ":"))
	if err != nil || n < 0 || n > maxNetstring {
		return "", fmt.Errorf("netstring length %q", head)
	}
	buf := make([]byte, n+1)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	if buf[n] != ',' {
		return "", errors.New("netstring without its comma")
	}
	return string(buf[:n]), nil
}

// Netstring encodes s as a netstring.
func Netstring(s string) string { return strconv.Itoa(len(s)) + ":" + s + "," }

// Maps answers Postfix's lookups from the data directory.
type Maps struct {
	Store *Store
	Log   *slog.Logger
	// Now is the clock for SRS; time.Now when nil.
	Now func() time.Time
}

// errTemp is a lookup that can't be answered now; Postfix tries again.
type errTemp struct{ error }

// Lookup answers one request: the value, whether there is one, or an error
// Postfix should treat as temporary.
func (m *Maps) Lookup(name, key string) (string, bool, error) {
	key = strings.ToLower(strings.TrimSpace(key))
	srv, err := m.Store.Server()
	if err != nil {
		return "", false, errTemp{err}
	}
	switch name {
	case MapDomain:
		return m.domain(srv, key)
	case MapMailbox:
		return m.mailbox(srv, key)
	case MapAlias:
		return m.alias(srv, key)
	case MapSenders:
		return m.senders(srv, key)
	case MapTransport:
		return m.transport(srv, key)
	case MapRelay:
		return m.relay(srv, key)
	case MapRelayAuth:
		return m.relayAuth(srv, key)
	case MapSRSOut:
		return m.srsForward(srv, key)
	case MapSRSAll:
		out, ok := m.srs(srv).Resend(key)
		return out, ok, nil
	case MapSRSIn:
		return m.srsReverse(srv, key)
	case MapRecipient:
		if srv.ReportsAddress != "" && key == strings.ToLower(srv.ReportsAddress) {
			return "lmtp:unix:" + RuntimeDir + "/reports.sock", true, nil
		}
		return "", false, nil
	}
	return "", false, fmt.Errorf("no map called %s", name)
}

func (m *Maps) local(srv *Server, domain string) (bool, error) {
	if domain == srv.Hostname {
		return true, nil
	}
	_, ok, err := m.Store.Domain(domain)
	return ok, err
}

func (m *Maps) domain(srv *Server, key string) (string, bool, error) {
	ok, err := m.local(srv, key)
	if err != nil {
		return "", false, errTemp{err}
	}
	if ok {
		return "1", true, nil
	}
	return "", false, nil
}

// hostAddress reports whether address is one of the server's own, at its
// hostname: the reports address, the panel's sender, postmaster and
// abuse.
func hostAddress(srv *Server, address string) bool {
	local, domain, ok := SplitAddress(address)
	if !ok || domain != srv.Hostname {
		return false
	}
	return address == strings.ToLower(srv.ReportsAddress) || slices.Contains(srv.Platform.From, address) ||
		local == "postmaster" || local == "abuse"
}

func (m *Maps) mailbox(srv *Server, key string) (string, bool, error) {
	if hostAddress(srv, key) && key == strings.ToLower(srv.ReportsAddress) {
		return "reports", true, nil
	}
	_, ok, err := m.Store.Mailbox(key)
	if err != nil {
		return "", false, errTemp{err}
	}
	if ok {
		local, domain, _ := SplitAddress(key)
		return domain + "/" + local + "/", true, nil
	}
	return "", false, nil
}

func (m *Maps) alias(srv *Server, key string) (string, bool, error) {
	if strings.HasPrefix(key, "@") {
		d, ok, err := m.Store.Domain(key[1:])
		if err != nil {
			return "", false, errTemp{err}
		}
		if ok && d.CatchAll != "" {
			return d.CatchAll, true, nil
		}
		return "", false, nil
	}
	local, domain, ok := SplitAddress(key)
	if !ok {
		return "", false, nil
	}
	if domain == srv.Hostname {
		// Bounces to the panel's own address go to the postmaster too.
		if (local == "postmaster" || local == "abuse" || slices.Contains(srv.Platform.From, key)) && len(srv.Postmaster) > 0 {
			return strings.Join(srv.Postmaster, ","), true, nil
		}
		return "", false, nil
	}
	a, found, err := m.Store.Alias(key)
	if err != nil {
		return "", false, errTemp{err}
	}
	if found && len(a.Destinations) > 0 {
		return strings.Join(a.Destinations, ","), true, nil
	}
	mb, isMailbox, err := m.Store.Mailbox(key)
	if err != nil {
		return "", false, errTemp{err}
	}
	if isMailbox && len(mb.Forward) > 0 {
		dests := slices.Clone(mb.Forward)
		if !mb.DropCopy {
			dests = append([]string{key}, dests...)
		}
		return strings.Join(dests, ","), true, nil
	}
	// With a catch-all, Postfix would send every address of the domain to
	// it; a mailbox's own address keeps its mail.
	d, ok, err := m.Store.Domain(domain)
	if err != nil {
		return "", false, errTemp{err}
	}
	if ok && d.CatchAll != "" && isMailbox {
		return key, true, nil
	}
	return "", false, nil
}

// senders answers who may send as an address: the mailbox itself and
// those its aliases lead to, or the panel alone for its own addresses.
func (m *Maps) senders(srv *Server, key string) (string, bool, error) {
	owners, err := m.Store.SenderOwners(srv, key)
	if err != nil {
		return "", false, errTemp{err}
	}
	if len(owners) == 0 {
		return "", false, nil
	}
	return strings.Join(owners, ","), true, nil
}

// SenderOwners lists who may send as an address: the mailbox itself and
// those its aliases lead to, or the panel's sign-in alone for the panel's
// own addresses.
func (s *Store) SenderOwners(srv *Server, address string) ([]string, error) {
	address = strings.ToLower(address)
	if slices.Contains(srv.Platform.From, address) {
		if srv.Platform.Username == "" {
			return nil, nil
		}
		return []string{srv.Platform.Username}, nil
	}
	var owners []string
	mb, ok, err := s.Mailbox(address)
	if err != nil {
		return nil, err
	}
	if ok {
		owners = append(owners, mb.Address)
	}
	a, found, err := s.Alias(address)
	if err != nil {
		return nil, err
	}
	if found {
		for _, d := range a.Destinations {
			if _, isMailbox, err := s.Mailbox(d); err == nil && isMailbox && !slices.Contains(owners, d) {
				owners = append(owners, d)
			}
		}
	}
	return owners, nil
}

// transport answers the transport mail from a sender leaves by: its
// domain's own address, or the server's address for outgoing mail, which
// mail of senders without a domain here, such as the panel's and
// forwarded mail, leaves from too.
func (m *Maps) transport(srv *Server, key string) (string, bool, error) {
	domain := strings.TrimPrefix(key, "@")
	if _, d, ok := SplitAddress(key); ok {
		domain = d
	}
	d, ok, err := m.Store.Domain(domain)
	if err != nil {
		return "", false, errTemp{err}
	}
	if ok && d.Transport != "" {
		return d.Transport, true, nil
	}
	if srv.Transport != "" {
		return srv.Transport, true, nil
	}
	return "", false, nil
}

func (m *Maps) relay(srv *Server, key string) (string, bool, error) {
	domain := strings.TrimPrefix(key, "@")
	if _, d, ok := SplitAddress(key); ok {
		domain = d
	}
	d, ok, err := m.Store.Domain(domain)
	if err != nil {
		return "", false, errTemp{err}
	}
	if ok && d.Relay != nil {
		return d.Relay.Next(), true, nil
	}
	return "", false, nil
}

// relayAuth answers the user name and password for a relay, looked up by
// the relay's [host]:port, or by the sender when Postfix asks per sender.
func (m *Maps) relayAuth(srv *Server, key string) (string, bool, error) {
	credentials := func(r *Relay) (string, bool, error) {
		if r == nil || r.Username == "" {
			return "", false, nil
		}
		return r.Username + ":" + r.Password, true, nil
	}
	if strings.HasPrefix(key, "[") {
		if srv.Relay != nil && strings.EqualFold(srv.Relay.Next(), key) {
			return credentials(srv.Relay)
		}
		domains, err := m.Store.Domains()
		if err != nil {
			return "", false, errTemp{err}
		}
		for _, name := range domains {
			if d, ok, err := m.Store.Domain(name); err == nil && ok && d.Relay != nil && strings.EqualFold(d.Relay.Next(), key) {
				return credentials(d.Relay)
			}
		}
		return "", false, nil
	}
	domain := strings.TrimPrefix(key, "@")
	if _, d, ok := SplitAddress(key); ok {
		domain = d
	}
	if d, ok, err := m.Store.Domain(domain); err != nil {
		return "", false, errTemp{err}
	} else if ok && d.Relay != nil {
		return credentials(d.Relay)
	}
	return "", false, nil
}

func (m *Maps) srs(srv *Server) SRS {
	domain := srv.SRSDomain
	if domain == "" {
		domain = srv.Hostname
	}
	return SRS{Domain: domain, Secrets: srv.SRSSecrets, Now: m.Now}
}

// srsForward rewrites senders of other domains in mail that starts on the
// server, so what aliases send on for them passes the SPF checks of where
// it goes. Senders at domains the server hosts keep their address: their
// own SPF covers the server, which checked they are who sent the mail.
// Mail from other servers, and what Cyrus passes on, goes through
// srs_all instead (SRS.Resend).
func (m *Maps) srsForward(srv *Server, key string) (string, bool, error) {
	_, domain, ok := SplitAddress(key)
	if !ok {
		return "", false, nil
	}
	local, err := m.local(srv, domain)
	if err != nil {
		return "", false, errTemp{err}
	}
	if local {
		return "", false, nil
	}
	out, ok := m.srs(srv).Forward(key)
	return out, ok, nil
}

func (m *Maps) srsReverse(srv *Server, key string) (string, bool, error) {
	out, ok, err := m.srs(srv).Reverse(key)
	if err != nil || !ok {
		return "", false, nil
	}
	return out, true, nil
}

// serveMaps answers one connection's requests until it closes.
func serveMaps(ctx context.Context, m *Maps, conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for ctx.Err() == nil {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
		req, err := ReadNetstring(r)
		if err != nil {
			return
		}
		name, key, _ := strings.Cut(req, " ")
		value, ok, err := m.Lookup(name, key)
		var answer string
		var temp errTemp
		switch {
		case errors.As(err, &temp):
			m.log().Error("answering a lookup", "map", name, "error", err)
			answer = "TEMP " + clip(temp.Error())
		case err != nil:
			answer = "PERM " + clip(err.Error())
		case ok:
			answer = "OK " + value
		default:
			answer = "NOTFOUND "
		}
		if _, err := io.WriteString(conn, Netstring(answer)); err != nil {
			return
		}
	}
}

func (m *Maps) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

// clip keeps a reason Postfix logs short and on one line.
func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
