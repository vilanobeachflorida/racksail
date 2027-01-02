package network

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The brute-force watchers read what SSH, the mail servers, Samba and the
// edge log to the journal, and the panel's own record of failed sign-ins,
// count the failures of each address, and ban an address that fails too
// often within a while by putting it in one of the firewall's ban sets,
// from which it drops out on its own when the ban ends. An IPv6 address
// counts, and is banned, with the network it is in, a /64 unless the bans'
// settings say, since one customer is given a whole network to pick
// addresses from.

// watchedUnits are the units whose journal the watchers read.
var watchedUnits = []string{
	"ssh.service", "sshd.service",
	"postfix@-.service", "postfix.service", "cyrus-imapd.service", "dovecot.service",
	"smbd.service", "racksail-edge.service",
}

const (
	// pollInterval is how often the watchers read what is new in the
	// journal.
	pollInterval = 2 * time.Second
	// journalPage is how many entries one read takes at most.
	journalPage = 1000
)

var (
	sshFailure = []*lazyregexp.Regexp{
		lazyregexp.New(`^Failed (?:password|keyboard-interactive/pam|none) for (?:invalid user )?(\S*) from (\S+) port \d+`),
		lazyregexp.New(`^Invalid user (\S*) from (\S+) port \d+`),
		lazyregexp.New(`^error: maximum authentication attempts exceeded for (?:invalid user )?(\S*) from (\S+) port \d+`),
	}
	// sshScan are probes that never get as far as a user name. Whoever
	// doesn't speak SSH at all guesses nothing, and may be someone whose
	// browser a page sent to the port, so that isn't one.
	sshScan = []*lazyregexp.Regexp{
		lazyregexp.New(`^Unable to negotiate with (\S+) port \d+: no matching`),
	}
	mailFailure = []*lazyregexp.Regexp{
		// Postfix: warning: unknown[203.0.113.7]: SASL LOGIN authentication failed
		lazyregexp.New(`\[([0-9a-fA-F:.]+)\]: SASL [A-Z0-9-]+ authentication failed`),
		// Cyrus IMAP: badlogin: host [203.0.113.7] plain [SASL(-13): ...]
		lazyregexp.New(`badlogin: .*?\[([0-9a-fA-F:.]+)\]`),
		// Dovecot: auth failed ... rip=203.0.113.7
		lazyregexp.New(`(?:auth failed|Authentication failure|password mismatch).*\brip=([0-9a-fA-F:.]+)`),
	}
)

// ParseSSH reads a failed SSH sign-in from what sshd logged: the address it
// came from and the user name tried, which is empty for probes that never
// got as far as one.
func ParseSSH(message string) (addr netip.Addr, user string, ok bool) {
	for _, re := range sshFailure {
		if m := re.FindStringSubmatch(message); m != nil {
			a, err := netip.ParseAddr(m[2])
			return a.Unmap(), m[1], err == nil
		}
	}
	for _, re := range sshScan {
		if m := re.FindStringSubmatch(message); m != nil {
			a, err := netip.ParseAddr(m[1])
			return a.Unmap(), "", err == nil
		}
	}
	return netip.Addr{}, "", false
}

// ParseMail reads a failed mail sign-in from what Postfix, Cyrus IMAP or
// Dovecot logged.
func ParseMail(message string) (netip.Addr, bool) {
	for _, re := range mailFailure {
		if m := re.FindStringSubmatch(message); m != nil {
			a, err := netip.ParseAddr(m[1])
			return a.Unmap(), err == nil
		}
	}
	return netip.Addr{}, false
}

// SambaOutcome is what one of the records Samba's audit log writes says
// of a sign-in.
type SambaOutcome int

const (
	// SambaRefused is a sign-in refused for a wrong password or user.
	SambaRefused SambaOutcome = iota + 1
	// SambaUnknownUser is a sign-in with a user name Samba doesn't know,
	// which it refuses, or lets in as the guest account where guests are
	// let in. Samba logs it as refused either way, so it only counts once
	// no guest's session follows on the same connection.
	SambaUnknownUser
	// SambaGuest is a session Samba set up for the guest account, which
	// Samba logs where guests are let in.
	SambaGuest
)

// SambaRecord is what the watchers read from one of Samba's audit records.
type SambaRecord struct {
	Outcome SambaOutcome
	// Conn is the address and port the client connected from, which a
	// guest's session shares with the sign-in Samba let in as the guest.
	Conn netip.AddrPort
}

// sambaRefusals are the statuses of SMB sign-ins that guessed a password
// or a user wrong. Samba refuses a locked-out user before it checks the
// password, so those sign-ins guess nothing and don't count: a device
// that keeps trying an old password isn't banned on top of the lockout.
// A user turned off is refused only once the password was right.
var sambaRefusals = map[string]SambaOutcome{
	"NT_STATUS_WRONG_PASSWORD": SambaRefused, "NT_STATUS_LOGON_FAILURE": SambaRefused,
	"NT_STATUS_NO_SUCH_USER": SambaUnknownUser,
}

// sambaGuestAccount is the account Samba lets guests in as, as the shares
// module sets it.
const sambaGuestAccount = "nobody"

// sambaPrefixes are the words Samba once put in front of its records.
var sambaPrefixes = []string{"JSON Authentication: ", "JSON Authorization: "}

// ParseSamba reads a sign-in from the JSON Samba's audit log writes for
// one, with or without the words it once put in front. JSON keeps the user
// and computer names a client sends to their own strings, where its
// human-readable line would let them pass for another address, and only a
// message that starts with the JSON is read, so nothing a client gets into
// Samba's other messages passes for a record. Samba splits a line longer
// than 4095 bytes over several messages, as a client's long computer name
// makes it, so a record is read only as far as the message goes: Samba
// writes the outcome and the address before any name a client chose.
func ParseSamba(message string) (SambaRecord, bool) {
	text := strings.TrimLeft(message, " \t")
	for _, prefix := range sambaPrefixes {
		if rest, ok := strings.CutPrefix(text, prefix); ok {
			text = rest
			break
		}
	}
	if !strings.HasPrefix(text, "{") {
		return SambaRecord{}, false
	}
	typ, fields := sambaFields(text)
	conn, ok := sambaAddress(fields["remoteAddress"])
	if !ok {
		return SambaRecord{}, false
	}
	switch {
	case typ == "Authentication" && sambaRefusals[fields["status"]] != 0:
		return SambaRecord{Outcome: sambaRefusals[fields["status"]], Conn: conn}, true
	case typ == "Authorization" && fields["account"] == sambaGuestAccount:
		return SambaRecord{Outcome: SambaGuest, Conn: conn}, true
	}
	return SambaRecord{}, false
}

// sambaFields reads the type of one of Samba's records and the strings its
// own object says of the sign-in, as far as the text goes.
func sambaFields(text string) (string, map[string]string) {
	dec := json.NewDecoder(strings.NewReader(text))
	typ, objects := "", map[string]map[string]string{}
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", nil
	}
	for {
		key, err := dec.Token()
		k, ok := key.(string)
		if err != nil || !ok {
			return typ, objects[typ]
		}
		switch k {
		case "type":
			v, err := dec.Token()
			s, ok := v.(string)
			if err != nil || !ok {
				return typ, objects[typ]
			}
			typ = s
		case "Authentication", "Authorization":
			objects[k] = map[string]string{}
			if !sambaObject(dec, objects[k]) {
				return typ, objects[typ]
			}
		default:
			if !skipJSON(dec) {
				return typ, objects[typ]
			}
		}
	}
}

// sambaObject reads the strings a record's object says of the sign-in into
// fields, reporting whether the object ended rather than the text.
func sambaObject(dec *json.Decoder, fields map[string]string) bool {
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for {
		key, err := dec.Token()
		if err != nil {
			return false
		}
		if key == json.Delim('}') {
			return true
		}
		k, _ := key.(string)
		switch k {
		case "status", "remoteAddress", "account":
			v, err := dec.Token()
			s, ok := v.(string)
			if err != nil || !ok {
				return false
			}
			if _, seen := fields[k]; !seen {
				fields[k] = s
			}
		default:
			if !skipJSON(dec) {
				return false
			}
		}
	}
}

// skipJSON reads past one value, reporting whether it ended.
func skipJSON(dec *json.Decoder) bool {
	depth := 0
	for {
		t, err := dec.Token()
		if err != nil {
			return false
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth <= 0 {
			return true
		}
	}
}

// sambaAddress reads an address as Samba writes one, such as
// ipv4:203.0.113.7:51234 or ipv6:2001:db8::7:51234: the family, the
// address and the port.
func sambaAddress(s string) (netip.AddrPort, bool) {
	rest, ok := strings.CutPrefix(s, "ipv4:")
	if !ok {
		if rest, ok = strings.CutPrefix(s, "ipv6:"); !ok {
			return netip.AddrPort{}, false
		}
	}
	i := strings.LastIndexByte(rest, ':')
	if i < 0 {
		return netip.AddrPort{}, false
	}
	port, err := strconv.ParseUint(rest[i+1:], 10, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	a, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(rest[:i], "["), "]"))
	if err != nil || a.Zone() != "" {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(a.Unmap(), uint16(port)), true
}

// banRecord is a ban the panel knows the reason of.
type banRecord struct {
	Address  string
	Jail     string
	Reason   string
	Failures int
	At       time.Time
	Until    time.Time
}

// banManager counts failures and bans.
type banManager struct {
	m *Module

	mu sync.Mutex
	// failures are the recent failures of each jail and address or IPv6
	// network that haven't led to a ban yet.
	failures map[string]*tally
	// offenses are when each address or network was banned within the
	// last day, so a repeat offender's ban grows.
	offenses map[string][]time.Time
	// active are the bans made while the panel ran, by address or network,
	// until they end.
	active map[string]banRecord
	// running says the watchers run, and count what is logged from now on;
	// total counts bans since then.
	running atomic.Bool
	total   atomic.Int64
	now     func() time.Time
	// pollEvery is how often the journal is read, and pruneEvery how often
	// what is too old to count any more is forgotten.
	pollEvery, pruneEvery time.Duration
	// maxTracked bounds the addresses whose failures are counted at once,
	// so addresses that each fail once can't fill the panel's memory, and
	// the bans remembered.
	maxTracked int
	// told counts the bans that were told one by one since toldSince, and
	// untold those after them that wait to be told together, of which
	// waiting is the latest.
	toldSince    time.Time
	told, untold int
	waiting      banRecord
	// unknownUsers are when SMB sign-ins with user names Samba doesn't know
	// were refused, by the connection they came on, until a guest's session
	// on it shows Samba let the client in as a guest, or guestGrace passes
	// and they count. Only run's goroutine touches them.
	unknownUsers map[netip.AddrPort][]time.Time
	guestGrace   time.Duration
}

// tally is the recent failures of one address in one jail.
type tally struct {
	times []time.Time
	// window is how long they count, as the jail said at the last one.
	window time.Duration
}

// last is when the latest failure was.
func (t *tally) last() time.Time {
	if len(t.times) == 0 {
		return time.Time{}
	}
	return t.times[len(t.times)-1]
}

// Bounds of what the watchers keep in memory.
const (
	pruneInterval = time.Minute
	maxTracked    = 20000
	// offenseWindow is how long a ban counts towards a longer next one.
	offenseWindow = 24 * time.Hour
	// maxToldBans is how many bans in an hour get an event and an audit
	// record each. Someone with a big block of IPv6 addresses can get as
	// many networks banned as they like, and would push everything else out
	// of the timeline and the audit log.
	maxToldBans = 200
	// guestGrace is how long an SMB sign-in with a user name Samba doesn't
	// know waits for the guest's session Samba logs at once if it let the
	// client in as a guest.
	guestGrace = 10 * time.Second
)

func newBanManager(m *Module) *banManager {
	return &banManager{
		m: m, failures: map[string]*tally{}, offenses: map[string][]time.Time{}, active: map[string]banRecord{},
		now: time.Now, pollEvery: pollInterval, pruneEvery: pruneInterval, maxTracked: maxTracked,
		unknownUsers: map[netip.AddrPort][]time.Time{}, guestGrace: guestGrace,
	}
}

// run reads what is new in the journal every couple of seconds, and counts
// failed sign-ins to the panel as they happen, until ctx ends.
func (b *banManager) run(ctx context.Context) {
	svc := b.m.services()
	if svc == nil {
		return
	}
	cursor := b.journalEnd(ctx)
	attempts, stop := b.followAudit()
	defer stop()
	b.running.Store(true)
	defer b.running.Store(false)
	journal := time.NewTicker(b.pollEvery)
	defer journal.Stop()
	prune := time.NewTicker(b.pruneEvery)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-journal.C:
			cursor = b.readJournal(ctx, cursor)
		case addr := <-attempts:
			b.fail(ctx, JailPanel, addr, b.now())
		case <-prune.C:
			b.prune(b.now())
			b.tellRest(ctx)
		}
	}
}

// prune forgets what is too old to matter: failures past the time they
// count for, offenses older than a day and bans that ended.
func (b *banManager) prune(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, t := range b.failures {
		t.times = slices.DeleteFunc(t.times, func(at time.Time) bool { return now.Sub(at) > t.window })
		if len(t.times) == 0 {
			delete(b.failures, key)
		}
	}
	for key, times := range b.offenses {
		if times = slices.DeleteFunc(times, func(at time.Time) bool { return now.Sub(at) > offenseWindow }); len(times) == 0 {
			delete(b.offenses, key)
		} else {
			b.offenses[key] = times
		}
	}
	for key, rec := range b.active {
		if !rec.Until.After(now) {
			delete(b.active, key)
		}
	}
}

// makeRoom forgets the addresses whose last failure is oldest once more
// are counted than maxTracked, a tenth of them at a time, so a flood of
// addresses that each fail once can't fill the panel's memory. The caller
// holds b.mu.
func (b *banManager) makeRoom() { forgetOldest(b.failures, b.maxTracked, (*tally).last) }

// forgetOldest drops what a map has had longest, as last says, once it holds
// more than most: a tenth of that at a time, so it isn't sorted each time.
func forgetOldest[T any](m map[string]T, most int, last func(T) time.Time) {
	if len(m) <= most {
		return
	}
	type entry struct {
		key  string
		last time.Time
	}
	all := make([]entry, 0, len(m))
	for key, v := range m {
		all = append(all, entry{key, last(v)})
	}
	slices.SortFunc(all, func(x, y entry) int { return x.last.Compare(y.last) })
	drop := len(all) - most + max(most/10, 1)
	for _, e := range all[:min(drop, len(all))] {
		delete(m, e.key)
	}
}

// journalEnd finds where the journal ends now, so the watchers start with
// what is logged from here on.
func (b *banManager) journalEnd(ctx context.Context) string {
	svc := b.m.services()
	page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: system.JournalQuery{Units: watchedUnits, Newest: true, Limit: 1}}, agent.CallOptions{})
	if err != nil || len(page.Entries) == 0 {
		return ""
	}
	return page.Entries[0].Cursor
}

// readJournal reads the watched units' entries after cursor and counts the
// failures among them, returning where it got to.
func (b *banManager) readJournal(ctx context.Context, cursor string) string {
	svc := b.m.services()
	// What was read is complete up to the last entry, or up to now once
	// the journal has nothing more.
	var upTo time.Time
	for range 10 {
		q := system.JournalQuery{Units: watchedUnits, After: cursor, Limit: journalPage}
		if cursor == "" {
			q.Since = b.now().Add(-pollInterval * 2)
		}
		page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: q}, agent.CallOptions{})
		if err != nil {
			if ctx.Err() == nil {
				svc.Log.Debug("reading the journal for failed sign-ins", "error", err)
			}
			return cursor
		}
		for _, e := range page.Entries {
			b.entry(ctx, e)
			upTo = e.Time
		}
		if page.Cursor != "" {
			cursor = page.Cursor
		}
		if len(page.Entries) < journalPage {
			upTo = b.now()
			break
		}
	}
	b.countUnknownUsers(ctx, upTo.Add(-b.guestGrace))
	return cursor
}

// unknownUser holds an SMB sign-in with a user name Samba doesn't know
// until it is clear whether Samba let the client in as a guest. Once too
// many connections have one waiting, a new one counts at once, so a flood
// of them can't fill the panel's memory.
func (b *banManager) unknownUser(ctx context.Context, conn netip.AddrPort, at time.Time) {
	if _, waiting := b.unknownUsers[conn]; !waiting && len(b.unknownUsers) >= b.maxTracked {
		b.fail(ctx, JailSMB, conn.Addr(), at)
		return
	}
	b.unknownUsers[conn] = append(b.unknownUsers[conn], at)
}

// guest takes the earliest sign-in waiting on a connection for the one
// Samba let in as the guest whose session it logged.
func (b *banManager) guest(conn netip.AddrPort) {
	switch waiting := b.unknownUsers[conn]; len(waiting) {
	case 0:
	case 1:
		delete(b.unknownUsers, conn)
	default:
		b.unknownUsers[conn] = waiting[1:]
	}
}

// countUnknownUsers counts the sign-ins with user names Samba doesn't know
// that were refused before cutoff with no guest's session after them.
func (b *banManager) countUnknownUsers(ctx context.Context, cutoff time.Time) {
	for conn, waiting := range b.unknownUsers {
		n := 0
		for n < len(waiting) && !waiting[n].After(cutoff) {
			b.fail(ctx, JailSMB, conn.Addr(), waiting[n])
			n++
		}
		if n == len(waiting) {
			delete(b.unknownUsers, conn)
		} else if n > 0 {
			b.unknownUsers[conn] = waiting[n:]
		}
	}
}

// entry counts a failure an entry describes.
func (b *banManager) entry(ctx context.Context, e system.JournalEntry) {
	switch e.Unit {
	case "ssh.service", "sshd.service":
		if addr, user, ok := ParseSSH(e.Message); ok {
			jail := JailSSH
			if user != "" && b.accountUser(ctx, user) {
				jail = JailSFTP
			}
			b.fail(ctx, jail, addr, e.Time)
		}
	case "racksail-edge.service":
		f, ok := edge.ParseSignInFailure(e.Message)
		switch {
		case ok && f.App == edge.AppWordPress:
			b.failMany(ctx, JailWordPress, f.Client, e.Time, f.Failures)
		case ok && f.App == edge.AppWebDAV:
			b.failMany(ctx, JailWebDAV, f.Client, e.Time, f.Failures)
		}
	case "smbd.service":
		rec, ok := ParseSamba(e.Message)
		switch {
		case !ok:
		case rec.Outcome == SambaRefused:
			b.fail(ctx, JailSMB, rec.Conn.Addr(), e.Time)
		case rec.Outcome == SambaUnknownUser:
			b.unknownUser(ctx, rec.Conn, e.Time)
		case rec.Outcome == SambaGuest:
			b.guest(rec.Conn)
		}
	default:
		if addr, ok := ParseMail(e.Message); ok {
			b.fail(ctx, JailMail, addr, e.Time)
		}
	}
}

// accountUser reports whether a user name is an account's, whose people
// sign in over SFTP rather than to a shell.
func (b *banManager) accountUser(ctx context.Context, user string) bool {
	svc := b.m.services()
	page, _, err := account.Kind.List(ctx, svc.Store, store.Query{Index: map[string]string{"slug": user}, Limit: 1})
	return err == nil && len(page) > 0
}

// maxAttempts is how many failed sign-ins to the panel wait to be counted,
// as while a ban is put in place.
const maxAttempts = 4096

// followAudit has the addresses of sign-ins to the panel that failed or
// were refused come in over the channel it returns, as they are recorded,
// until stop is called. Reading them from the audit log afterwards would
// miss those it counts together on one record.
func (b *banManager) followAudit() (attempts <-chan netip.Addr, stop func()) {
	log, ok := b.m.services().Audit.(events.AuditFollower)
	if !ok {
		return nil, func() {}
	}
	ch := make(chan netip.Addr, maxAttempts)
	return ch, log.FollowAudit(func(r events.AuditRecord) {
		if addr, ok := signInFailure(r); ok {
			select {
			case ch <- addr:
			default:
			}
		}
	})
}

// signInFailure reads from a record of the audit log which address failed to
// sign in to the panel.
func signInFailure(r events.AuditRecord) (netip.Addr, bool) {
	if r.Action != events.SignInAction || r.Outcome != events.OutcomeFailed && r.Outcome != events.OutcomeDenied {
		return netip.Addr{}, false
	}
	if r.Reason == auth.ReasonLockedOut {
		// Nothing was guessed, and it may well be the user, whom someone
		// else's guesses keep out.
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(r.Actor.IP)
	return addr.Unmap(), err == nil
}

// fail counts one failed sign-in and bans the address once it failed too
// often.
func (b *banManager) fail(ctx context.Context, jail string, addr netip.Addr, at time.Time) {
	b.failMany(ctx, jail, addr, at, 1)
}

// failMany counts n failed sign-ins at once, as one XML-RPC request can
// try many, and bans the address, or the IPv6 network it is in, once it
// failed too often.
func (b *banManager) failMany(ctx context.Context, jail string, addr netip.Addr, at time.Time, n int) {
	svc := b.m.services()
	addr = addr.Unmap()
	if svc == nil || n < 1 || !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() {
		return
	}
	fw, err := singleton(ctx, svc.Store, Firewall)
	if err != nil || fw == nil {
		return
	}
	spec := fw.Spec
	j := spec.jail(jail)
	if spec.Bans.Disabled || j.Disabled || j.MaxRetry <= 0 {
		return
	}
	single := netip.PrefixFrom(addr, addr.BitLen())
	if protectedBy(single, spec.Allow) || protectedBy(single, spec.Bans.Ignore) {
		return
	}
	target := banTarget(addr, spec.Bans.ipv6Network())
	if at.IsZero() || at.After(b.now()) {
		at = b.now()
	}
	key := jail + " " + target.String()
	window := time.Duration(j.FindTime) * time.Second
	b.mu.Lock()
	t := b.failures[key]
	if t == nil {
		t = &tally{}
		b.failures[key] = t
	}
	t.window = window
	for range min(n, j.MaxRetry) {
		t.times = append(t.times, at)
	}
	t.times = slices.DeleteFunc(t.times, func(x time.Time) bool { return at.Sub(x) > window })
	count := len(t.times)
	if count < j.MaxRetry {
		b.makeRoom()
		b.mu.Unlock()
		return
	}
	delete(b.failures, key)
	// A repeat offender's ban doubles each time within a day.
	duration := time.Duration(j.BanTime) * time.Second
	offenses := slices.DeleteFunc(b.offenses[target.String()], func(x time.Time) bool { return at.Sub(x) > offenseWindow })
	if spec.escalates() {
		for range offenses {
			duration = min(duration*2, maxBanTime)
		}
	}
	b.offenses[target.String()] = append(offenses, at)
	forgetOldest(b.offenses, b.maxTracked, func(times []time.Time) time.Time { return times[len(times)-1] })
	b.mu.Unlock()
	reason := fmt.Sprintf("%d failed %s sign-ins within %s", count, jailTitle(jail), window)
	if !target.IsSingleIP() {
		reason += ", from addresses of " + target.String()
	}
	b.ban(ctx, jail, target, duration, reason, count)
}

// banTarget is what failures of an address count towards and its ban
// covers: the address itself for IPv4, and the network of the given size
// it is in for IPv6.
func banTarget(addr netip.Addr, v6bits int) netip.Prefix {
	if addr.Is4() {
		return netip.PrefixFrom(addr, 32)
	}
	p, err := addr.Prefix(v6bits)
	if err != nil {
		return netip.PrefixFrom(addr, 128)
	}
	return p
}

func jailTitle(jail string) string {
	switch jail {
	case JailSSH:
		return "SSH"
	case JailSFTP:
		return "SFTP"
	case JailPanel:
		return "panel"
	case JailMail:
		return "mail"
	case JailWordPress:
		return "WordPress"
	case JailSMB:
		return "SMB"
	case JailWebDAV:
		return "WebDAV"
	}
	return jail
}

// ban puts an address in a jail's ban set for a while and records why.
func (b *banManager) ban(ctx context.Context, jail string, p netip.Prefix, d time.Duration, reason string, failures int) {
	svc := b.m.services()
	value := banValue(p)
	ref := system.FirewallSet("ban_"+jail, p.Addr().Is6())
	_, err := BanNetwork.Call(ctx, svc.Agent, BanNetworkInput{Set: ref, Address: value, Timeout: d}, agent.CallOptions{})
	if err != nil {
		svc.Log.Warn("banning an address", "address", value, "jail", jail, "error", err)
		return
	}
	b.total.Add(1)
	now := b.now()
	rec := banRecord{Address: value, Jail: jail, Reason: reason, Failures: failures, At: now, Until: now.Add(d)}
	b.mu.Lock()
	b.active[value] = rec
	forgetOldest(b.active, b.maxTracked, func(r banRecord) time.Time { return r.At })
	if now.Sub(b.toldSince) >= time.Hour {
		b.toldSince, b.told = now, 0
	}
	alone := b.told < maxToldBans
	if alone {
		b.told++
	} else {
		b.untold++
		b.waiting = rec
	}
	b.mu.Unlock()
	if alone {
		b.tell(ctx, rec, 0)
	}
}

// tellRest tells of the bans that wait, on the latest of them.
func (b *banManager) tellRest(ctx context.Context) {
	b.mu.Lock()
	rec, n := b.waiting, b.untold
	b.untold = 0
	b.mu.Unlock()
	if n > 0 {
		b.tell(ctx, rec, n-1)
	}
}

// tell puts a watcher's ban in the timeline and the audit log, with how many
// others it stands for.
func (b *banManager) tell(ctx context.Context, rec banRecord, others int) {
	svc := b.m.services()
	if svc == nil {
		return
	}
	message := fmt.Sprintf("%s was banned until %s: %s.", rec.Address, rec.Until.UTC().Format(time.RFC3339), rec.Reason)
	summary := "Ban " + rec.Address + ": " + rec.Reason
	switch {
	case others == 1:
		message += " One more address was banned in the minute before."
		summary += ", and one more address"
	case others > 1:
		message += fmt.Sprintf(" %d more addresses were banned in the minute before.", others)
		summary += fmt.Sprintf(", and %d more addresses", others)
	}
	data := eventData(BanData{Address: rec.Address, Jail: rec.Jail, Failures: rec.Failures, Reason: rec.Reason, Until: &rec.Until, Others: others})
	b.m.publish(ctx, events.Event{
		Type: EventBanAdded, Severity: events.SeverityNotice, Kind: Firewall.Name(), Message: message, Data: data,
	})
	if svc.Audit != nil {
		if err := svc.Audit.Record(context.WithoutCancel(ctx), events.AuditRecord{
			Actor: *systemActor, Action: "network.firewall.ban", Kind: Firewall.Name(), Scope: store.ServerScope(),
			Outcome: events.OutcomeSuccess, Summary: summary, Details: data,
		}); err != nil {
			svc.Log.Warn("recording a ban in the audit log", "error", err)
		}
	}
}

// recordManual remembers a ban someone made by hand, for the list.
func (b *banManager) recordManual(ctx context.Context, p netip.Prefix, d time.Duration, reason string) {
	value := p.Addr().String()
	if !p.IsSingleIP() {
		value = p.String()
	}
	if reason == "" {
		reason = "banned by hand"
	}
	now := b.now()
	until := now.Add(d)
	b.mu.Lock()
	b.active[value] = banRecord{Address: value, Jail: JailManual, Reason: reason, At: now, Until: until}
	b.mu.Unlock()
	b.total.Add(1)
	b.m.publish(ctx, events.Event{
		Type: EventBanAdded, Severity: events.SeverityNotice, Kind: Firewall.Name(),
		Message: fmt.Sprintf("%s was banned until %s: %s.", value, until.UTC().Format(time.RFC3339), reason),
		Data:    eventData(BanData{Address: value, Jail: JailManual, Reason: reason, Until: &until}),
	})
}

// forget drops a ban that was lifted, and those of the addresses and
// networks it covers, which lifting it lifted too.
func (b *banManager) forget(ctx context.Context, p netip.Prefix) {
	value := p.Addr().String()
	if !p.IsSingleIP() {
		value = p.String()
	}
	b.mu.Lock()
	rec, found := b.active[value]
	for key, r := range b.active {
		if q, ok := parseAddrOrPrefix(key); ok && q.Overlaps(p) {
			if !found {
				rec, found = r, true
			}
			delete(b.active, key)
		}
	}
	delete(b.offenses, value)
	b.mu.Unlock()
	if !found {
		rec = banRecord{Address: value}
	}
	b.m.publish(ctx, events.Event{
		Type: EventBanLifted, Severity: events.SeverityInfo, Kind: Firewall.Name(),
		Message: value + "'s ban was lifted.", Data: eventData(BanData{Address: value, Jail: rec.Jail}),
	})
}

// Ban is one address the firewall bans now.
type Ban struct {
	Address string `json:"address" doc:"The banned address or network" example:"203.0.113.66"`
	Jail    string `json:"jail" enum:"ssh,sftp,panel,mail,wordpress,smb,webdav,manual" doc:"What banned it"`
	// Remaining is how long the ban lasts still.
	Remaining time.Duration `json:"remaining" doc:"How much longer the ban lasts, in nanoseconds"`
	Until     time.Time     `json:"until" doc:"When the ban ends"`
	Reason    string        `json:"reason,omitempty" doc:"Why it was banned, when the panel knows"`
	Failures  int           `json:"failures,omitempty" doc:"How many failures led to the ban"`
	BannedAt  *time.Time    `json:"bannedAt,omitempty" doc:"When it was banned, when the panel knows"`
}

// list reads the bans from the firewall's sets, with the reasons the
// panel knows from bans it made since it started, or from the timeline.
func (b *banManager) list(ctx context.Context) ([]Ban, error) {
	svc := b.m.services()
	if svc == nil {
		return nil, errNoServices
	}
	now := b.now()
	var out []Ban
	for _, jail := range append(slices.Clone(watchedJails), JailManual) {
		for _, v6 := range []bool{false, true} {
			list, err := agent.ListFirewallElements.Call(ctx, svc.Agent, agent.SetRefInput{Set: system.FirewallSet("ban_"+jail, v6)}, agent.CallOptions{})
			if err != nil {
				if agent.ErrNotFound.Is(err) {
					continue
				}
				return nil, err
			}
			for _, e := range list.Elements {
				out = append(out, Ban{Address: e.Value, Jail: jail, Remaining: e.Timeout, Until: now.Add(e.Timeout).Truncate(time.Second)})
			}
		}
	}
	known := b.known(ctx)
	for i := range out {
		if rec, ok := known[out[i].Address]; ok && (rec.Jail == out[i].Jail || rec.Jail == "") {
			at := rec.At
			out[i].Reason, out[i].Failures, out[i].BannedAt = rec.Reason, rec.Failures, &at
		}
	}
	slices.SortFunc(out, compareBans)
	return out, nil
}

// compareBans orders bans by address, IPv4 first, then by what banned
// them, which tells every ban apart. Nothing of it changes while a ban
// lasts, as how long it has left does, so pages read moments apart follow
// each other without showing a ban twice or skipping one.
func compareBans(x, y Ban) int {
	if c := compareBanValues(x.Address, y.Address); c != 0 {
		return c
	}
	return strings.Compare(x.Jail, y.Jail)
}

// compareBanValues orders what bans hold, addresses, networks and ranges,
// by their first address and then their size.
func compareBanValues(a, b string) int {
	pa, okA := banStart(a)
	pb, okB := banStart(b)
	switch {
	case okA && okB:
		if c := pa.Addr().Compare(pb.Addr()); c != 0 {
			return c
		}
		if c := cmp.Compare(pb.Bits(), pa.Bits()); c != 0 {
			return c
		}
	case okA:
		return -1
	case okB:
		return 1
	}
	return strings.Compare(a, b)
}

// banStart is the network a ban's value starts with: the address of a
// range, or the address or network itself.
func banStart(v string) (netip.Prefix, bool) {
	if first, _, isRange := strings.Cut(v, "-"); isRange {
		v = first
	}
	return parseAddrOrPrefix(v)
}

// banCursor is where a page of bans ended: the last ban's place in their
// order, so the next page starts after it even when bans came or went in
// between.
type banCursor struct {
	Address string `json:"a"`
	Jail    string `json:"j"`
}

// defaultBanPage is how many bans a page has when the request doesn't say.
const defaultBanPage = 100

// pageBans returns the page of bans after cursor, and the cursor of the
// page after it, empty on the last.
func pageBans(all []Ban, cursor string, limit int) ([]Ban, string, error) {
	if limit <= 0 {
		limit = defaultBanPage
	}
	start := 0
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		var c banCursor
		if err == nil {
			err = json.Unmarshal(raw, &c)
		}
		if err != nil {
			return nil, "", i18n.ErrBadRequest.New("reason", "the cursor isn't one a page of bans returned")
		}
		after := Ban{Address: c.Address, Jail: c.Jail}
		start = len(all)
		for i, b := range all {
			if compareBans(b, after) > 0 {
				start = i
				break
			}
		}
	}
	end := min(start+limit, len(all))
	page := all[start:end]
	if end == len(all) {
		return page, "", nil
	}
	last := page[len(page)-1]
	raw, err := json.Marshal(banCursor{Address: last.Address, Jail: last.Jail})
	if err != nil {
		return nil, "", err
	}
	return page, base64.RawURLEncoding.EncodeToString(raw), nil
}

// known are the reasons of bans: those made since the panel started, and
// from the timeline those of the last week.
func (b *banManager) known(ctx context.Context) map[string]banRecord {
	svc := b.m.services()
	out := map[string]banRecord{}
	if tl, ok := svc.Events.(events.Timeline); ok {
		q := events.Query{Types: []string{EventBanAdded}, Since: b.now().Add(-maxBanTime), Limit: store.MaxLimit}
		if list, _, err := tl.QueryEvents(ctx, q); err == nil {
			// Newest first: the first of each address is its latest ban.
			for _, e := range list {
				var d BanData
				if json.Unmarshal(e.Data, &d) != nil {
					continue
				}
				if _, seen := out[d.Address]; !seen {
					out[d.Address] = banRecord{Address: d.Address, Jail: d.Jail, Reason: d.Reason, Failures: d.Failures, At: e.Time}
				}
			}
		}
	}
	b.mu.Lock()
	for addr, rec := range b.active {
		out[addr] = rec
	}
	b.mu.Unlock()
	return out
}

// failuresNow counts the addresses with failures that haven't led to a
// ban yet, for the metrics.
func (b *banManager) failuresNow() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.failures)
}

// actorIP is where an actor came from, when it says.
func actorIP(a *auth.Actor) (netip.Addr, bool) {
	if a == nil {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(a.IP)
	return addr.Unmap(), err == nil
}
