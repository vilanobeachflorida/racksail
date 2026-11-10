package migration

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

func TestValidate(t *testing.T) {
	ok := MigrationSpec{Name: "Old", Source: "cwp", Settings: source.Settings{SSH: &source.SSHSettings{Host: "old.example.net", User: "root"}}}
	check := func(spec MigrationSpec) []string {
		err := validateMigration(context.Background(), &store.Object[MigrationSpec, MigrationStatus]{Spec: spec}, nil)
		if err == nil {
			return nil
		}
		var out []string
		for _, f := range i18n.From(err).Fields {
			out = append(out, f.Path)
		}
		return out
	}
	if got := check(ok); got != nil {
		t.Fatalf("a valid migration was refused: %v", got)
	}
	cases := map[string]func(*MigrationSpec){
		"spec.name":                 func(s *MigrationSpec) { s.Name = " " },
		"spec.source":               func(s *MigrationSpec) { s.Source = "No Such" },
		"spec.settings.ssh.host":    func(s *MigrationSpec) { s.Settings.SSH = &source.SSHSettings{Host: "a b"} },
		"spec.settings.ssh.hostKey": func(s *MigrationSpec) { s.Settings.SSH.HostKey = "MD5:aa" },
		"spec.mapping": func(s *MigrationSpec) {
			s.Mapping = &source.Mapping{Sites: []source.SiteMapping{{Path: "/var/www/a", Domain: "a.example"}}}
		},
		"spec.selection.accounts[1].slug": func(s *MigrationSpec) {
			s.Selection.Accounts = []AccountChoice{{Source: "a", Slug: "same"}, {Source: "b", Slug: "same"}}
		},
		"spec.selection.domains": func(s *MigrationSpec) { s.Selection.Domains = map[string]string{"example.com": "not a domain"} },
	}
	for want, change := range cases {
		spec := ok
		ssh := *ok.Settings.SSH
		spec.Settings.SSH = &ssh
		change(&spec)
		got := check(spec)
		if !strings.Contains(strings.Join(got, " "), want) {
			t.Errorf("%s: fields %v", want, got)
		}
	}
	generic := MigrationSpec{Name: "Any", Source: "ssh", Settings: ok.Settings, Mapping: &source.Mapping{
		Sites:     []source.SiteMapping{{Path: "relative", Domain: "example.org", Root: "../up", User: "-oProxyCommand=x"}},
		Databases: []source.DatabaseMapping{{Engine: "mariadb", Name: "shop"}, {Engine: "mariadb", Name: "shop"}},
		Mailboxes: []source.MailboxMapping{{Address: "not an address"}},
	}}
	got := strings.Join(check(generic), " ")
	for _, want := range []string{"spec.mapping.sites[0].path", "spec.mapping.sites[0].root", "spec.mapping.sites[0].user", "spec.mapping.databases[1].name", "spec.mapping.mailboxes[0].address"} {
		if !strings.Contains(got, want) {
			t.Errorf("the mapping's %s wasn't refused: %s", want, got)
		}
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"Old_User": "olduser", "42web": "web", "ab": "ab0", "averyveryverylongname": "averyveryverylon", "---": ""} {
		if got := slugFor(in); got != want {
			t.Errorf("slugFor(%q) = %q, want %q", in, got, want)
		}
	}
	if a, b := safeName("site:example.com"), safeName("site_example.com"); a == b || strings.ContainsAny(a, ":/") {
		t.Errorf("safe names %q and %q", a, b)
	}
	if safeName(".hidden")[0] == '.' || safeName("..") == ".." {
		t.Error("a safe name starts with a dot")
	}
	id := store.ID("mig_01h455vb4pex5vsknk084sn02q")
	addr := netip.MustParseAddr("203.0.113.9")
	for _, c := range []struct {
		name, fqdn string
		addr       netip.Addr
		want       string
	}{
		{"www.Example.com", "server.example.net", addr, "www-example-com-084sn02q.server.example.net"},
		{"www.Example.com", "server.example.net.", netip.Addr{}, "www-example-com-084sn02q.server.example.net"},
		{"example.com", "racksail", addr, "example-com-084sn02q.203-0-113-9.sslip.io"},
		{"example.com", "box.local", netip.MustParseAddr("2001:db8::9"), "example-com-084sn02q.2001-db8--9.sslip.io"},
		{"example.com", "racksail", netip.Addr{}, "example-com-084sn02q.localhost"},
	} {
		if got := previewHost(c.name, id, c.fqdn, c.addr); got != c.want {
			t.Errorf("previewHost(%q, %q, %s) = %q, want %q", c.name, c.fqdn, c.addr, got, c.want)
		}
	}
	long := previewHost(strings.Repeat("a", 70)+".example.com", id, "racksail", netip.Addr{})
	if label := strings.Split(long, ".")[0]; len(label) > 63 || !strings.HasSuffix(label, "-084sn02q") || !strings.HasSuffix(long, ".localhost") {
		t.Errorf("long preview host = %q", long)
	}
	p, dir := dataPath(id, "acme", "site:example.com", capabilities.ItemData{Name: "files", Format: capabilities.FormatTar})
	if !dir || !strings.HasPrefix(p, "/srv/racksail/migration/"+string(id)+"/acme/") {
		t.Errorf("data path = %q %v", p, dir)
	}
	if p, dir := dataPath(id, "", "database:x", capabilities.ItemData{Name: "dump", Format: capabilities.FormatSQL}); dir || !strings.HasSuffix(p, "/dump.sql") || !strings.Contains(p, "/_server/") {
		t.Errorf("dump path = %q %v", p, dir)
	}
}

// A reconcile's status keeps what jobs wrote while it ran, takes the
// reconcile's own fields, the plan and the previews, and has the migration
// reconciled again when jobs wrote anything since its Apply read it.
func TestMergeStatusKeepsWhatJobsWrote(t *testing.T) {
	ctx := context.Background()
	r := &reconciler{}
	obj := Migration.New(store.ServerScope(), MigrationSpec{Name: "Old CWP", Source: "cwp"})
	obj.Status = MigrationStatus{Stage: StageScanned}
	applied := obj.Status
	applied.Phase, applied.ObservedGeneration = store.PhaseReady, 1
	applied.Plan = &Plan{Plans: []string{"basic"}}
	applied.Previews = []PreviewLink{{Item: "site:example.com", Domain: "example.com", URL: "https://example-com.preview.test"}}
	raw, err := json.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}

	// A job moved the migration on while the reconcile ran.
	obj.Status.Stage, obj.Status.Job, obj.Status.Work = StageSynced, "job_01h455vb4pex5vsknk084sn02q", "sync"
	stored, err := Migration.Encode(obj)
	if err != nil {
		t.Fatal(err)
	}
	out, again, err := r.MergeStatus(ctx, stored, raw)
	if err != nil {
		t.Fatal(err)
	}
	var got MigrationStatus
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Stage != StageSynced || got.Job != "job_01h455vb4pex5vsknk084sn02q" || got.Work != "sync" {
		t.Errorf("what the job wrote was lost: %+v", got)
	}
	if got.Phase != store.PhaseReady || got.Plan == nil || len(got.Previews) != 1 || !again {
		t.Errorf("the reconcile's own fields: %+v, again %v", got, again)
	}

	// With nothing written since, the migration isn't reconciled again.
	if _, again, err := r.MergeStatus(ctx, stored, out); err != nil || again {
		t.Errorf("a merge with nothing new: again %v, %v", again, err)
	}
}
