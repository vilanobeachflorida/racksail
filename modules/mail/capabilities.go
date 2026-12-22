package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// What the mail module provides the rest of the panel: the server's own
// mail server for the panel's mail, what monitoring watches, usage for
// hosting plans, and mail's part of the portable account archive.

// ErrNotSetUp says the server's mail server isn't set up yet.
var ErrNotSetUp = i18n.Define("mail.not_set_up", http.StatusConflict,
	"This server's mail server isn't set up yet. Add a mail domain, or set up a mail relay in the notification settings.")

// Capabilities implements modules.CapabilityProvider.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.bind(svc)
	return []capabilities.Provision{
		capabilities.Mail.Provide(platformMail{m: m}),
		capabilities.Monitoring.Provide(&monitoring{m: m}),
		capabilities.Usage.Provide(&usage{m: m}),
		capabilities.Archive.Provide(&archive{m: m}),
		capabilities.DNSNames.Provide(dnsNames{}),
	}
}

// dnsNames is dns.names: the domains mail is received for.
type dnsNames struct{}

// NamesUnder implements capabilities.DNSNameUsers.
func (dnsNames) NamesUnder(ctx context.Context, rd store.Reader, domain string) ([]capabilities.DNSNameUse, error) {
	var out []capabilities.DNSNameUse
	q := store.Query{Kind: kindDomain, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			var spec DomainSpec
			if r.Deleted() || json.Unmarshal(r.Spec, &spec) != nil || !capabilities.NameUnder(spec.Name, domain) {
				continue
			}
			out = append(out, capabilities.DNSNameUse{Name: spec.Name, Resource: r.ID, Kind: r.Kind, Scope: r.Scope})
		}
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}

// platformMail is mail.sending: the panel submits its own mail to Postfix
// on loopback, signed in as itself.
type platformMail struct{ m *Module }

func (p platformMail) Submission(ctx context.Context) (capabilities.MailSubmission, error) {
	svc := p.m.services()
	if svc == nil {
		return capabilities.MailSubmission{}, ErrNotSetUp.New()
	}
	if ok, err := exists(ctx, svc.Store, kindDomain); err != nil || !ok {
		return capabilities.MailSubmission{}, ErrNotSetUp.New()
	}
	pw, err := p.m.secret(ctx, nil, secretPlatform)
	if err != nil {
		return capabilities.MailSubmission{}, err
	}
	spec := ServerSpec{}
	if srv, err := serverOf(ctx, svc.Store); err == nil && srv != nil {
		spec = srv.Spec
	}
	hostname := hostnameOf(effectiveServer(spec), p.m.cachedFacts(ctx))
	from := spec.PlatformSender
	if from == "" {
		from = "racksail@" + hostname
	}
	host, port, _ := strings.Cut(render.LocalSubmission, ":")
	var n int
	fmt.Sscanf(port, "%d", &n)
	return capabilities.MailSubmission{
		Host: host, Port: n, Security: capabilities.SubmissionNone, Username: platformUser, Password: pw,
		From: from, HELO: hostname,
	}, nil
}

// monitoring is monitoring.targets.
type monitoring struct{ m *Module }

func unitCheck(name, unit string) reconcile.HealthCheck {
	return reconcile.HealthCheck{Name: name, Type: "unit", Target: unit}
}

func (mo *monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	domains, err := exists(ctx, rd, kindDomain)
	if err != nil || !domains {
		return nil, err
	}
	mailboxes, _ := exists(ctx, rd, kindMailbox)
	server := store.ServerScope()
	targets := []capabilities.MonitoringTarget{
		{Name: "Postfix", Scope: server, Units: []string{"postfix.service"}, Checks: []reconcile.HealthCheck{unitCheck("Postfix runs", "postfix.service"),
			{Name: "SMTP answers", Type: "tcp", Target: "127.0.0.1:25"}}},
		{Name: "Rspamd", Scope: server, Units: []string{"rspamd.service"}, Checks: []reconcile.HealthCheck{unitCheck("Rspamd runs", "rspamd.service")}},
		{Name: "Valkey for Rspamd", Scope: server, Units: []string{render.ValkeyService}, Checks: []reconcile.HealthCheck{unitCheck("Valkey runs", render.ValkeyService)}},
		{Name: "Mail service", Scope: server, Units: render.AuthUnitNames(mailboxes), Checks: []reconcile.HealthCheck{unitCheck("The mail service runs", render.AuthService)}},
	}
	if mailboxes {
		targets = append(targets, capabilities.MonitoringTarget{Name: "Cyrus IMAP", Scope: server, Units: []string{"cyrus-imapd.service"},
			Checks: []reconcile.HealthCheck{unitCheck("Cyrus runs", "cyrus-imapd.service"), {Name: "IMAP answers", Type: "tcp", Target: "127.0.0.1:143"}}})
	}
	if w, err := webmailOf(ctx, rd); err == nil && w != nil {
		targets = append(targets, capabilities.MonitoringTarget{Name: "Webmail", Resource: w.ID, Kind: kindWebmail, Scope: server, Units: render.WebmailUnitNames(),
			Checks: []reconcile.HealthCheck{unitCheck("Webmail answers", render.WebmailBase+".socket")}})
	}
	return targets, nil
}

func (mo *monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := mo.m.services()
	if svc == nil {
		return nil, nil
	}
	if ok, err := exists(ctx, svc.Store, kindDomain); err != nil || !ok {
		return nil, err
	}
	var out []capabilities.MetricSample
	if q, err := ListQueue.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil {
		counts := map[string]int{"active": 0, "deferred": 0, "hold": 0, "incoming": 0}
		for _, msg := range q.Messages {
			counts[msg.Queue]++
		}
		for _, name := range sortedNames(counts) {
			out = append(out, capabilities.MetricSample{Name: "racksail_mail_queue_messages", Help: "Messages waiting in the mail queue, by queue; hold is the quarantine",
				Labels: map[string]string{"queue": name}, Value: float64(counts[name])})
		}
	}
	if u, err := MailboxUsage.Call(ctx, svc.Agent, UsageInput{}, agent.CallOptions{}); err == nil {
		sent := 0
		for k, n := range u.Stats.Sent {
			if strings.HasPrefix(k, "mailbox:") {
				sent += n
			}
		}
		out = append(out, capabilities.MetricSample{Name: "racksail_mail_sent_last_hour", Help: "Messages mailboxes sent in the last hour, each recipient counting once", Value: float64(sent)})
	}
	for _, k := range []struct{ kind, name, help string }{
		{kindDomain, "racksail_mail_domains", "Mail domains"},
		{kindMailbox, "racksail_mail_mailboxes", "Mailboxes"},
		{kindAlias, "racksail_mail_aliases", "Aliases and forwarders"},
	} {
		n, err := count(ctx, svc.Store, k.kind, nil)
		if err != nil {
			return out, err
		}
		out = append(out, capabilities.MetricSample{Name: k.name, Help: k.help, Value: float64(n)})
	}
	return out, nil
}

// count counts the resources of a kind, in a scope when it is set.
func count(ctx context.Context, rd store.Reader, kind string, scope *store.Scope) (int, error) {
	n := 0
	q := store.Query{Kind: kind, Scope: scope, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return 0, err
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				n++
			}
		}
		if page.Next == "" {
			return n, nil
		}
		q.Cursor = page.Next
	}
}

// usage is hosting.usage: what an account uses of mail.
type usage struct {
	m  *Module
	mu sync.Mutex
	// sent keeps the mail service's counts for a minute, so a page of
	// accounts asks the server once.
	sent   map[string]int
	sentAt time.Time
}

func (u *usage) Meters() []capabilities.UsageMeter {
	return []capabilities.UsageMeter{
		{Name: "mail.domains", Title: "Mail domains", Unit: capabilities.UsageCount, Kind: kindDomain},
		{Name: "mail.mailboxes", Title: "Mailboxes", Unit: capabilities.UsageCount, Kind: kindMailbox},
		{Name: "mail.aliases", Title: "Aliases and forwarders", Unit: capabilities.UsageCount, Kind: kindAlias},
		{Name: "mail.storage", Title: "Mail storage", Description: "What the account's mailboxes keep", Unit: capabilities.UsageBytes},
		{Name: "mail.sent", Title: "Mail sent", Description: "Messages the account's mailboxes sent in the last hour, each recipient counting once", Unit: capabilities.UsagePerHour},
	}
}

func (u *usage) sentCounts(ctx context.Context) map[string]int {
	u.mu.Lock()
	defer u.mu.Unlock()
	if time.Since(u.sentAt) < time.Minute && u.sent != nil {
		return u.sent
	}
	svc := u.m.services()
	u.sent, u.sentAt = map[string]int{}, time.Now()
	if svc == nil {
		return u.sent
	}
	if ok, _ := exists(ctx, svc.Store, kindDomain); !ok {
		return u.sent
	}
	if res, err := MailboxUsage.Call(ctx, svc.Agent, UsageInput{}, agent.CallOptions{}); err == nil {
		u.sent = res.Stats.Sent
	}
	return u.sent
}

func (u *usage) Usage(ctx context.Context, rd store.Reader, account store.ID) ([]capabilities.UsageMeasurement, error) {
	scope := store.AccountScope(account)
	now := time.Now().UTC()
	var out []capabilities.UsageMeasurement
	for _, k := range []struct{ meter, kind string }{{"mail.domains", kindDomain}, {"mail.mailboxes", kindMailbox}, {"mail.aliases", kindAlias}} {
		n, err := count(ctx, rd, k.kind, &scope)
		if err != nil {
			return nil, err
		}
		out = append(out, capabilities.UsageMeasurement{Meter: k.meter, Value: int64(n), At: now})
	}
	var used int64
	q := store.Query{Scope: &scope, Limit: store.MaxLimit}
	for {
		list, next, err := Mailbox.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, mb := range list {
			if !mb.Deleted() {
				used += mb.Status.UsedBytes
			}
		}
		if next == "" {
			break
		}
		q.Cursor = next
	}
	out = append(out,
		capabilities.UsageMeasurement{Meter: "mail.storage", Value: used, At: now},
		capabilities.UsageMeasurement{Meter: "mail.sent", Value: int64(u.sentCounts(ctx)["account:"+string(account)]), At: now})
	return out, nil
}

// archive is accounts.archive for mail: domains, mailboxes with their
// mail as Maildir, aliases and automatic replies.
type archive struct{ m *Module }

func (a *archive) Kinds() []string {
	return []string{kindDomain, kindMailbox, kindAlias, kindAutoresponder}
}

func (a *archive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemMailDomain, capabilities.ItemMailbox, capabilities.ItemMailAlias, capabilities.ItemAutoresponder}
}

// archiveHash writes a hash the way archives carry hashes: {SCHEME}hash.
func archiveHash(h string) string {
	switch {
	case h == "" || strings.HasPrefix(h, "{"):
		return h
	case strings.HasPrefix(h, "$argon2id$"):
		return "{ARGON2ID}" + h
	case strings.HasPrefix(h, "$6$"):
		return "{SHA512-CRYPT}" + h
	case strings.HasPrefix(h, "$5$"):
		return "{SHA256-CRYPT}" + h
	case strings.HasPrefix(h, "$1$"):
		return "{MD5-CRYPT}" + h
	case strings.HasPrefix(h, "$2"):
		return "{BLF-CRYPT}" + h
	}
	return "{CRYPT}" + h
}

// archiveMailName is the directory and file name a mailbox's mail has in an
// account archive, data/mail/<domain>/<local part>.tar, since an archive's
// paths can't have an @. A byte of the local part that they can't have
// either, or that can't start a name, is written as _ and its hex code, and
// so is _ itself, so no two mailboxes share a file.
func archiveMailName(address string) (domain, local string, err error) {
	l, domain, ok := mailauth.SplitAddress(address)
	if !ok {
		return "", "", fmt.Errorf("%q isn't a mailbox's address", address)
	}
	var b strings.Builder
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', (c == '.' || c == '-') && i > 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	return domain, b.String(), nil
}

func (a *archive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	var out capabilities.ArchiveExport
	svc := a.m.services()
	var sr secrets.Reader
	if svc != nil {
		sr = svc.Secrets
	}
	switch r.Kind {
	case kindDomain:
		d, err := Domain.Decode(r)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemMailDomain, Key: "mail_domain:" + d.Spec.Name, Title: d.Spec.Name, Resource: r.ID,
			MailDomain: &capabilities.MailDomainItem{Domain: d.Spec.Name, CatchAll: d.Spec.CatchAll},
		})
	case kindMailbox:
		mb, err := Mailbox.Decode(r)
		if err != nil {
			return out, err
		}
		key := "mailbox:" + mb.Spec.Address
		item := capabilities.ArchiveItem{
			Type: capabilities.ItemMailbox, Key: key, Title: mb.Spec.Address, Resource: r.ID,
			Mailbox: &capabilities.MailboxItem{Address: mb.Spec.Address, Name: mb.Spec.Name, QuotaBytes: int64(mb.Spec.QuotaMB) << 20},
			Data:    []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir, SizeBytes: mb.Status.UsedBytes}},
		}
		domain, local, err := archiveMailName(mb.Spec.Address)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
		file := "data/mail/" + domain + "/" + local + ".tar"
		out.Contents = append(out.Contents, capabilities.ArchiveContent{
			Type: capabilities.ContentMailbox, Resource: r.ID, Item: key, Name: "mail", Path: file, Format: capabilities.FormatMaildir,
		})
		work := ".mail-export/" + domain + "/" + local
		out.Steps = append(out.Steps,
			agent.EnsureDir.Titled("Make room for the mail in the archive", agent.EnsureDirInput{Path: dir + "/data/mail/" + domain, Mode: 0o750, Parents: true}),
			ExportMaildir.Titled("Export "+mb.Spec.Address+"'s mail", ExportMaildirInput{Address: mb.Spec.Address, Dir: dir + "/" + work}),
			agent.CreateArchive.Titled("Pack "+mb.Spec.Address+"'s mail", agent.CreateArchiveInput{Root: dir, Source: work, Dest: file, Format: system.FormatTar, Mode: 0o640}),
			agent.RemovePath.Titled("Clean up after the export", agent.RemovePathInput{Path: dir + "/.mail-export", Recursive: true}),
		)
		if sr != nil {
			if h, err := a.m.mailboxHash(ctx, sr, mb.Spec); err == nil && h != "" {
				out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: key, Name: "passwordHash", Value: archiveHash(h)})
			}
		}
	case kindAlias:
		al, err := Alias.Decode(r)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemMailAlias, Key: "mail_alias:" + al.Spec.Address, Title: al.Spec.Address, Resource: r.ID,
			MailAlias: &capabilities.MailAliasItem{Address: al.Spec.Address, Destinations: al.Spec.Destinations},
		})
	case kindAutoresponder:
		ar, err := Autoresponder.Decode(r)
		if err != nil {
			return out, err
		}
		mb, err := Mailbox.Get(ctx, rd, ar.Spec.Mailbox)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemAutoresponder, Key: "autoresponder:" + mb.Spec.Address, Title: ar.Spec.Subject, Resource: r.ID,
			Autoresponder: &capabilities.AutoresponderItem{Address: mb.Spec.Address, Subject: ar.Spec.Subject, Body: ar.Spec.Body, Start: ar.Spec.Starts, End: ar.Spec.Ends},
		})
	default:
		return out, fmt.Errorf("the mail module doesn't export %s", r.Kind)
	}
	return out, nil
}

// renamed renames an address's domain as the import asks.
func renamed(req capabilities.ArchiveImport, address string) string {
	local, domain, ok := mailauth.SplitAddress(address)
	if !ok {
		return strings.ToLower(address)
	}
	return local + "@" + req.Domain(domain)
}

func (a *archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	if err := req.Validate(); err != nil {
		return plan, err
	}
	skip := func(key, reason string) {
		plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: key, Reason: reason})
	}
	known := func(kind, index, value string) bool {
		page, err := rd.List(ctx, store.Query{Kind: kind, Index: map[string]string{index: value}, Limit: 1})
		return err == nil && len(page.Items) > 0
	}
	domains := map[string]bool{}
	mailboxes := map[string]store.ID{}
	for _, it := range req.Items {
		switch it.Type {
		case capabilities.ItemMailDomain:
			name := req.Domain(strings.ToLower(it.MailDomain.Domain))
			if known(kindDomain, "name", name) {
				skip(it.Key, name+" is already a mail domain on this server")
				domains[name] = true
				continue
			}
			spec := DomainSpec{Name: name}
			if res, ok := req.Resources[it.Resource]; ok {
				_ = json.Unmarshal(res.Spec, &spec)
				spec.Name, spec.Relay.Password = name, ""
			}
			if it.MailDomain.CatchAll != "" {
				spec.CatchAll = renamed(req, it.MailDomain.CatchAll)
			}
			if spec.OutboundAddress != "" {
				// The other server's addresses aren't this one's.
				spec.OutboundAddress = ""
			}
			id := store.NewID(Domain.Info().Prefix)
			raw, _ := json.Marshal(spec)
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: kindDomain, ID: id, Scope: req.Scope, Spec: raw})
			plan.IDs[it.Key] = id
			domains[name] = true
		case capabilities.ItemMailbox:
			address := renamed(req, it.Mailbox.Address)
			_, domain, ok := mailauth.SplitAddress(address)
			switch {
			case !ok:
				skip(it.Key, it.Mailbox.Address+" isn't an address mail can be kept for")
				continue
			case !domains[domain] && !known(kindDomain, "name", domain):
				skip(it.Key, domain+" isn't among the mail domains imported")
				continue
			case known(kindMailbox, "address", address) || known(kindAlias, "address", address):
				skip(it.Key, address+" is already a mailbox or an alias on this server")
				continue
			}
			spec := MailboxSpec{Address: address, Name: it.Mailbox.Name, QuotaMB: int(it.Mailbox.QuotaBytes >> 20)}
			if res, ok := req.Resources[it.Resource]; ok {
				_ = json.Unmarshal(res.Spec, &spec)
				spec.Address, spec.Password, spec.PasswordHash = address, "", ""
			}
			change := changeset.Change{Op: changeset.OpCreate, Kind: kindMailbox, ID: store.NewID(Mailbox.Info().Prefix), Scope: req.Scope}
			if h, ok := req.Secret(it.Key, "passwordHash"); ok && mailauth.KnownHash(h) {
				spec.PasswordHash = ""
				change.Secrets = map[string]string{"passwordHash": h}
			}
			change.Spec, _ = json.Marshal(spec)
			plan.Changes = append(plan.Changes, change)
			plan.IDs[it.Key] = change.ID
			mailboxes[address] = change.ID
			if d, ok := req.DataOf(it.Key, "mail"); ok {
				plan.Steps = append(plan.Steps, maildirSteps(address, d)...)
			}
		case capabilities.ItemMailAlias:
			address := renamed(req, it.MailAlias.Address)
			_, domain, ok := mailauth.SplitAddress(address)
			if !ok || !domains[domain] && !known(kindDomain, "name", domain) {
				skip(it.Key, address+" isn't at one of the mail domains imported")
				continue
			}
			if known(kindMailbox, "address", address) || known(kindAlias, "address", address) || mailboxes[address] != "" {
				skip(it.Key, address+" is already a mailbox or an alias on this server")
				continue
			}
			var dests []string
			for _, d := range it.MailAlias.Destinations {
				if r := renamed(req, d); mailauth.ValidAddress(r) && r != address {
					dests = append(dests, r)
				}
			}
			if len(dests) == 0 {
				skip(it.Key, address+" forwards nowhere")
				continue
			}
			raw, _ := json.Marshal(AliasSpec{Address: address, Destinations: dests})
			id := store.NewID(Alias.Info().Prefix)
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: kindAlias, ID: id, Scope: req.Scope, Spec: raw})
			plan.IDs[it.Key] = id
		case capabilities.ItemAutoresponder:
			address := renamed(req, it.Autoresponder.Address)
			mbID := mailboxes[address]
			if mbID == "" {
				mbID = req.IDs["mailbox:"+it.Autoresponder.Address]
			}
			if mbID == "" {
				page, err := rd.List(ctx, store.Query{Kind: kindMailbox, Index: map[string]string{"address": address}, Limit: 1})
				if err == nil && len(page.Items) > 0 {
					mbID = page.Items[0].ID
				}
			}
			if mbID == "" {
				skip(it.Key, address+" isn't a mailbox here")
				continue
			}
			spec := AutoresponderSpec{Mailbox: mbID, Mode: "on", Subject: it.Autoresponder.Subject, Body: it.Autoresponder.Body,
				Starts: it.Autoresponder.Start, Ends: it.Autoresponder.End, IntervalDays: 1}
			if spec.Subject == "" {
				spec.Subject = "Automatic reply"
			}
			raw, _ := json.Marshal(spec)
			id := store.NewID(Autoresponder.Info().Prefix)
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: kindAutoresponder, ID: id, Scope: req.Scope, Spec: raw})
			plan.IDs[it.Key] = id
		}
	}
	return plan, nil
}

// maildirSteps put a mailbox's Maildir from an archive or a migration in
// place once the mailbox exists: unpacked first when it is a tar.
func maildirSteps(address string, d capabilities.ImportData) []agent.Step {
	if d.Unpacked {
		return []agent.Step{ImportMaildir.Titled("Import "+address+"'s mail", ImportMaildirInput{Address: address, Path: d.Path})}
	}
	root, name := path.Dir(d.Path), path.Base(d.Path)
	work := ".mail-import-" + strings.NewReplacer("@", "-at-", "+", "-").Replace(address)
	format := system.FormatOf(name)
	if format == "" || format == system.FormatZip {
		format = system.FormatTar
	}
	return []agent.Step{
		agent.ExtractArchive.Titled("Unpack "+address+"'s mail", agent.ExtractArchiveInput{Root: root, Archive: name, Dest: work, Format: format, Owner: ownerService}),
		ImportMaildir.Titled("Import "+address+"'s mail", ImportMaildirInput{Address: address, Path: root + "/" + work}),
		agent.RemovePath.Titled("Clean up after the import", agent.RemovePathInput{Path: root + "/" + work, Recursive: true}),
	}
}
