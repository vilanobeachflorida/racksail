package mail

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
	"github.com/vilanobeachflorida/racksail/spec"
)

// mailEnv is a panel with mail on and the use of mailUse applied.
type mailEnv struct {
	*modulestest.Env
	mod *Module
	dns *capabilitiestest.DNS
	u   *mailUse
}

func newMailEnv(t *testing.T) *mailEnv {
	t.Helper()
	dns := capabilitiestest.NewDNS("example.com")
	mod := New()
	e := modulestest.New(t, modulestest.Options{}, append(standIns(dns), mod)...)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	u := &mailUse{}
	e.MustApply(t, changeset.Request{Title: "Set up mail", Changes: u.changes(t, e)})
	return &mailEnv{Env: e, mod: mod, dns: dns, u: u}
}

func (e *mailEnv) server(t *testing.T) *store.Object[ServerSpec, ServerStatus] {
	t.Helper()
	srv, err := serverOf(context.Background(), e.Store)
	if err != nil || srv == nil {
		t.Fatalf("no mail server: %v", err)
	}
	return srv
}

// simBox reads a mailbox as the simulated Cyrus keeps it.
func (e *mailEnv) simBox(t *testing.T, address string) *simMailbox {
	t.Helper()
	b, ok, err := readJSON[*simMailbox](context.Background(), e.Machine.Backend().Files, simMailboxFile(address))
	if err != nil || !ok {
		t.Fatalf("%s has no mailbox in Cyrus: %v", address, err)
	}
	return b
}

func (e *mailEnv) action(t *testing.T, kind string, id store.ID, action string, input any) *changeset.ChangeSet {
	t.Helper()
	var raw json.RawMessage
	if input != nil {
		raw = modulestest.JSON(t, input)
	}
	return e.MustApply(t, changeset.Request{Title: action, Changes: []changeset.Change{{Op: changeset.OpAction, Kind: kind, ID: id, Action: action, Input: raw}}})
}

func TestMailFlows(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()

	t.Run("domain", func(t *testing.T) {
		d, err := Domain.Get(ctx, e.Store, e.u.domain)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Status.DKIM) != 1 || !strings.HasPrefix(d.Status.DKIM[0].Record, "v=DKIM1; k=rsa; p=") {
			t.Errorf("DKIM keys: %+v", d.Status.DKIM)
		}
		purposes := map[string]bool{}
		for _, r := range d.Status.Records {
			purposes[r.Purpose] = true
			// Every record is in example.com's zone, which this DNS
			// serves; the one that lets the hostname take the domain's
			// reports is the server's.
			if !r.Managed && strings.HasSuffix(r.Name, "example.com") {
				t.Errorf("%s %s isn't kept by this server's DNS, which serves example.com", r.Name, r.Type)
			}
		}
		for _, p := range []string{"mx", "spf", "dkim", "dmarc", "mta-sts", "tls-rpt", "client-setup"} {
			if !purposes[p] {
				t.Errorf("no %s record among %+v", p, d.Status.Records)
			}
		}
		if len(e.dns.Requests()) == 0 {
			t.Error("the domain's records weren't asked of the DNS")
		}
		var f mailauth.Domain
		if err := json.Unmarshal(readFile(t, e.Env, mailauth.DomainFile(mailauth.DataDir, "example.com")), &f); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("mailbox and scripts", func(t *testing.T) {
		mb, err := Mailbox.Get(ctx, e.Store, e.u.mailbox)
		if err != nil {
			t.Fatal(err)
		}
		if mb.Status.QuotaBytes != 500<<20 {
			t.Errorf("quota %d", mb.Status.QuotaBytes)
		}
		b := e.simBox(t, "jo@example.com")
		script := b.Scripts[render.SieveMain]
		if b.Active != render.SieveMain || !strings.Contains(script, `"Newsletters"`) || !strings.Contains(script, "vacation") {
			t.Errorf("the mailbox runs %q:\n%s", b.Active, script)
		}
		if _, ok := b.Folders["Junk"]; !ok {
			t.Errorf("no Junk folder: %v", b.Folders)
		}
		al, _, err := Alias.List(ctx, e.Store, store.Query{Limit: 10})
		if err != nil || len(al) != 1 || !al[0].Status.Forwarder {
			t.Errorf("the alias is %+v, %v", al, err)
		}
	})

	t.Run("send and trace", func(t *testing.T) {
		srv := e.server(t)
		e.action(t, kindServer, srv.ID, "send_test", SendTestInput{To: "jo@example.com"})
		if n := len(e.simBox(t, "jo@example.com").Folders["INBOX"].Messages); n != 1 {
			t.Fatalf("the inbox has %d messages", n)
		}
		trace, err := e.mod.trace(ctx, e.Services, traceInput{Q: "jo@example.com"}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(trace.Messages) != 1 || trace.Messages[0].Status != "delivered" || trace.Messages[0].Spam == nil {
			t.Fatalf("the trace found %+v", trace.Messages)
		}
		other, err := e.mod.trace(ctx, e.Services, traceInput{}, "example.org")
		if err != nil || len(other.Messages) != 0 {
			t.Errorf("a trace of another domain found %+v, %v", other.Messages, err)
		}
	})

	t.Run("quarantine", func(t *testing.T) {
		msg := "From: <spammer@example.net>\r\nTo: <jo@example.com>\r\nSubject: Win\r\nMessage-ID: <q1@example.net>\r\nX-Racksail-Test: quarantine\r\n\r\nWin big.\r\n"
		if _, err := e.Machine.Backend().Exec.Run(ctx, system.Command{Path: sendmail, Args: []string{"-i", "-f", "spammer@example.net", "--", "jo@example.com"}, Stdin: []byte(msg)}); err != nil {
			t.Fatal(err)
		}
		held, err := e.mod.quarantined(ctx, "jo@example.com")
		if err != nil || len(held) != 1 {
			t.Fatalf("held: %+v, %v", held, err)
		}
		view, err := e.mod.message(ctx, e.Services, held[0].ID, nil)
		if err != nil || view.Subject != "Win" || !slices.Contains(view.To, "jo@example.com") {
			t.Fatalf("the message reads %+v, %v", view, err)
		}
		e.action(t, kindMailbox, e.u.mailbox, "release_quarantined", QuarantineInput{IDs: []string{held[0].ID}})
		if held, _ := e.mod.quarantined(ctx, "jo@example.com"); len(held) != 0 {
			t.Errorf("still held: %+v", held)
		}
		if n := len(e.simBox(t, "jo@example.com").Folders["INBOX"].Messages); n != 2 {
			t.Errorf("the inbox has %d messages", n)
		}
	})

	t.Run("import", func(t *testing.T) {
		id := store.NewID(Import.Info().Prefix)
		e.MustApply(t, changeset.Request{Title: "Copy mail", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: kindImport, ID: id, Scope: e.u.scope,
			Spec:    modulestest.JSON(t, ImportSpec{Mailbox: e.u.mailbox, Source: "imap", IMAP: IMAPSourceSettings{Host: "imap.old-host.example", Username: "jo"}}),
			Secrets: map[string]string{"imap.password": "old password"},
		}}})
		imp, err := Import.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		if imp.Status.Copied != 4 || imp.Status.Runs != 1 {
			t.Fatalf("the first copy: %+v", imp.Status)
		}
		e.action(t, kindImport, id, "run", nil)
		if imp, _ = Import.Get(ctx, e.Store, id); imp.Status.Copied != 0 || imp.Status.Skipped != 4 || imp.Status.Runs != 2 {
			t.Errorf("copying again: %+v", imp.Status)
		}
		if n := len(e.simBox(t, "jo@example.com").Folders["Sent"].Messages); n != 1 {
			t.Errorf("Sent has %d messages", n)
		}
	})

	t.Run("dkim rotation", func(t *testing.T) {
		e.action(t, kindDomain, e.u.domain, "rotate_dkim", nil)
		d, _ := Domain.Get(ctx, e.Store, e.u.domain)
		if d.Spec.DKIM.Next == "" || len(d.Status.DKIM) != 2 {
			t.Fatalf("after publishing: %+v, %+v", d.Spec.DKIM, d.Status.DKIM)
		}
		next := d.Spec.DKIM.Next
		e.action(t, kindDomain, e.u.domain, "rotate_dkim", nil)
		if d, _ = Domain.Get(ctx, e.Store, e.u.domain); d.Spec.DKIM.Selector != next || d.Spec.DKIM.Previous == "" {
			t.Errorf("after signing with %s: %+v", next, d.Spec.DKIM)
		}
	})

	t.Run("deliverability", func(t *testing.T) {
		d, _ := Domain.Get(ctx, e.Store, e.u.domain)
		report := e.mod.deliverability(ctx, e.Store, d)
		checks := map[string]DeliverabilityCheck{}
		for _, c := range report.Checks {
			checks[c.ID] = c
		}
		if c := checks["dmarc"]; c.Fix != FixDMARC {
			t.Errorf("dmarc: %+v", c)
		}
		if c := checks["port25"]; c.State != statePass {
			t.Errorf("port 25: %+v", c)
		}
		if report.Address != "203.0.113.10" {
			t.Errorf("mail leaves from %q", report.Address)
		}
		c, err := fixChange(d, FixDMARC)
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: fixTitle(FixDMARC, "example.com"), Changes: []changeset.Change{c}})
		if d, _ = Domain.Get(ctx, e.Store, e.u.domain); d.Spec.DMARC.Policy != "quarantine" {
			t.Errorf("the policy is %q", d.Spec.DMARC.Policy)
		}
		if _, err := fixChange(d, FixDMARC); !ErrNoFix.Is(err) {
			t.Errorf("fixing again: %v", err)
		}
	})

	t.Run("webmail", func(t *testing.T) {
		e.MustApply(t, changeset.Request{Title: "Set up webmail", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: kindWebmail, Scope: store.ServerScope(), Spec: modulestest.JSON(t, WebmailSpec{}),
		}}})
		e.RequireUnit(t, render.WebmailBase+".socket", "active")
		if !strings.Contains(string(readFile(t, e.Env, render.RoundcubeConfig)), "racksail") {
			t.Error("Roundcube's settings don't name the panel's plugin")
		}
		mb, _ := Mailbox.Get(ctx, e.Store, e.u.mailbox)
		s, err := e.mod.openWebmail(ctx, e.Store, mb)
		if err != nil {
			t.Fatal(err)
		}
		key, err := e.mod.secret(ctx, nil, secretToken)
		if err != nil {
			t.Fatal(err)
		}
		if err := mailauth.VerifyToken([]string{key}, s.Token, "jo@example.com", time.Now()); err != nil {
			t.Errorf("the token doesn't open the mailbox: %v", err)
		}
		if s.URL != "https://webmail.example.com/?_task=login" {
			t.Errorf("webmail opens at %s", s.URL)
		}
		// Opening someone's mail in webmail is in the audit log.
		e.mod.auditWebmail(auth.WithActor(ctx, e.Admin), mb, nil)
		recs, _, err := e.Events.QueryAudit(ctx, events.Query{Subject: mb.ID, Types: []string{"mail.mailbox.webmail"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(recs) != 1 || recs[0].Outcome != events.OutcomeSuccess || recs[0].Actor.ID != e.Admin.ID || !strings.Contains(recs[0].Summary, "jo@example.com") {
			t.Errorf("the audit log has %+v", recs)
		}
	})

	t.Run("capabilities", func(t *testing.T) {
		sending, err := capabilities.Mail.Get(e.Capabilities)
		if err != nil {
			t.Fatal(err)
		}
		sub, err := sending.Submission(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if sub.Host != "127.0.0.1" || sub.Port != 10587 || sub.Username != platformUser || sub.Password == "" {
			t.Errorf("the panel submits mail as %+v", sub)
		}
		u := &usage{m: e.mod}
		got := map[string]int64{}
		list, err := u.Usage(ctx, e.Store, e.u.scope.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range list {
			got[m.Meter] = m.Value
		}
		if got["mail.domains"] != 1 || got["mail.mailboxes"] != 1 || got["mail.aliases"] != 1 {
			t.Errorf("usage %v", got)
		}
		targets, err := (&monitoring{m: e.mod}).Targets(ctx, e.Store)
		if err != nil || len(targets) < 5 {
			t.Errorf("monitoring targets %+v, %v", targets, err)
		}
	})

	t.Run("one server", func(t *testing.T) {
		srv := e.server(t)
		second := changeset.Change{Op: changeset.OpCreate, Kind: kindServer, Scope: store.ServerScope(), Spec: modulestest.JSON(t, srv.Spec)}
		// However often it's tried, as dry runs anyone may send, it's one
		// server too many, and no hook is switched off for it.
		for i := range hooks.BreakerThreshold + 1 {
			_, err := e.Submit(t, changeset.Request{Title: "Another mail server", DryRun: i > 0, Changes: []changeset.Change{second}})
			if got := i18n.From(err); !store.ErrExists.Is(err) || got.Status != http.StatusConflict {
				t.Fatalf("a second mail server: %v", err)
			}
		}
		if off := e.Hooks.Registry.Disabled(); len(off) != 0 {
			t.Errorf("hooks switched off: %+v", off)
		}
	})

	t.Run("archive", func(t *testing.T) {
		a := &archive{m: e.mod}
		var items []capabilities.ArchiveItem
		var secrets []capabilities.ArchiveSecret
		var contents []capabilities.ArchiveContent
		resources := map[store.ID]capabilities.ArchivedResource{}
		for _, kind := range a.Kinds() {
			page, err := e.Store.List(ctx, store.Query{Kind: kind, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range page.Items {
				out, err := a.Export(ctx, e.Store, r, "/srv/racksail/archive")
				if err != nil {
					t.Fatal(err)
				}
				items = append(items, out.Items...)
				secrets = append(secrets, out.Secrets...)
				contents = append(contents, out.Contents...)
				resources[r.ID] = capabilities.ArchivedResource{Kind: r.Kind, ID: r.ID, Spec: r.Spec}
				if kind == kindMailbox && (len(out.Contents) != 1 || len(out.Steps) == 0) {
					t.Errorf("the mailbox's mail isn't exported: %+v", out)
				}
			}
		}
		if len(items) != 4 || len(secrets) != 1 || !strings.HasPrefix(secrets[0].Value, "{ARGON2ID}$argon2id$") {
			t.Fatalf("exported %+v with secrets %+v", items, secrets)
		}
		if len(contents) != 1 || contents[0].Path != "data/mail/example.com/jo.tar" {
			t.Fatalf("the mail is packed as %+v", contents)
		}

		// What the export says makes a manifest the archive's schema takes.
		manifest := capabilities.ArchiveManifest{
			Format: capabilities.ArchiveFormat, CreatedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
			Source:  capabilities.ArchiveSource{Product: capabilities.ProductRacksail, Version: "1.0.0"},
			Account: capabilities.ArchivedAccount{Slug: "acme", Name: "Acme"},
			Items:   items,
		}
		for _, r := range resources {
			manifest.Resources = append(manifest.Resources, r)
		}
		for _, c := range contents {
			c.SHA256, c.Size = strings.Repeat("0", 64), 10240
			manifest.Contents = append(manifest.Contents, c)
		}
		if err := manifest.Validate(); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := spec.ValidateJSON(spec.Archive, raw); err != nil {
			t.Fatal(err)
		}
		other := e.Account(t)
		plan, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{
			Scope: other, Items: items, Resources: resources, Secrets: secrets, IDs: map[string]store.ID{},
			Domains: map[string]string{"example.com": "example.net"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Changes) != 4 || len(plan.Skipped) != 0 {
			t.Fatalf("the import plans %+v, skipping %+v", plan.Changes, plan.Skipped)
		}
		e.MustApply(t, changeset.Request{Title: "Import", Changes: plan.Changes})
		mb, _, err := Mailbox.List(ctx, e.Store, store.Query{Scope: &other, Limit: 10})
		if err != nil || len(mb) != 1 || mb[0].Spec.Address != "jo@example.net" {
			t.Fatalf("imported %+v, %v", mb, err)
		}
		var f mailauth.Mailbox
		if err := json.Unmarshal(readFile(t, e.Env, mailauth.MailboxFile(mailauth.DataDir, "jo@example.net")), &f); err != nil {
			t.Fatal(err)
		}
		if ok, _ := mailauth.Verify(ctx, f.Hash, "correct horse battery staple"); !ok {
			t.Error("the imported mailbox doesn't take its old password")
		}
	})

	t.Run("delete mailbox", func(t *testing.T) {
		mb, _ := Mailbox.Get(ctx, e.Store, e.u.mailbox)
		var deletes []changeset.Change
		for _, kind := range []string{kindFilter, kindAutoresponder, kindAppPassword, kindImport} {
			page, _ := e.Store.List(ctx, store.Query{Kind: kind, Scope: &e.u.scope, Limit: 100})
			for _, r := range page.Items {
				deletes = append(deletes, changeset.Change{Op: changeset.OpDelete, Kind: kind, ID: r.ID})
			}
		}
		deletes = append(deletes, changeset.Change{Op: changeset.OpDelete, Kind: kindMailbox, ID: mb.ID})
		e.MustApply(t, changeset.Request{Title: "Delete jo", Changes: deletes})
		if _, ok, _ := readJSON[*simMailbox](ctx, e.Machine.Backend().Files, simMailboxFile("jo@example.com")); ok {
			t.Error("Cyrus still has the mailbox")
		}
		if _, err := e.Machine.Backend().Files.Stat(ctx, mailauth.MailboxFile(mailauth.DataDir, "jo@example.com")); err == nil {
			t.Error("the mail service still knows the mailbox")
		}
		if _, err := agent.UnitStatus.Call(ctx, e.Agent, agent.UnitStatusInput{Name: "cyrus-imapd.service"}, agent.CallOptions{}); err != nil {
			t.Error(err)
		}
	})
}

// Cyrus sends its mailboxes' mail through its own port on Postfix, signed
// in with a password only it and the mail service share; what the
// sendmail command sends names its user for Rspamd, which signs nothing
// but what may claim its domain.
func TestCyrusSendsSignedIn(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	imapd := string(readFile(t, e.Env, render.IMAPDConf))
	sieve, err := e.mod.secret(ctx, nil, secretSieve)
	if err != nil {
		t.Fatal(err)
	}
	jmap, err := e.mod.secret(ctx, nil, secretJMAP)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"smtp_backend: host", "smtp_host: " + render.CyrusSubmission,
		"smtp_auth_authname: " + mailauth.SieveSender, "smtp_auth_password: " + sieve,
		render.JMAPService + "_smtp_auth_authname: " + mailauth.JMAPSender, render.JMAPService + "_smtp_auth_password: " + jmap,
	} {
		if !strings.Contains(imapd, line+"\n") {
			t.Errorf("imapd.conf lacks %q", line)
		}
	}
	if info, err := e.Machine.Backend().Files.Stat(ctx, render.IMAPDConf); err != nil || info.Mode.Perm()&0o007 != 0 {
		t.Errorf("imapd.conf, which holds Cyrus's passwords, is %v (%v)", info.Mode, err)
	}
	var srv mailauth.Server
	if err := json.Unmarshal(readFile(t, e.Env, mailauth.ServerFile(mailauth.DataDir)), &srv); err != nil {
		t.Fatal(err)
	}
	for login, password := range map[mailauth.Login]string{srv.Cyrus.Sieve: sieve, srv.Cyrus.JMAP: jmap} {
		if ok, err := mailauth.Verify(ctx, login.Hash, password); err != nil || !ok {
			t.Errorf("%s's password doesn't match its hash: %v", login.Username, err)
		}
	}
	if srv.Cyrus.Sieve.Username != mailauth.SieveSender || srv.Cyrus.JMAP.Username != mailauth.JMAPSender {
		t.Errorf("Cyrus signs in as %+v", srv.Cyrus)
	}
	master := string(readFile(t, e.Env, render.PostfixDir+"/master.cf"))
	if !strings.Contains(master, render.CyrusSubmission+" inet") || !strings.Contains(master, "smtpd_sasl_path="+render.CyrusSASLName) {
		t.Errorf("master.cf has no port for Cyrus:\n%s", master)
	}
	if !strings.Contains(string(readFile(t, e.Env, render.SASLDir+"/"+render.CyrusSASLName+".conf")), mailauth.SocketPostfixCyrusSASL) {
		t.Error("the sign-ins on Cyrus's port aren't checked on Cyrus's socket")
	}
	if !strings.Contains(string(readFile(t, e.Env, render.LocalHeaderChecks)), "PREPEND "+render.UIDHeader) {
		t.Error("the sendmail command's mail doesn't name its user")
	}
	lua := string(readFile(t, e.Env, render.RspamdLocalLua))
	hostname := e.server(t).Status.Hostname
	for _, s := range []string{`local HOSTNAME = "` + hostname + `"`, `["racksail@` + hostname + `"] = true,`, `["reports@` + hostname + `"] = true,`, "function racksail_dkim_sign(task)"} {
		if !strings.Contains(lua, s) {
			t.Errorf("rspamd.local.lua lacks %s", s)
		}
	}
	if !strings.Contains(string(readFile(t, e.Env, render.RspamdLocal+"/dkim_signing.conf")), "sign_condition = ") {
		t.Error("Rspamd signs by its own rules")
	}
	e.RequireUnit(t, render.AuthSocketUnit(mailauth.SocketPostfixCyrusSASL), "active")
}

// Sites send through the mail service, whose sendmail socket every user
// reaches, and which alone signs in to Postfix's port for sites' mail,
// where nothing leaves without Rspamd's look at it.
func TestSitesSendThroughTheMailService(t *testing.T) {
	e := newMailEnv(t)
	master := string(readFile(t, e.Env, render.PostfixDir+"/master.cf"))
	for _, s := range []string{render.SitesSubmission + " inet", "smtpd_sasl_path=" + render.SitesSASLName, "smtpd_milters=" + render.SitesMilters} {
		if !strings.Contains(master, s) {
			t.Errorf("master.cf lacks %s:\n%s", s, master)
		}
	}
	if !strings.Contains(string(readFile(t, e.Env, render.SASLDir+"/"+render.SitesSASLName+".conf")), mailauth.SocketPostfixSitesSASL) {
		t.Error("the sign-ins on the port for sites aren't checked on its socket")
	}
	if !strings.Contains(string(readFile(t, e.Env, render.RspamdLocalLua)), `local SITES = "`+mailauth.SitesSender+`"`) {
		t.Error("Rspamd doesn't know the mail service's sign-in")
	}
	for socket, mode := range map[string]string{mailauth.SocketSendmail: "SocketMode=0666", mailauth.SocketPostfixSitesSASL: "SocketMode=0600"} {
		unit := render.AuthSocketUnit(socket)
		e.RequireUnit(t, unit, "active")
		if text := string(readFile(t, e.Env, "/etc/systemd/system/"+unit)); !strings.Contains(text, "\n"+mode+"\n") {
			t.Errorf("%s doesn't have %s:\n%s", unit, mode, text)
		}
	}
}

// Archives' paths can't have an @, so a mailbox's mail is under its domain,
// and what else its local part has that they can't is written out in hex,
// without two mailboxes ever sharing a file.
func TestArchiveMailNames(t *testing.T) {
	for address, want := range map[string]string{
		"jo@example.com":            "example.com/jo",
		"Jo.Smith@Example.COM":      "example.com/jo.smith",
		"x-y.z@mail.example.org":    "mail.example.org/x-y.z",
		"-x@example.com":            "example.com/_2dx",
		"a_b@example.com":           "example.com/a_5fb",
		"a+tag@example.com":         "example.com/a_2btag",
		"o'neil@example.com":        "example.com/o_27neil",
		"a_2b@example.com":          "example.com/a_5f2b",
		"a+@example.com":            "example.com/a_2b",
		"{}|~^=?!#$%&*@example.com": "example.com/_7b_7d_7c_7e_5e_3d_3f_21_23_24_25_26_2a",
		"info@cust001.example.com":  "cust001.example.com/info",
		"first.last@example.com":    "example.com/first.last",
		"first_last@example.com":    "example.com/first_5flast",
		"jo+lists@example.com":      "example.com/jo_2blists",
		"a-b@example.com":           "example.com/a-b",
	} {
		domain, local, err := archiveMailName(address)
		if err != nil || domain+"/"+local != want {
			t.Errorf("%s: %s/%s, %v", address, domain, local, err)
			continue
		}
		if err := capabilities.CleanArchivePath("data/mail/" + domain + "/" + local + ".tar"); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	// Addresses a lossier spelling would give the same name.
	seen := map[string]string{}
	for _, address := range []string{
		"a+b@example.com", "a_2bb@example.com", "a_b@example.com", "a__b@example.com", "a.b@example.com",
		"a-b@example.com", "_2d@example.com", "-@example.com", "_@example.com", "a+b@example.org", "a&b@example.com",
	} {
		domain, local, err := archiveMailName(address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		name := domain + "/" + local
		if other, ok := seen[name]; ok {
			t.Errorf("%s and %s both go by %s", other, address, name)
		}
		seen[name] = address
	}
	for _, bad := range []string{"", "jo", "jo@", "@example.com", "a/b@example.com", "jo/../x@example.com", "jo@exa mple.com"} {
		if _, _, err := archiveMailName(bad); err == nil {
			t.Errorf("%q has a name", bad)
		}
	}
}
