package network

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The brute-force watchers read what SSH, the mail servers and the edge log
// to the journal, and the panel's own record of failed sign-ins, count the
// failures of each address, and ban an address that fails too often within
// a while by putting it in one of the firewall's ban sets, from which it
// drops out on its own when the ban ends.

// watchedUnits are the units whose journal the watchers read.
var watchedUnits = []string{
	"ssh.service", "sshd.service",
	"postfix@-.service", "postfix.service", "cyrus-imapd.service", "dovecot.service",
	"racksail-edge.service",
}

// pollInterval is how often the watchers read what is new.
const (
	pollInterval      = 2 * time.Second
	auditPollInterval = 5 * time.Second
	// journalPage is how many entries one read takes at most.
	journalPage = 1000
)

var (
	sshFailure = []*regexp.Regexp{
		regexp.MustCompile(`^Failed (?:password|keyboard-interactive/pam|none) for (?:invalid user )?(\S*) from (\S+) port \d+`),
		regexp.MustCompile(`^Invalid user (\S*) from (\S+) port \d+`),
		regexp.MustCompile(`^error: maximum authentication attempts exceeded for (?:invalid user )?(\S*) from (\S+) port \d+`),
	}
	// sshScan are probes that never get as far as a user name.
	sshScan = []*regexp.Regexp{
		regexp.MustCompile(`^banner exchange: Connection from (\S+) port \d+: invalid format`),
		regexp.MustCompile(`^Unable to negotiate with (\S+) port \d+: no matching`),
	}
	mailFailure = []*regexp.Regexp{
		// Postfix: warning: unknown[203.0.113.7]: SASL LOGIN authentication failed
		regexp.MustCompile(`\[([0-9a-fA-F:.]+)\]: SASL [A-Z0-9-]+ authentication failed`),
		// Cyrus IMAP: badlogin: host [203.0.113.7] plain [SASL(-13): ...]
		regexp.MustCompile(`badlogin: .*?\[([0-9a-fA-F:.]+)\]`),
		// Dovecot: auth failed ... rip=203.0.113.7
		regexp.MustCompile(`(?:auth failed|Authentication failure|password mismatch).*\brip=([0-9a-fA-F:.]+)`),
	}
	edgeURI    = regexp.MustCompile(`"?uri"?[=:]\s*"?(/[^"\s?]*)`)
	edgeMethod = regexp.MustCompile(`"?method"?[=:]\s*"?([A-Z]+)`)
	edgeStatus = regexp.MustCompile(`"?status"?[=:]\s*"?(\d{3})`)
	edgeClient = regexp.MustCompile(`"?(?:client_ip|remote_ip)"?[=:]\s*"?([0-9a-fA-F:.]+)`)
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

// ParseWordPress reads a failed WordPress sign-in from the edge's access
// log: a POST to wp-login.php answered with the sign-in page again (200)
// rather than a redirect, or any POST to xmlrpc.php, through which sign-ins
// are guessed in bulk. The log line may be JSON or key=value text.
func ParseWordPress(message string) (netip.Addr, bool) {
	uri, method, status, client := edgeURI.FindStringSubmatch(message), edgeMethod.FindStringSubmatch(message),
		edgeStatus.FindStringSubmatch(message), edgeClient.FindStringSubmatch(message)
	if uri == nil || method == nil || status == nil || client == nil || method[1] != "POST" {
		return netip.Addr{}, false
	}
	path := strings.ToLower(uri[1])
	failed := (strings.HasSuffix(path, "/wp-login.php") && status[1] == "200") || strings.HasSuffix(path, "/xmlrpc.php")
	if !failed {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(client[1])
	return a.Unmap(), err == nil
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

	mu       sync.Mutex
	failures map[string][]time.Time
	// offenses are when each address was banned within the last day, so a
	// repeat offender's ban grows.
	offenses map[string][]time.Time
	// active are the bans made while the panel ran, by address.
	active map[string]banRecord
	// audit is how many failures of each audit record were counted.
	audit map[store.ID]int
	// running says the watchers run; total counts bans since then.
	running atomic.Bool
	total   atomic.Int64
	now     func() time.Time
	// pollEvery and auditEvery are how often the journal and the panel's
	// failed sign-ins are read.
	pollEvery, auditEvery time.Duration
}

func newBanManager(m *Module) *banManager {
	return &banManager{
		m: m, failures: map[string][]time.Time{}, offenses: map[string][]time.Time{}, active: map[string]banRecord{},
		audit: map[store.ID]int{}, now: time.Now, pollEvery: pollInterval, auditEvery: auditPollInterval,
	}
}

// run reads what is new every couple of seconds until ctx ends.
func (b *banManager) run(ctx context.Context) {
	svc := b.m.services()
	if svc == nil {
		return
	}
	b.running.Store(true)
	defer b.running.Store(false)
	cursor := b.journalEnd(ctx)
	auditSince := b.now().Add(-time.Minute)
	journal := time.NewTicker(b.pollEvery)
	defer journal.Stop()
	audit := time.NewTicker(b.auditEvery)
	defer audit.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-journal.C:
			cursor = b.readJournal(ctx, cursor)
		case <-audit.C:
			auditSince = b.readAudit(ctx, auditSince)
		}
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
		}
		if page.Cursor != "" {
			cursor = page.Cursor
		}
		if len(page.Entries) < journalPage {
			break
		}
	}
	return cursor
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
		if addr, ok := ParseWordPress(e.Message); ok {
			b.fail(ctx, JailWordPress, addr, e.Time)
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

// readAudit counts the panel's failed and refused sign-ins recorded since
// a moment ago, those that repeated an earlier record included.
func (b *banManager) readAudit(ctx context.Context, since time.Time) time.Time {
	svc := b.m.services()
	if svc.Audit == nil {
		return since
	}
	now := b.now()
	// A refusal that repeats an earlier one adds to that record, which can
	// be up to an hour old, so the last hour's are read again each time.
	q := events.Query{Types: []string{"auth.sign_in"}, Since: now.Add(-time.Hour), Limit: store.MaxLimit}
	for range 5 {
		records, next, err := svc.Audit.QueryAudit(ctx, q)
		if err != nil {
			return since
		}
		for _, r := range records {
			if r.Outcome != events.OutcomeFailed && r.Outcome != events.OutcomeDenied {
				continue
			}
			count := 1 + r.Repeats
			b.mu.Lock()
			seen, known := b.audit[r.ID]
			b.audit[r.ID] = count
			b.mu.Unlock()
			if !known && r.Time.Before(since) && (r.LastTime == nil || r.LastTime.Before(since)) {
				// Recorded before the watcher started.
				continue
			}
			addr, err := netip.ParseAddr(r.Actor.IP)
			if err != nil {
				continue
			}
			for range count - seen {
				b.fail(ctx, JailPanel, addr.Unmap(), now)
			}
		}
		if next == "" {
			break
		}
		q.Cursor = next
	}
	b.mu.Lock()
	for id := range b.audit {
		if len(b.audit) <= 10000 {
			break
		}
		delete(b.audit, id)
	}
	b.mu.Unlock()
	return now
}

// fail counts one failed sign-in and bans the address once it failed too
// often.
func (b *banManager) fail(ctx context.Context, jail string, addr netip.Addr, at time.Time) {
	svc := b.m.services()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() {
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
	if at.IsZero() || at.After(b.now()) {
		at = b.now()
	}
	key := jail + " " + addr.String()
	window := time.Duration(j.FindTime) * time.Second
	b.mu.Lock()
	times := append(b.failures[key], at)
	times = slices.DeleteFunc(times, func(t time.Time) bool { return at.Sub(t) > window })
	if len(times) < j.MaxRetry {
		b.failures[key] = times
		b.mu.Unlock()
		return
	}
	delete(b.failures, key)
	// A repeat offender's ban doubles each time within a day.
	duration := time.Duration(j.BanTime) * time.Second
	offenses := slices.DeleteFunc(b.offenses[addr.String()], func(t time.Time) bool { return at.Sub(t) > 24*time.Hour })
	if spec.escalates() {
		for range offenses {
			duration = min(duration*2, maxBanTime)
		}
	}
	b.offenses[addr.String()] = append(offenses, at)
	b.mu.Unlock()
	reason := fmt.Sprintf("%d failed %s sign-ins within %s", len(times), jailTitle(jail), window)
	b.ban(ctx, jail, single, duration, reason, len(times))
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
	}
	return jail
}

// ban puts an address in a jail's ban set for a while and records why.
func (b *banManager) ban(ctx context.Context, jail string, p netip.Prefix, d time.Duration, reason string, failures int) {
	svc := b.m.services()
	value := p.Addr().String()
	if !p.IsSingleIP() {
		value = p.String()
	}
	ref := system.FirewallSet("ban_"+jail, p.Addr().Is6())
	_, err := agent.AddFirewallElements.Call(ctx, svc.Agent, agent.SetElementsInput{Set: ref, Elements: []system.SetElement{{Value: value, Timeout: d}}}, agent.CallOptions{})
	if err != nil {
		svc.Log.Warn("banning an address", "address", value, "jail", jail, "error", err)
		return
	}
	b.total.Add(1)
	now := b.now()
	until := now.Add(d)
	b.mu.Lock()
	b.active[value] = banRecord{Address: value, Jail: jail, Reason: reason, Failures: failures, At: now, Until: until}
	b.mu.Unlock()
	message := fmt.Sprintf("%s was banned until %s: %s.", value, until.UTC().Format(time.RFC3339), reason)
	b.m.publish(ctx, events.Event{
		Type: EventBanAdded, Severity: events.SeverityNotice, Kind: Firewall.Name(), Message: message,
		Data: eventData(BanData{Address: value, Jail: jail, Failures: failures, Reason: reason, Until: &until}),
	})
	if svc.Audit != nil {
		details, _ := json.Marshal(BanData{Address: value, Jail: jail, Failures: failures, Reason: reason, Until: &until})
		if err := svc.Audit.Record(context.WithoutCancel(ctx), events.AuditRecord{
			Actor: *systemActor, Action: "network.firewall.ban", Kind: Firewall.Name(), Scope: store.ServerScope(),
			Outcome: events.OutcomeSuccess, Summary: "Ban " + value + ": " + reason, Details: details,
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

// forget drops a ban that was lifted.
func (b *banManager) forget(ctx context.Context, p netip.Prefix) {
	value := p.Addr().String()
	if !p.IsSingleIP() {
		value = p.String()
	}
	b.mu.Lock()
	rec, ok := b.active[value]
	delete(b.active, value)
	delete(b.offenses, value)
	b.mu.Unlock()
	if !ok {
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
	Jail    string `json:"jail" enum:"ssh,sftp,panel,mail,wordpress,manual" doc:"What banned it"`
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
				out = append(out, Ban{Address: e.Value, Jail: jail, Remaining: e.Timeout, Until: now.Add(e.Timeout)})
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
	slices.SortFunc(out, func(x, y Ban) int {
		if x.Until.Equal(y.Until) {
			return strings.Compare(x.Address, y.Address)
		}
		if x.Until.After(y.Until) {
			return -1
		}
		return 1
	})
	return out, nil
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
