package mail

import (
	"context"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Defaults of what a spec leaves out.
const (
	defaultMessageSizeMB  = 50
	defaultReportDays     = 180
	defaultMailboxPerHour = 200
	defaultAccountPerHour = 1000
	defaultLocalPerHour   = 200
	defaultRecipients     = 100
	defaultJunkScore      = 6
	defaultQuarantine     = 15
	defaultRejectScore    = 30
	defaultSelector       = "rs1"
	defaultDKIMBits       = 2048
	defaultMTASTSMaxAge   = 7
	defaultUploadMB       = 25
	defaultSessionHours   = 8
)

// WebmailPlugins are the Roundcube plugins webmail may turn on, beside the
// panel's own.
var WebmailPlugins = []string{"managesieve", "markasjunk", "archive", "zipdownload", "newmail_notifier", "emoticons", "vcard_attachments"}

// defaultWebmailPlugins are on when a spec names none.
var defaultWebmailPlugins = []string{"managesieve", "markasjunk", "archive", "zipdownload"}

var (
	selectorPattern = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}$`)
	sizePattern     = lazyregexp.New(`^[0-9]{1,9}$`)
	// spfDomainPattern takes domains whose labels may start with an
	// underscore, as _spf.provider.example does.
	spfDomainPattern = lazyregexp.New(`^(_?[a-z0-9]([a-z0-9_-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
)

func field(path string, reason string) i18n.FieldError {
	return i18n.Field(path, i18n.ErrBadValue, "reason", reason)
}

func invalid(fields []i18n.FieldError) error {
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// checkAddresses checks a list of addresses.
func checkAddresses(path string, list []string) []i18n.FieldError {
	var out []i18n.FieldError
	for i, a := range list {
		if !mailauth.ValidAddress(a) {
			out = append(out, field(fmt.Sprintf("%s[%d]", path, i), "use an email address in lowercase, such as jo@example.com"))
		}
	}
	return out
}

// checkSenders checks allow and block lists: addresses or @domains.
func checkSenders(path string, list []string) []i18n.FieldError {
	var out []i18n.FieldError
	for i, s := range list {
		if d, ok := strings.CutPrefix(s, "@"); ok && mailauth.ValidDomain(d) {
			continue
		}
		if !mailauth.ValidAddress(s) {
			out = append(out, field(fmt.Sprintf("%s[%d]", path, i), "use an address such as jo@example.com, or a whole domain as @example.com, in lowercase"))
		}
	}
	return out
}

func checkRelay(path string, r RelaySettings) []i18n.FieldError {
	var out []i18n.FieldError
	if r.Host != "" && !mailauth.ValidDomain(r.Host) {
		if _, err := netip.ParseAddr(r.Host); err != nil {
			out = append(out, field(path+".host", "use the relay's host name, such as smtp.relay.example"))
		}
	}
	if r.Host == "" && (r.Username != "" || r.Port != 0) {
		out = append(out, field(path+".host", "name the relay, or leave the rest of it out"))
	}
	return out
}

func defaultServer(_ context.Context, obj *store.Object[ServerSpec, ServerStatus]) error {
	s := &obj.Spec
	s.Hostname = strings.ToLower(strings.TrimSpace(s.Hostname))
	if s.MessageSizeMB == 0 {
		s.MessageSizeMB = defaultMessageSizeMB
	}
	if s.ReportDays == 0 {
		s.ReportDays = defaultReportDays
	}
	l := &s.Limits
	if l.MailboxPerHour == 0 {
		l.MailboxPerHour = defaultMailboxPerHour
	}
	if l.AccountPerHour == 0 {
		l.AccountPerHour = defaultAccountPerHour
	}
	if l.LocalPerHour == 0 {
		l.LocalPerHour = defaultLocalPerHour
	}
	if l.RecipientsPerMessage == 0 {
		l.RecipientsPerMessage = defaultRecipients
	}
	sp := &s.Spam
	if sp.JunkScore == 0 {
		sp.JunkScore = defaultJunkScore
	}
	if sp.QuarantineScore == 0 {
		sp.QuarantineScore = defaultQuarantine
	}
	if sp.RejectScore == 0 {
		sp.RejectScore = defaultRejectScore
	}
	return nil
}

func validateServer(_ context.Context, obj, _ *store.Object[ServerSpec, ServerStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.Hostname != "" && !mailauth.ValidDomain(s.Hostname) {
		fields = append(fields, field("spec.hostname", "use a full host name in lowercase, such as mail.example.com"))
	}
	fields = append(fields, checkAddresses("spec.postmaster", s.Postmaster)...)
	if s.PlatformSender != "" && !mailauth.ValidAddress(s.PlatformSender) {
		fields = append(fields, field("spec.platformSender", "use an email address in lowercase"))
	}
	fields = append(fields, checkRelay("spec.relay", s.Relay)...)
	sp := effectiveSpam(s.Spam)
	if sp.JunkScore >= sp.QuarantineScore || sp.QuarantineScore >= sp.RejectScore {
		fields = append(fields, field("spec.spam", "the junk score has to be below the quarantine score, and that below the reject score"))
	}
	fields = append(fields, checkSenders("spec.spam.allowList", s.Spam.AllowList)...)
	fields = append(fields, checkSenders("spec.spam.blockList", s.Spam.BlockList)...)
	return invalid(fields)
}

// effectiveSpam fills in what spam settings leave out.
func effectiveSpam(s SpamSettings) SpamSettings {
	if s.JunkScore == 0 {
		s.JunkScore = defaultJunkScore
	}
	if s.QuarantineScore == 0 {
		s.QuarantineScore = defaultQuarantine
	}
	if s.RejectScore == 0 {
		s.RejectScore = defaultRejectScore
	}
	return s
}

func defaultDomain(_ context.Context, obj *store.Object[DomainSpec, DomainStatus]) error {
	d := &obj.Spec
	d.Name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d.Name), "."))
	d.CatchAll = strings.ToLower(strings.TrimSpace(d.CatchAll))
	setDefault(&d.DNS, "auto")
	setDefault(&d.DKIM.Mode, "on")
	setDefault(&d.DKIM.Algorithm, "rsa")
	if d.DKIM.Algorithm == "rsa" && d.DKIM.Bits == 0 {
		d.DKIM.Bits = defaultDKIMBits
	}
	setDefault(&d.DKIM.Selector, defaultSelector)
	setDefault(&d.SPF.Policy, "softfail")
	setDefault(&d.DMARC.Policy, "none")
	if d.DMARC.Percent == 0 {
		d.DMARC.Percent = 100
	}
	setDefault(&d.DMARC.Reports, "on")
	setDefault(&d.DMARC.Alignment, "relaxed")
	setDefault(&d.MTASTS.Mode, "testing")
	if d.MTASTS.MaxAgeDays == 0 {
		d.MTASTS.MaxAgeDays = defaultMTASTSMaxAge
	}
	setDefault(&d.TLSReports, "on")
	setDefault(&d.ClientSetup, "on")
	setDefault(&d.Webmail, "on")
	return nil
}

func setDefault(s *string, v string) {
	if *s == "" {
		*s = v
	}
}

func validateDomain(ctx context.Context, obj, old *store.Object[DomainSpec, DomainStatus]) error {
	d := obj.Spec
	var fields []i18n.FieldError
	if !mailauth.ValidDomain(d.Name) {
		fields = append(fields, field("spec.name", "use a domain name in lowercase, such as example.com"))
	}
	if old != nil && old.Spec.Name != d.Name {
		fields = append(fields, field("spec.name", "a mail domain's name can't change; add the new name as a domain of its own"))
	}
	if d.CatchAll != "" && !mailauth.ValidAddress(d.CatchAll) {
		fields = append(fields, field("spec.catchAll", "use an email address in lowercase"))
	}
	for _, sel := range []struct{ path, value string }{{"spec.dkim.selector", d.DKIM.Selector}, {"spec.dkim.next", d.DKIM.Next}, {"spec.dkim.previous", d.DKIM.Previous}} {
		if sel.value != "" && !selectorPattern.MatchString(sel.value) {
			fields = append(fields, field(sel.path, "use lowercase letters, digits and dashes"))
		}
	}
	if d.DKIM.Algorithm == "ed25519" && d.DKIM.Bits != 0 {
		fields = append(fields, field("spec.dkim.bits", "an Ed25519 key has no size to choose"))
	}
	for i, inc := range d.SPF.Include {
		if !spfDomainPattern.MatchString(inc) || len(inc) > 253 {
			fields = append(fields, field(fmt.Sprintf("spec.spf.include[%d]", i), "use the domain whose SPF record to include, such as _spf.provider.example"))
		}
	}
	for i, ip := range d.SPF.IPs {
		if _, err := netip.ParsePrefix(ip); err != nil {
			if _, err := netip.ParseAddr(ip); err != nil {
				fields = append(fields, field(fmt.Sprintf("spec.spf.ips[%d]", i), "use an IP address or a network such as 203.0.113.0/24"))
			}
		}
	}
	fields = append(fields, checkAddresses("spec.dmarc.reportsTo", d.DMARC.ReportsTo)...)
	if d.OutboundAddress != "" {
		if _, err := netip.ParseAddr(d.OutboundAddress); err != nil {
			fields = append(fields, field("spec.outboundAddress", "use one of the server's IP addresses"))
		}
	}
	fields = append(fields, checkRelay("spec.relay", d.Relay)...)
	fields = append(fields, checkSenders("spec.spam.allowList", d.Spam.AllowList)...)
	fields = append(fields, checkSenders("spec.spam.blockList", d.Spam.BlockList)...)
	return invalid(fields)
}

func defaultMailbox(_ context.Context, obj *store.Object[MailboxSpec, MailboxStatus]) error {
	m := &obj.Spec
	m.Address = strings.ToLower(strings.TrimSpace(m.Address))
	for i := range m.ForwardTo {
		m.ForwardTo[i] = strings.ToLower(strings.TrimSpace(m.ForwardTo[i]))
	}
	setDefault(&m.Spam.Filter, "on")
	if len(m.ForwardTo) > 0 {
		setDefault(&m.KeepCopy, "yes")
	}
	return nil
}

// domainOf returns the mail domain an address is at, in the scope given,
// from what the change set leaves.
func domainOf(ctx context.Context, rd store.Reader, scope store.Scope, address string) (*store.Object[DomainSpec, DomainStatus], error) {
	_, name, ok := mailauth.SplitAddress(address)
	if !ok {
		return nil, nil
	}
	list, _, err := Domain.List(ctx, rd, store.Query{Index: map[string]string{"name": name}, Limit: 2})
	if err != nil {
		return nil, err
	}
	for _, d := range list {
		if !d.Deleted() && d.Scope == scope {
			return d, nil
		}
	}
	return nil, nil
}

// addressUsed reports whether a mailbox or an alias other than self has
// the address.
func addressUsed(ctx context.Context, rd store.Reader, address string, self store.ID) (bool, error) {
	for _, kind := range []string{kindMailbox, kindAlias} {
		page, err := rd.List(ctx, store.Query{Kind: kind, Index: map[string]string{"address": address}, Limit: 2})
		if err != nil {
			return false, err
		}
		for _, r := range page.Items {
			if r.ID != self && !r.Deleted() {
				return true, nil
			}
		}
	}
	return false, nil
}

func validateMailbox(ctx context.Context, obj, old *store.Object[MailboxSpec, MailboxStatus]) error {
	m := obj.Spec
	var fields []i18n.FieldError
	if !mailauth.ValidAddress(m.Address) {
		fields = append(fields, field("spec.address", "use an email address in lowercase, such as jo@example.com"))
	}
	fields = append(fields, checkAddresses("spec.forwardTo", m.ForwardTo)...)
	if slices.Contains(m.ForwardTo, m.Address) {
		fields = append(fields, field("spec.forwardTo", "a mailbox already keeps its own mail; leave its own address out"))
	}
	if m.KeepCopy == "no" && len(m.ForwardTo) == 0 {
		fields = append(fields, field("spec.keepCopy", "a mailbox that forwards nothing keeps its mail"))
	}
	if m.NoQuota && m.QuotaMB > 0 {
		fields = append(fields, field("spec.noQuota", "choose a quota or no quota, not both"))
	}
	fields = append(fields, checkSenders("spec.spam.allowList", m.Spam.AllowList)...)
	fields = append(fields, checkSenders("spec.spam.blockList", m.Spam.BlockList)...)
	if len(fields) > 0 {
		return invalid(fields)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	d, err := domainOf(ctx, rd, obj.Scope, m.Address)
	if err != nil {
		return err
	}
	if d == nil {
		_, name, _ := mailauth.SplitAddress(m.Address)
		return ErrNoDomain.New("domain", name)
	}
	if used, err := addressUsed(ctx, rd, m.Address, obj.ID); err != nil {
		return err
	} else if used && (old == nil || old.Spec.Address != m.Address) {
		return ErrAddressTaken.New("value", m.Address)
	}
	return nil
}

func defaultAlias(_ context.Context, obj *store.Object[AliasSpec, AliasStatus]) error {
	a := &obj.Spec
	a.Address = strings.ToLower(strings.TrimSpace(a.Address))
	for i := range a.Destinations {
		a.Destinations[i] = strings.ToLower(strings.TrimSpace(a.Destinations[i]))
	}
	return nil
}

func validateAlias(ctx context.Context, obj, old *store.Object[AliasSpec, AliasStatus]) error {
	a := obj.Spec
	var fields []i18n.FieldError
	if !mailauth.ValidAddress(a.Address) {
		fields = append(fields, field("spec.address", "use an email address in lowercase, such as sales@example.com"))
	}
	fields = append(fields, checkAddresses("spec.destinations", a.Destinations)...)
	if slices.Contains(a.Destinations, a.Address) {
		fields = append(fields, field("spec.destinations", "an alias can't forward to itself"))
	}
	seen := map[string]bool{}
	for i, d := range a.Destinations {
		if seen[d] {
			fields = append(fields, field(fmt.Sprintf("spec.destinations[%d]", i), "give each destination once"))
		}
		seen[d] = true
	}
	if len(fields) > 0 {
		return invalid(fields)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	d, err := domainOf(ctx, rd, obj.Scope, a.Address)
	if err != nil {
		return err
	}
	if d == nil {
		_, name, _ := mailauth.SplitAddress(a.Address)
		return ErrNoDomain.New("domain", name)
	}
	if used, err := addressUsed(ctx, rd, a.Address, obj.ID); err != nil {
		return err
	} else if used && (old == nil || old.Spec.Address != a.Address) {
		return ErrAddressTaken.New("value", a.Address)
	}
	return nil
}

// mailboxIn checks that a mailbox exists in a scope, as the change set
// leaves it.
func mailboxIn(ctx context.Context, id store.ID, scope store.Scope) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	mb, err := Mailbox.Get(ctx, rd, id)
	if err != nil || mb.Deleted() || mb.Scope != scope {
		return ErrNoMailbox.New()
	}
	return nil
}

func defaultAutoresponder(_ context.Context, obj *store.Object[AutoresponderSpec, ScriptStatus]) error {
	setDefault(&obj.Spec.Mode, "on")
	if obj.Spec.IntervalDays == 0 {
		obj.Spec.IntervalDays = 1
	}
	return nil
}

func validateAutoresponder(ctx context.Context, obj, old *store.Object[AutoresponderSpec, ScriptStatus]) error {
	a := obj.Spec
	var fields []i18n.FieldError
	if !a.Starts.IsZero() && !a.Ends.IsZero() && !a.Ends.After(a.Starts) {
		fields = append(fields, field("spec.ends", "end after it starts"))
	}
	if old != nil && old.Spec.Mailbox != a.Mailbox {
		fields = append(fields, field("spec.mailbox", "an automatic reply stays with its mailbox; add one to the other mailbox instead"))
	}
	if strings.ContainsAny(a.Subject, "\r\n") {
		fields = append(fields, field("spec.subject", "keep the subject on one line"))
	}
	if len(fields) > 0 {
		return invalid(fields)
	}
	return mailboxIn(ctx, a.Mailbox, obj.Scope)
}

func validateFilter(ctx context.Context, obj, old *store.Object[FilterSpec, ScriptStatus]) error {
	f := obj.Spec
	var fields []i18n.FieldError
	if old != nil && old.Spec.Mailbox != f.Mailbox {
		fields = append(fields, field("spec.mailbox", "a filter stays with its mailbox"))
	}
	if len(f.Rules) == 0 && strings.TrimSpace(f.Script) == "" {
		fields = append(fields, field("spec.rules", "add a rule, or a script of your own"))
	}
	if len(f.Rules) > 0 && strings.TrimSpace(f.Script) != "" {
		fields = append(fields, field("spec.script", "use rules or a script of your own, not both"))
	}
	for i, r := range f.Rules {
		fields = append(fields, checkRule(fmt.Sprintf("spec.rules[%d]", i), r)...)
	}
	if len(fields) > 0 {
		return invalid(fields)
	}
	return mailboxIn(ctx, f.Mailbox, obj.Scope)
}

var (
	headerPattern = lazyregexp.New(`^[A-Za-z0-9-]{1,100}$`)
	folderPattern = lazyregexp.New(`^[^\x00-\x1f"\\*%]{1,200}$`)
)

func checkRule(p string, r FilterRule) []i18n.FieldError {
	var out []i18n.FieldError
	switch r.Field {
	case "header":
		if !headerPattern.MatchString(r.Header) {
			out = append(out, field(p+".header", "name the header, such as List-Id"))
		}
	case "size":
		if r.Match != "over" && r.Match != "under" {
			out = append(out, field(p+".match", "a size is over or under a number of KB"))
		}
		// The size goes into the Sieve script as it is written.
		if !sizePattern.MatchString(r.Value) {
			out = append(out, field(p+".value", "give the size in KB, as a whole number"))
		}
	case "any":
	default:
		if r.Match == "over" || r.Match == "under" {
			out = append(out, field(p+".match", "only a size is over or under"))
		}
		if r.Value == "" {
			out = append(out, field(p+".value", "say what to look for"))
		}
	}
	if strings.ContainsAny(r.Value, "\r\n") {
		out = append(out, field(p+".value", "keep it on one line"))
	}
	switch r.Action {
	case "move", "copy":
		if !folderPattern.MatchString(r.Target) {
			out = append(out, field(p+".target", "name the folder, such as Newsletters"))
		}
	case "redirect":
		if !mailauth.ValidAddress(r.Target) {
			out = append(out, field(p+".target", "use an email address in lowercase"))
		}
	case "reject":
		if strings.TrimSpace(r.Target) == "" || strings.ContainsAny(r.Target, "\r\n") {
			out = append(out, field(p+".target", "say why, on one line"))
		}
	}
	return out
}

func validateAppPassword(ctx context.Context, obj, old *store.Object[AppPasswordSpec, AppPasswordStatus]) error {
	a := obj.Spec
	var fields []i18n.FieldError
	for i, s := range a.Services {
		if !slices.Contains(mailauth.Services, s) {
			fields = append(fields, field(fmt.Sprintf("spec.services[%d]", i), "use smtp, imap, pop, sieve or http"))
		}
	}
	if old != nil && old.Spec.Mailbox != a.Mailbox {
		fields = append(fields, field("spec.mailbox", "an app password stays with its mailbox"))
	}
	if old == nil && !a.Expires.IsZero() && a.Expires.Before(time.Now()) {
		fields = append(fields, field("spec.expires", "choose a time still to come"))
	}
	if len(fields) > 0 {
		return invalid(fields)
	}
	return mailboxIn(ctx, a.Mailbox, obj.Scope)
}

func defaultImport(_ context.Context, obj *store.Object[ImportSpec, ImportStatus]) error {
	if obj.Spec.Source == "imap" {
		if obj.Spec.IMAP.Port == 0 {
			obj.Spec.IMAP.Port = 993
		}
		setDefault(&obj.Spec.IMAP.Security, "tls")
	}
	return nil
}

// importRoots are where Maildir folders may be imported from: accounts'
// files, data disks and the mail service's own import area.
var importRoots = []string{"/srv/racksail/", "/mnt/racksail/", mailauth.StateDir + "/import/"}

func validateImport(ctx context.Context, obj, _ *store.Object[ImportSpec, ImportStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	switch s.Source {
	case "imap":
		if err := checkSourceHost(s.IMAP.Host, s.IMAP.PrivateNetwork); err != nil {
			fields = append(fields, field("spec.imap.host", err.Error()))
		}
		if s.IMAP.Username == "" {
			fields = append(fields, i18n.Field("spec.imap.username", i18n.ErrRequired))
		}
		if s.Path != "" {
			fields = append(fields, field("spec.path", "a copy over IMAP has no path"))
		}
	case "maildir":
		clean := path.Clean(s.Path)
		inside := slices.ContainsFunc(importRoots, func(root string) bool { return strings.HasPrefix(clean+"/", root) && clean+"/" != root })
		if !path.IsAbs(s.Path) || clean != s.Path || !inside {
			fields = append(fields, field("spec.path", "use a directory under /srv/racksail or a data disk"))
		}
		if s.IMAP != (IMAPSourceSettings{}) {
			fields = append(fields, field("spec.imap", "a Maildir import needs no server"))
		}
	}
	if len(fields) > 0 {
		return invalid(fields)
	}
	return mailboxIn(ctx, s.Mailbox, obj.Scope)
}

// checkSourceHost refuses hosts written as this server or nobody's, and
// private addresses unless private allows them: what a copy over IMAP may
// connect to. Names are resolved and their addresses checked the same way
// when the copy connects.
func checkSourceHost(host string, private bool) error {
	if addr, err := netip.ParseAddr(host); err == nil {
		if _, err := mailauth.SourceAddress(context.Background(), host, private, nil, nil); err != nil || addr.Zone() != "" {
			return fmt.Errorf("use the other server's public name or address")
		}
		return nil
	}
	// A name ending in a number is an address in shorthand, such as 127.1,
	// which ValidDomain refuses with localhost's.
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || !mailauth.ValidDomain(host) {
		return fmt.Errorf("use the other server's name, such as mail.old-host.example")
	}
	return nil
}

func defaultWebmail(_ context.Context, obj *store.Object[WebmailSpec, WebmailStatus]) error {
	w := &obj.Spec
	w.Host = strings.ToLower(strings.TrimSpace(w.Host))
	setDefault(&w.Theme, "panel")
	if w.UploadMB == 0 {
		w.UploadMB = defaultUploadMB
	}
	if w.SessionHours == 0 {
		w.SessionHours = defaultSessionHours
	}
	if len(w.Plugins) == 0 {
		w.Plugins = slices.Clone(defaultWebmailPlugins)
	}
	return nil
}

func validateWebmail(_ context.Context, obj, _ *store.Object[WebmailSpec, WebmailStatus]) error {
	w := obj.Spec
	var fields []i18n.FieldError
	if w.Host != "" && !mailauth.ValidDomain(w.Host) {
		fields = append(fields, field("spec.host", "use a host name in lowercase, such as webmail.example.com"))
	}
	for i, p := range w.Plugins {
		if !slices.Contains(WebmailPlugins, p) {
			fields = append(fields, field(fmt.Sprintf("spec.plugins[%d]", i), "use one of "+strings.Join(WebmailPlugins, ", ")))
		}
	}
	if strings.ContainsAny(w.ProductName, "'\\<>\r\n") {
		fields = append(fields, field("spec.productName", "leave out quotes, backslashes and angle brackets"))
	}
	return invalid(fields)
}
