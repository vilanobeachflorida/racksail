package mail

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// network stands in for the network module, with one shared address.
func network() modules.Module {
	return modulestest.StandIn("network",
		capabilities.Firewall.Provide(capabilitiestest.NewFirewall()),
		capabilities.Addresses.Provide(capabilitiestest.NewAddresses(capabilities.NetworkAddress{
			ID: store.NewID("addr"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared,
		})),
	)
}

// mailUse is what the lifecycle test and the flows set up: a domain with
// a mailbox, an alias, a filter, an automatic reply and an app password.
type mailUse struct {
	scope                          store.Scope
	domain, mailbox, filter, reply store.ID
}

func (u *mailUse) changes(t testing.TB, e *modulestest.Env) []changeset.Change {
	u.scope = e.Account(t)
	u.domain, u.mailbox = store.NewID(Domain.Info().Prefix), store.NewID(Mailbox.Info().Prefix)
	u.filter, u.reply = store.NewID(Filter.Info().Prefix), store.NewID(Autoresponder.Info().Prefix)
	return []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, ID: u.domain, Scope: u.scope, Spec: modulestest.JSON(t, DomainSpec{Name: "example.com"})},
		{Op: changeset.OpCreate, Kind: kindMailbox, ID: u.mailbox, Scope: u.scope, Spec: modulestest.JSON(t, MailboxSpec{Address: "jo@example.com", Name: "Jo", QuotaMB: 500}),
			Secrets: map[string]string{"password": "correct horse battery staple"}},
		{Op: changeset.OpCreate, Kind: kindAlias, Scope: u.scope, Spec: modulestest.JSON(t, AliasSpec{Address: "sales@example.com", Destinations: []string{"jo@example.com", "sam@example.org"}})},
		{Op: changeset.OpCreate, Kind: kindFilter, ID: u.filter, Scope: u.scope, Spec: modulestest.JSON(t, FilterSpec{Mailbox: u.mailbox, Name: "Newsletters",
			Rules: []FilterRule{{Field: "from", Match: "contains", Value: "news@", Action: "move", Target: "Newsletters"}}})},
		{Op: changeset.OpCreate, Kind: kindAutoresponder, ID: u.reply, Scope: u.scope, Spec: modulestest.JSON(t, AutoresponderSpec{Mailbox: u.mailbox, Subject: "Away", Body: "Back on Monday."})},
		{Op: changeset.OpCreate, Kind: kindAppPassword, Scope: u.scope, Spec: modulestest.JSON(t, AppPasswordSpec{Mailbox: u.mailbox, Name: "Phone"}),
			Secrets: map[string]string{"password": "phone app password 1"}},
	}
}

func readFile(t testing.TB, e *modulestest.Env, name string) []byte {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), name, 0)
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return data
}

func TestLifecycle(t *testing.T) {
	u := &mailUse{}
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change { return u.changes(t, e) },
		Check: func(t *testing.T, e *modulestest.Env) {
			for _, unit := range []string{"postfix.service", "rspamd.service", render.ValkeyService, "cyrus-imapd.service", render.AuthService} {
				e.RequireUnit(t, unit, "active")
			}
			// Debian's own Valkey, which its package starts, isn't Rspamd's.
			e.RequireUnit(t, "valkey-server.service", "inactive")
			redis := string(readFile(t, e, render.RspamdLocal+"/"+render.RspamdSecretFile))
			if !strings.Contains(redis, render.ValkeySocket) || !strings.Contains(redis, "password = ") {
				t.Errorf("Rspamd doesn't sign in to its own Valkey:\n%s", redis)
			}
			var mb mailauth.Mailbox
			if err := json.Unmarshal(readFile(t, e, mailauth.MailboxFile(mailauth.DataDir, "jo@example.com")), &mb); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(mb.Hash, "$argon2id$") || mb.Account != string(u.scope.ID) {
				t.Errorf("the mailbox's file is %+v", mb)
			}
			if !strings.Contains(string(readFile(t, e, render.PostfixDir+"/main.cf")), "myhostname") {
				t.Error("main.cf has no hostname")
			}
		},
	}, standIns(capabilitiestest.NewDNS("example.com"))...)
}

// standIns are the modules mail requires and uses, with the DNS serving
// the zones of dns.
func standIns(dns *capabilitiestest.DNS) []modules.Module {
	return []modules.Module{network(), modulestest.StandIn("dns", capabilities.DNS.Provide(dns)), modulestest.StandIn("web")}
}
