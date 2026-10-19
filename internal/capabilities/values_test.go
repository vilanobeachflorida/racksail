package capabilities

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestDNSRecordValidate(t *testing.T) {
	good := []DNSRecord{
		{Name: "example.com", Type: DNSA, Value: "203.0.113.10"},
		{Name: "*.example.com", Type: DNSCNAME, Value: "example.com"},
		{Name: "_dmarc.example.com", Type: DNSTXT, Value: "v=DMARC1; p=none"},
		{Name: "_imaps._tcp.example.com", Type: DNSSRV, Value: "0 1 993 mail.example.com"},
		{Name: "10.113.0.203.in-addr.arpa", Type: DNSPTR, Value: "mail.example.com"},
	}
	for _, r := range good {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := []DNSRecord{
		{Name: "example.com.", Type: DNSA, Value: "203.0.113.10"},
		{Name: "Example.com", Type: DNSA, Value: "203.0.113.10"},
		{Name: "localhost", Type: DNSA, Value: "127.0.0.1"},
		{Name: "example.com", Type: "SPF", Value: "v=spf1 -all"},
		{Name: "example.com", Type: DNSTXT, Value: " "},
		{Name: "example.com", Type: DNSTXT, Value: "two\nlines"},
		{Name: strings.Repeat("a", 250) + ".com", Type: DNSA, Value: "203.0.113.10"},
	}
	for _, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%+v passed", r)
		}
	}
}

func TestCleanRelativePath(t *testing.T) {
	for in, want := range map[string]string{
		"": "", ".": "", "./": "", "sites": "sites", "sites/example.com/": "sites/example.com",
		"a/../b": "b", "a//b": "a/b", "a/./b": "a/b",
	} {
		got, err := CleanRelativePath(in)
		if err != nil || got != want {
			t.Errorf("CleanRelativePath(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"/etc/passwd", "..", "../other", "a/../../b", "a/\x00"} {
		_, err := CleanRelativePath(in)
		if !errors.Is(err, fs.ErrPermission) || !errors.Is(err, ErrLeavesDirectory) {
			t.Errorf("CleanRelativePath(%q) = %v, want a permission error", in, err)
		}
	}
}

func TestMeterAndSampleValidate(t *testing.T) {
	if err := (UsageMeter{Name: "web.sites", Title: "Sites", Unit: UsageCount, Kind: "web.site"}).Validate(); err != nil {
		t.Error(err)
	}
	for _, m := range []UsageMeter{
		{Name: "sites", Title: "Sites", Unit: UsageCount},
		{Name: "web.sites", Unit: UsageCount},
		{Name: "web.sites", Title: "Sites", Unit: "sites"},
		{Name: "mail.storage", Title: "Mail storage", Unit: UsageBytes, Kind: "mail.mailbox"},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("%+v passed", m)
		}
	}
	if err := (MetricSample{Name: "racksail_mail_queue_messages", Labels: map[string]string{"queue": "deferred"}}).Validate(); err != nil {
		t.Error(err)
	}
	for _, s := range []MetricSample{{Name: "mail_queue"}, {Name: "racksail_Mail"}, {Name: "racksail_mail", Labels: map[string]string{"Queue": "x"}}} {
		if err := s.Validate(); err == nil {
			t.Errorf("%+v passed", s)
		}
	}
}

func TestReachedAddress(t *testing.T) {
	private := NetworkAddress{IP: netip.MustParseAddr("10.0.0.5"), Public: netip.MustParseAddr("203.0.113.10")}
	if got := private.Reached(); got != private.Public {
		t.Errorf("a NAT address is reached at %s", got)
	}
	public := NetworkAddress{IP: netip.MustParseAddr("203.0.113.11")}
	if got := public.Reached(); got != public.IP {
		t.Errorf("a public address is reached at %s", got)
	}
}

func TestOwner(t *testing.T) {
	site := &store.Resource{Meta: store.Meta{ID: store.NewID("site"), Kind: "web.site", Scope: store.AccountScope(store.NewID("acct"))}}
	o := OwnerOf(site)
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	labels := o.Labels(map[string]string{"racksail.com/role": "mx"})
	if labels[OwnerLabel] != string(site.ID) || labels["racksail.com/role"] != "mx" {
		t.Errorf("labels = %v", labels)
	}
	if err := store.ValidateLabels(labels); err != nil {
		t.Errorf("the owner's labels aren't valid labels: %v", err)
	}
	for _, bad := range []Owner{{Kind: "web.site", Scope: site.Scope}, {ID: site.ID, Scope: site.Scope}, {ID: site.ID, Kind: "web.site"}} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}

func TestContribute(t *testing.T) {
	scope := store.AccountScope(store.NewID("acct"))
	record := store.NewID("rec")
	cs := &changeset.ChangeSet{Changes: []changeset.ResourceChange{{Op: changeset.OpCreate, Kind: "web.site", ID: store.NewID("site")}}}
	err := Contribute(cs, []changeset.Change{
		{Op: changeset.OpCreate, Kind: "dns.record", ID: record, Scope: scope, Spec: json.RawMessage(`{"name":"example.com"}`), Labels: map[string]string{OwnerLabel: "site_x"}},
		{Op: changeset.OpDelete, Kind: "dns.record", ID: store.NewID("rec")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs.Changes) != 3 {
		t.Fatalf("changes = %+v", cs.Changes)
	}
	added := cs.Changes[1]
	if added.Op != changeset.OpCreate || added.ID != record || added.Scope != scope || string(added.After) != `{"name":"example.com"}` || added.Labels[OwnerLabel] != "site_x" {
		t.Errorf("added = %+v", added)
	}
	for name, bad := range map[string]changeset.Change{
		"an action":      {Op: changeset.OpAction, Kind: "dns.record", ID: record, Action: "check"},
		"secret values":  {Op: changeset.OpUpdate, Kind: "databases.user", ID: record, Secrets: map[string]string{"password": "x"}},
		"no resource ID": {Op: changeset.OpUpdate, Kind: "dns.record"},
	} {
		before := slices.Clone(cs.Changes)
		if err := Contribute(cs, []changeset.Change{{Op: changeset.OpCreate, Kind: "dns.record"}, bad}); err == nil {
			t.Errorf("%s was contributed", name)
		}
		if len(cs.Changes) != len(before) {
			t.Errorf("a refused contribution of %s added %d changes", name, len(cs.Changes)-len(before))
		}
	}
}
