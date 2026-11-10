package mail

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// refusedField reports whether err refused a change for a field.
func refusedField(err error, path string) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		var e *i18n.Error
		if errors.As(err, &e) && slices.ContainsFunc(e.Fields, func(f i18n.FieldError) bool { return f.Path == path }) {
			return true
		}
	}
	return false
}

// owner is a customer who owns an account and nothing else.
func owner(scope store.Scope) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
}

func domainChange(t *testing.T, scope store.Scope, name string) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: kindDomain, ID: store.NewID(Domain.Info().Prefix), Scope: scope,
		Spec: modulestest.JSON(t, DomainSpec{Name: name})}
}

// An admin's first domain brings the server's settings in the same
// change set, so its preview shows them.
func TestAdminsFirstDomain(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{}, append(standIns(capabilitiestest.NewDNS("example.com")), New())...)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	cs := e.MustApply(t, changeset.Request{Title: "Add example.com", Changes: []changeset.Change{domainChange(t, e.Account(t), "example.com")}})
	if !slices.ContainsFunc(cs.Changes, func(c changeset.ResourceChange) bool { return c.Kind == kindServer && c.Op == changeset.OpCreate }) {
		t.Errorf("the change set doesn't add the server's settings: %+v", cs.Changes)
	}
}

// A customer adds the server's first mail domain, which can't add the
// server's settings itself: the module adds them once the domain is in.
func TestCustomersFirstDomain(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com", "example.co", "example.co.uk")
	e := modulestest.New(t, modulestest.Options{}, append(standIns(dns), New())...)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	ctx := context.Background()
	acme, beta := e.Account(t), e.Account(t)

	first := domainChange(t, acme, "example.co")
	e.MustApply(t, changeset.Request{Title: "Add example.co", Actor: owner(acme), Changes: []changeset.Change{first}})
	deadline := time.Now().Add(10 * time.Second)
	var srv *store.Object[ServerSpec, ServerStatus]
	for srv == nil && time.Now().Before(deadline) {
		srv, _ = serverOf(ctx, e.Store)
		if srv == nil {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if srv == nil {
		t.Fatal("the mail server's settings weren't added after the customer's first domain")
	}
	e.Settle(t)
	if len(dns.Owned(first.ID)) == 0 {
		t.Error("the customer's domain has no records")
	}

	// The mail hostname is the server's; the panel's addresses at it are
	// nobody else's.
	srv, err := Server.Get(ctx, e.Store, srv.ID)
	if err != nil || srv.Status.Hostname == "" {
		t.Fatalf("the mail server has no hostname: %+v, %v", srv, err)
	}
	hostname := srv.Status.Hostname
	if _, err := e.Submit(t, changeset.Request{Title: "Claim the hostname", Actor: owner(beta), Changes: []changeset.Change{domainChange(t, beta, hostname)}}); !refusedField(err, "spec.name") {
		t.Errorf("a customer added %s, the mail hostname: %v", hostname, err)
	}
	// An admin may give it to an account of their own, whose mail is then
	// the hostname's, apart from the panel's own addresses.
	ops := e.Account(t)
	given := domainChange(t, ops, hostname)
	e.MustApply(t, changeset.Request{Title: "Take mail for the hostname", Changes: []changeset.Change{given}})
	// The account's owners then change the domain's settings as their
	// own, though they couldn't have added it.
	held, err := Domain.Get(ctx, e.Store, given.ID)
	if err != nil {
		t.Fatal(err)
	}
	limited := held.Spec
	limited.SendPerHour = 120
	cs, err := e.Submit(t, changeset.Request{Title: "Limit the hostname's mail", Actor: owner(ops), Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: kindDomain, ID: given.ID, Spec: modulestest.JSON(t, limited),
	}}})
	switch {
	case err != nil:
		t.Errorf("the owner couldn't change the domain an admin gave the account: %v %+v", err, i18n.From(err).Fields)
	case cs.State != changeset.StateApplied:
		t.Errorf("the owner's change of the domain an admin gave the account ended %s: %s", cs.State, cs.Error)
	}
	for _, address := range []string{"racksail@" + hostname, "reports@" + hostname} {
		_, err := e.Submit(t, changeset.Request{Title: "Claim " + address, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: kindAlias, Scope: ops, Spec: modulestest.JSON(t, AliasSpec{Address: address, Destinations: []string{"jo@example.org"}}),
		}}})
		if !refusedField(err, "spec.address") {
			t.Errorf("%s became an alias: %v", address, err)
		}
	}

	// A customer copies mail from servers on the internet alone.
	box := store.NewID(Mailbox.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add jo", Actor: owner(acme), Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: kindMailbox, ID: box, Scope: acme, Spec: modulestest.JSON(t, MailboxSpec{Address: "jo@example.co"}),
		Secrets: map[string]string{"password": "correct horse battery staple"},
	}}})
	for path, src := range map[string]IMAPSourceSettings{
		"spec.imap.host":           {Host: "10.0.0.5", Username: "jo"},
		"spec.imap.privateNetwork": {Host: "mail.lan.example", Username: "jo", PrivateNetwork: true},
	} {
		_, err := e.Submit(t, changeset.Request{Title: "Copy from " + src.Host, Actor: owner(acme), Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: kindImport, Scope: acme, Spec: modulestest.JSON(t, ImportSpec{Mailbox: box, Source: "imap", IMAP: src}),
		}}})
		if !refusedField(err, path) {
			t.Errorf("a customer copied from %s: %v", src.Host, err)
		}
	}

	// Keeping example.co's keys leaves example.co.uk's, another
	// account's, alone.
	second := domainChange(t, beta, "example.co.uk")
	e.MustApply(t, changeset.Request{Title: "Add example.co.uk", Actor: owner(beta), Changes: []changeset.Change{second}})
	uk := render.DKIMKeyPath("example.co.uk", defaultSelector)
	if _, err := e.Machine.Backend().Files.Stat(ctx, uk); err != nil {
		t.Fatalf("example.co.uk has no key: %v", err)
	}
	d, err := Domain.Get(ctx, e.Store, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	spec := d.Spec
	spec.CatchAll = "jo@example.co"
	e.MustApply(t, changeset.Request{Title: "Catch example.co's mail", Actor: owner(acme), Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: kindDomain, ID: d.ID, Spec: modulestest.JSON(t, spec),
	}}})
	e.MustApply(t, changeset.Request{Title: "Remove example.co", Actor: owner(acme), Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: kindMailbox, ID: box}, {Op: changeset.OpDelete, Kind: kindDomain, ID: d.ID},
	}})
	if _, err := e.Machine.Backend().Files.Stat(ctx, uk); err != nil {
		t.Errorf("changing and removing example.co took example.co.uk's key: %v", err)
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, render.DKIMKeyPath("example.co", defaultSelector)); err == nil {
		t.Error("example.co's key stayed")
	}
}

// Rspamd knows every account's Linux user, whether or not the account has
// mail domains, so mail its sites send is tagged and checked.
func TestAccountUIDs(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	plain := e.Account(t)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.UpdateStatus(ctx, plain.ID, modulestest.JSON(t, map[string]any{"uid": 20042}))
	}); err != nil {
		t.Fatal(err)
	}
	res, err := e.Store.Get(ctx, plain.ID)
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Slug string `json:"slug"`
	}
	_ = json.Unmarshal(res.Spec, &spec)
	// The server's periodic reconcile writes the map for accounts made
	// since the last change to mail.
	e.MustApply(t, changeset.Request{Title: "Touch the mail server", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: kindServer, ID: e.server(t).ID, Spec: modulestest.JSON(t, ServerSpec{ReportDays: 90}),
	}}})
	uids := string(readFile(t, e.Env, render.AccountUIDs))
	if !strings.Contains(uids, "20042 "+spec.Slug+"\n") {
		t.Errorf("the map of accounts' users is\n%s", uids)
	}
}
