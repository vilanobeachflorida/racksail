package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// caller answers capability methods from a table, as an add-on would over
// its socket, recording what it was sent.
type caller struct {
	answers map[string]any
	sent    map[string]json.RawMessage
}

func (c *caller) Call(ctx context.Context, method string, in, out any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if c.sent == nil {
		c.sent = map[string]json.RawMessage{}
	}
	c.sent[method] = raw
	answer, ok := c.answers[method]
	if !ok {
		return errors.New("no such method: " + method)
	}
	if err, ok := answer.(error); ok {
		return err
	}
	raw, err = json.Marshal(answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func TestRemoteDNSProvider(t *testing.T) {
	ctx := context.Background()
	c := &caller{answers: map[string]any{
		MethodDNSZones:      DNSZoneList{Zones: []string{"example.com"}},
		MethodDNSRecords:    DNSRecordList{Records: []capabilities.DNSRecord{{Name: "example.com", Type: capabilities.DNSA, Value: "203.0.113.10"}}},
		MethodDNSSetRecords: struct{}{},
	}}
	p := RemoteDNSProvider(c)
	zones, err := p.Zones(ctx)
	if err != nil || len(zones) != 1 || zones[0] != "example.com" {
		t.Fatalf("Zones = %v, %v", zones, err)
	}
	recs, err := p.Records(ctx, "example.com")
	if err != nil || len(recs) != 1 {
		t.Fatalf("Records = %v, %v", recs, err)
	}
	if got := string(c.sent[MethodDNSRecords]); got != `{"zone":"example.com"}` {
		t.Errorf("records asked with %s", got)
	}
	set := DNSRecordSet{Name: "home.example.com", Type: capabilities.DNSA, TTL: 60, Values: []string{"198.51.100.7"}}
	if err := p.SetRecords(ctx, "example.com", set); err != nil {
		t.Fatal(err)
	}
	var sent DNSSetRecords
	if err := json.Unmarshal(c.sent[MethodDNSSetRecords], &sent); err != nil || sent.Zone != "example.com" || sent.Set.Values[0] != "198.51.100.7" {
		t.Errorf("set-records sent %s", c.sent[MethodDNSSetRecords])
	}

	// What isn't valid never reaches the add-on, and what it answers that
	// isn't valid never reaches the DNS module.
	delete(c.sent, MethodDNSSetRecords)
	if err := p.SetRecords(ctx, "example.com", DNSRecordSet{Name: "Home.example.com", Type: capabilities.DNSA, Values: []string{"x"}}); err == nil {
		t.Error("a bad name was sent")
	}
	if err := p.SetRecords(ctx, "example.com", DNSRecordSet{Name: "home.example.com", Type: "SPF"}); err == nil {
		t.Error("an unknown type was sent")
	}
	if _, ok := c.sent[MethodDNSSetRecords]; ok {
		t.Error("a refused record set reached the add-on")
	}
	c.answers[MethodDNSRecords] = DNSRecordList{Records: []capabilities.DNSRecord{{Name: "example.com.", Type: capabilities.DNSA, Value: "x"}}}
	if _, err := p.Records(ctx, "example.com"); err == nil || !strings.Contains(err.Error(), "isn't valid") {
		t.Errorf("a bad record from the add-on: %v", err)
	}
	c.answers[MethodDNSZones] = errors.New("the provider is down")
	if _, err := p.Zones(ctx); err == nil {
		t.Error("an add-on's error was lost")
	}
}

func TestRemoteImporter(t *testing.T) {
	ctx := context.Background()
	site := capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: "site:example.com", Title: "example.com",
		Site: &capabilities.SiteItem{Domain: "example.com", Runtime: "php", RuntimeVersion: "8.2", Root: "public_html"}}
	inv := ImportInventory{Source: "CWP 0.9.8 on old.example.com", Accounts: []capabilities.ArchiveManifest{{
		Format: capabilities.ArchiveFormat, Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{site},
	}}}
	transfer := ImportTransfer{
		Item: "site:example.com", Data: "files", Method: TransferRsync, Path: "/home/acme/public_html",
		SSH: &SSHEndpoint{Host: "old.example.com", User: "root", HostKey: "SHA256:abc", Key: "mig_01/key"},
	}
	c := &caller{answers: map[string]any{
		MethodImportScan:      inv,
		MethodImportTransfers: ImportTransferList{Transfers: []ImportTransfer{transfer}},
	}}
	imp := RemoteImporter(c)
	got, err := imp.Scan(ctx)
	if err != nil || len(got.Accounts) != 1 || got.Accounts[0].Items[0].Site.RuntimeVersion != "8.2" {
		t.Fatalf("Scan = %+v, %v", got, err)
	}
	transfers, err := imp.Transfers(ctx, []capabilities.ArchiveItem{site})
	if err != nil || len(transfers) != 1 || transfers[0].SSH.HostKey != "SHA256:abc" {
		t.Fatalf("Transfers = %+v, %v", transfers, err)
	}
	var sent ImportItems
	if err := json.Unmarshal(c.sent[MethodImportTransfers], &sent); err != nil || len(sent.Items) != 1 || sent.Items[0].Key != site.Key {
		t.Errorf("transfers asked with %s", c.sent[MethodImportTransfers])
	}

	// An inventory with two items of one key, or a transfer without a host
	// key, isn't taken.
	dup := inv
	dup.Accounts = []capabilities.ArchiveManifest{{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{site, site}}}
	c.answers[MethodImportScan] = dup
	if _, err := imp.Scan(ctx); err == nil || !strings.Contains(err.Error(), "two items") {
		t.Errorf("a duplicated key: %v", err)
	}
	bad := transfer
	bad.SSH = &SSHEndpoint{Host: "old.example.com", User: "root", Key: "mig_01/key"}
	c.answers[MethodImportTransfers] = ImportTransferList{Transfers: []ImportTransfer{bad}}
	if _, err := imp.Transfers(ctx, []capabilities.ArchiveItem{site}); err == nil || !strings.Contains(err.Error(), "host key") {
		t.Errorf("a transfer without a host key: %v", err)
	}
}

func TestImportTransferValidate(t *testing.T) {
	ssh := &SSHEndpoint{Host: "old.example.com", User: "root", HostKey: "SHA256:abc", Password: "mig_01/password"}
	good := []ImportTransfer{
		{Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a/public_html"},
		{Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh, Command: []string{"/usr/bin/mysqldump", "--single-transaction", "a"}},
		{Item: "mailbox:jo@a.example", Data: "maildir", Method: TransferIMAP, IMAP: &IMAPEndpoint{Host: "mail.a.example", Username: "jo@a.example", Password: "mig_01/jo"}},
		{Item: "site:a", Data: "files", Method: TransferArchive, Path: "homedir/public_html"},
	}
	for _, tr := range good {
		if err := tr.Validate(); err != nil {
			t.Errorf("%s: %v", tr.Method, err)
		}
	}
	bad := []ImportTransfer{
		{Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a"},
		{Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "home/a"},
		{Item: "site:a", Data: "files", Method: TransferRsync, SSH: &SSHEndpoint{Host: "h", User: "u", HostKey: "k"}, Path: "/home/a"},
		{Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh, Command: []string{"mysqldump"}},
		{Item: "mailbox:a", Data: "maildir", Method: TransferIMAP, IMAP: &IMAPEndpoint{Host: "h", Username: "u"}},
		{Item: "site:a", Data: "files", Method: TransferArchive, Path: "../etc/passwd"},
		{Item: "site:a", Data: "files", Method: TransferArchive, Path: "/etc/passwd"},
		{Item: "site:a", Data: "files", Method: "ftp", Path: "/home/a"},
	}
	for _, tr := range bad {
		if err := tr.Validate(); err == nil {
			t.Errorf("%+v passed", tr)
		}
	}
}
