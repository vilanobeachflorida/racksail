package migration

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/plesk"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// A migration from a Plesk server, from its scan to its import, on the
// simulated server, with the modules that import standing in.
func TestMigrationFromPlesk(t *testing.T) {
	ctx := context.Background()
	f := newFlowOf(t, "192.0.2.140", fixtures.Generic(), nil)
	sim, info, err := plesk.LoadSim(fixtures.Plesk())
	if err != nil {
		t.Fatal(err)
	}
	addr := netip.MustParseAddr("192.0.2.141")
	t.Cleanup(remote.SimulateSource(addr, sim))
	key, fp := remote.HostKeyFor(info.HostKeySeed)
	f.src = &remotetest.Source{Addr: addr, Sim: sim, Info: info, HostKey: key, Fingerprint: fp}

	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Old Plesk", Source: plesk.Name,
		Settings: source.Settings{SSH: &source.SSHSettings{Host: addr.String(), User: "root", HostKey: fp}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.ssh.password": info.Passwords["root"]},
	}}})

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if mig.Status.Stage != StageScanned || mig.Status.Inventory == nil || len(mig.Status.Inventory.Accounts) != 3 {
		t.Fatalf("after the scan: %+v", mig.Status)
	}
	// example.info, for mail alone, has no system user, and its account is
	// named after its customer.
	plan := mig.Status.Plan
	if plan == nil || plan.Blocked || len(plan.Accounts) != 3 || plan.Accounts[0].Slug != "examplecom" || plan.Accounts[1].Slug != "jdoe" {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.Accounts[0].Owner != "jane@example.org" || plan.Accounts[1].Owner != "jane@example.org" || plan.Accounts[2].Owner != "admin@example.net" {
		t.Errorf("the accounts' owners: %+v", plan.Accounts)
	}
	if rep, ok := mig.Status.Htaccess["site:example.com"]; !ok || rep.Apache {
		t.Errorf("example.com's .htaccess = %+v", rep)
	}

	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if mig.Status.Stage != StageSynced {
		t.Fatalf("after the copy: %s, transfers %+v", mig.Status.Stage, mig.Status.Transfers)
	}
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" {
			t.Errorf("%s %s: %s", tr.Item, tr.Data, tr.Error)
		}
		// Sites' files are read as their subscriptions' own users, and the
		// rest as root.
		want := ""
		if strings.HasPrefix(tr.Item, "site:") {
			want = tr.Account
		}
		if tr.ReadAs != want {
			t.Errorf("%s %s was read as %q", tr.Item, tr.Data, tr.ReadAs)
		}
	}
	site := stagedPath(t, mig, "site:example.com", "files")
	if !f.exists(t, site+"/index.php") || !f.exists(t, site+"/.htaccess") || !f.exists(t, site+"/wp-config.php") {
		t.Errorf("example.com's files weren't copied into %s", site)
	}
	for _, staged := range []string{stagedPath(t, mig, "database:wp_example", "dump"), stagedPath(t, mig, "database:analytics", "dump"),
		stagedPath(t, mig, "mailbox:info@example.com", "mail") + "/.Sent/cur", stagedPath(t, mig, "mailbox:news@example.info", "mail") + "/cur"} {
		if !f.exists(t, staged) {
			t.Errorf("%s wasn't copied", staged)
		}
	}
	secrets := f.m.sourceSecrets(ctx, id)
	hashOf := func(item string) string {
		i := slices.IndexFunc(secrets, func(s capabilities.ArchiveSecret) bool { return s.Item == item && s.Name == "passwordHash" })
		if i < 0 {
			return ""
		}
		return secrets[i].Value
	}
	if h := hashOf("mailbox:info@example.com"); !strings.HasPrefix(h, "{ARGON2ID}") {
		t.Errorf("info's hash = %q of %+v", h, secrets)
	}
	if h := hashOf("database_user:wp_user"); h != "*B7B772FFE48A3D94B394E0F00371FFCD9B67D5E6" {
		t.Errorf("wp_user's hash = %q", h)
	}
	if h := hashOf("database_user:pg_user"); !strings.HasPrefix(h, "SCRAM-SHA-256$4096:") {
		t.Errorf("pg_user's hash = %q", h)
	}

	f.importAll(t, id)
	mig = f.get(t, id)
	if mig.Status.Stage != StageImported || len(mig.Status.Imports) != 1 || mig.Status.Imports[0].State != "loaded" {
		t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
	}
	rec := mig.Status.Imports[0]
	if len(rec.Accounts) != 3 || rec.Resources["site:example.com"] == "" {
		t.Fatalf("the import made %+v", rec)
	}
	if !f.exists(t, site+".loaded") {
		t.Error("the load didn't put the site's files in place")
	}
	var mailReq *capabilities.ArchiveImport
	for _, req := range f.mail.imports() {
		if req.Scope.ID == rec.Accounts["examplecom"] {
			mailReq = &req
		}
	}
	if mailReq == nil {
		t.Fatal("the mail module wasn't asked to import example.com's mail")
	}
	if h, ok := mailReq.Secret("mailbox:info@example.com", "passwordHash"); !ok || !strings.HasPrefix(h, "{ARGON2ID}") {
		t.Errorf("info's mailbox came without its hash: %q", h)
	}
	// Nothing ran on the Plesk server but what reads.
	for _, argv := range sim.Ran() {
		if strings.Contains(strings.Join(argv, " "), "pvt_key") && !slices.Contains(argv, "-e") {
			t.Errorf("a certificate's key was read outside a query: %v", argv)
		}
		switch argv[0] {
		case "/usr/bin/tee", "/usr/bin/cp", "/usr/bin/mv", "/usr/bin/rm", "/usr/sbin/rndc":
			t.Errorf("the migration wrote on the Plesk server: %v", argv)
		}
	}
}
