package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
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

	// Zones are zones' names, records come from the zone asked about, and
	// nothing goes out about a name outside the zone it is set in.
	for name, zones := range map[string][]string{
		"a zone with a final dot": {"example.com."},
		"a wildcard zone":         {"*.example.com"},
		"a zone in capitals":      {"Example.com"},
		"a zone twice":            {"example.com", "example.com"},
		"an empty zone":           {""},
	} {
		c.answers[MethodDNSZones] = DNSZoneList{Zones: zones}
		if _, err := p.Zones(ctx); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	for name, rec := range map[string]capabilities.DNSRecord{
		"a record of another zone":  {Name: "example.net", Type: capabilities.DNSA, Value: "203.0.113.10"},
		"a record of a longer name": {Name: "badexample.com", Type: capabilities.DNSA, Value: "203.0.113.10"},
		"a record kept for a site":  {Name: "example.com", Type: capabilities.DNSA, Value: "203.0.113.10", Owner: store.NewID("site")},
	} {
		c.answers[MethodDNSRecords] = DNSRecordList{Records: []capabilities.DNSRecord{rec}}
		if _, err := p.Records(ctx, "example.com"); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	c.answers[MethodDNSRecords] = DNSRecordList{Records: []capabilities.DNSRecord{{Name: "*.shop.example.com", Type: capabilities.DNSCNAME, Value: "example.com"}}}
	if _, err := p.Records(ctx, "example.com"); err != nil {
		t.Errorf("a wildcard in the zone: %v", err)
	}
	delete(c.sent, MethodDNSRecords)
	if _, err := p.Records(ctx, "example.com."); err == nil {
		t.Error("records of a name that isn't a zone's were asked for")
	}
	if _, ok := c.sent[MethodDNSRecords]; ok {
		t.Error("a refused zone reached the add-on")
	}
	if err := p.SetRecords(ctx, "example.com", DNSRecordSet{Name: "home.example.net", Type: capabilities.DNSA, Values: []string{"198.51.100.7"}}); err == nil {
		t.Error("a name outside the zone was set")
	}
	if err := p.SetRecords(ctx, "*.example.com", set); err == nil {
		t.Error("records were set in a wildcard zone")
	}
	if _, ok := c.sent[MethodDNSSetRecords]; ok {
		t.Error("a refused record set reached the add-on")
	}
}

// testHostKey is the SHA256 fingerprint of a host key, as ssh-keygen -l
// prints it.
const testHostKey = "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"

func TestRemoteImporter(t *testing.T) {
	ctx := context.Background()
	mig := store.NewID("mig")
	scope := ImportScope{Migration: mig, Settings: json.RawMessage(`{"host":"old.example.com","ssh":{"key":"` + string(mig) + `/ssh.key.chg_1"},"other":"acct_01jq0000000000000000000001/password"}`)}
	site := capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: "site:example.com", Title: "example.com",
		Site: &capabilities.SiteItem{Domain: "example.com", Runtime: "php", RuntimeVersion: "8.2", Root: "public_html"},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}}
	inv := ImportInventory{Source: capabilities.ArchiveSource{Product: "cwp", Version: "0.9.8", Hostname: "old.example.com"}, Accounts: []ImportAccount{{
		Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{site},
	}}}
	transfer := ImportTransfer{
		Item: "site:example.com", Data: "files", Method: TransferRsync, Path: "/home/acme/public_html",
		SSH: &SSHEndpoint{Host: "old.example.com", User: "root", HostKey: testHostKey, Key: "ssh.key"},
	}
	// The source's plans and pools are its own; accounts are on its plans.
	starter := capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: "plan:starter", Title: "Starter", Plan: &capabilities.PlanItem{Name: "Starter"}}
	unraid := capabilities.ArchiveSource{Product: "unraid", Version: "7.1.4"}
	array := capabilities.ArchiveItem{Type: capabilities.ItemPool, Key: "pool:array", Title: "array", Pool: &capabilities.PoolItem{Name: "array", Type: "parity",
		Disks: []capabilities.PoolDisk{
			{Slot: "parity", Role: "parity", Serial: "WD-P1", SizeBytes: 8 << 40},
			{Slot: "disk1", Role: "data", Serial: "WD-D1", SizeBytes: 8 << 40, FileSystem: "xfs"},
		}}}
	media := capabilities.ArchiveItem{Type: capabilities.ItemShare, Key: "share:media", Title: "media", Share: &capabilities.ShareItem{Name: "media", Protocols: []string{"smb"}},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}}
	for name, good := range map[string]ImportInventory{
		"a panel's plans": {Source: inv.Source, Items: []capabilities.ArchiveItem{starter}, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme", Plan: "plan:starter"}, Items: []capabilities.ArchiveItem{site}},
		}},
		"a home server's pools and shares": {Source: unraid, Items: []capabilities.ArchiveItem{array, media}},
	} {
		if err := good.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := &caller{answers: map[string]any{
		MethodImportScan:      inv,
		MethodImportTransfers: ImportTransferList{Transfers: []ImportTransfer{transfer}},
	}}
	imp := RemoteImporter(c, scope)
	got, err := imp.Scan(ctx)
	if err != nil || len(got.Accounts) != 1 || got.Accounts[0].Items[0].Site.RuntimeVersion != "8.2" {
		t.Fatalf("Scan = %+v, %v", got, err)
	}
	transfers, err := imp.Transfers(ctx, []capabilities.ArchiveItem{site})
	if err != nil || len(transfers) != 1 || transfers[0].SSH.HostKey != testHostKey {
		t.Fatalf("Transfers = %+v, %v", transfers, err)
	}
	if ref, err := scope.Ref(transfers[0].SSH.Key); err != nil || ref != secrets.NewRef(mig, "ssh.key.chg_1") {
		t.Errorf("the key resolves to %q, %v", ref, err)
	}
	var sent ImportItems
	if err := json.Unmarshal(c.sent[MethodImportTransfers], &sent); err != nil || len(sent.Items) != 1 || sent.Items[0].Key != site.Key {
		t.Errorf("transfers asked with %s", c.sent[MethodImportTransfers])
	}

	for name, answer := range map[string]any{
		"two items of one key": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{site, site}}}},
		"one key in two accounts": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{site}},
			{Account: capabilities.ArchivedAccount{Slug: "beta"}, Items: []capabilities.ArchiveItem{site}},
		}},
		"no product":                 ImportInventory{Accounts: inv.Accounts},
		"an unnamed account":         ImportInventory{Source: inv.Source, Accounts: []ImportAccount{{Items: []capabilities.ArchiveItem{site}}}},
		"data named oddly":           ImportInventory{Source: inv.Source, Accounts: []ImportAccount{{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{withData(site, capabilities.ItemData{Name: "../../etc", Type: capabilities.ContentFiles, Format: capabilities.FormatTar})}}}},
		"an add-on's failure":        errors.New("the source is down"),
		"a site of the source's own": ImportInventory{Source: inv.Source, Items: []capabilities.ArchiveItem{site}},
		"a plan in an account": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{starter}},
		}},
		"an account on a plan the source hasn't": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme", Plan: "plan:gold"}, Items: []capabilities.ArchiveItem{site}},
		}, Items: []capabilities.ArchiveItem{starter}},
		"an account on a site": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme", Plan: "site:example.com"}, Items: []capabilities.ArchiveItem{site}},
		}},
		"a pool that isn't valid": ImportInventory{Source: unraid, Items: []capabilities.ArchiveItem{
			{Type: capabilities.ItemPool, Key: "pool:array", Title: "array", Pool: &capabilities.PoolItem{Name: "array", Type: "parity"}},
		}},
		"two pools with a place of one name": ImportInventory{Source: unraid, Items: []capabilities.ArchiveItem{array,
			{Type: capabilities.ItemPool, Key: "pool:disk1", Title: "disk1", Pool: &capabilities.PoolItem{Name: "disk1", Type: "xfs",
				Disks: []capabilities.PoolDisk{{Slot: "disk1", Role: "data", Serial: "USB-1", SizeBytes: 1 << 40}}}},
		}},
		"two accounts of one name": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{site}},
			{Account: capabilities.ArchivedAccount{Slug: "acme"}},
		}},
		"an account named as a path": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "../root"}, Items: []capabilities.ArchiveItem{site}},
		}},
		"an account named with a line break": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme\nroot"}, Items: []capabilities.ArchiveItem{site}},
		}},
		"an owner's address that isn't one": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme", Email: "jo@example.com\r\nBcc: all@example.com"}, Items: []capabilities.ArchiveItem{site}},
		}},
		"a source's version of two lines": ImportInventory{Source: capabilities.ArchiveSource{Product: "cwp", Version: "1\n2"}, Accounts: inv.Accounts},
		"a warning of two lines": ImportInventory{Source: inv.Source, Accounts: inv.Accounts,
			Warnings: []ImportWarning{{Item: "site:example.com", Message: "one\ntwo"}}},
		"a warning about no key": ImportInventory{Source: inv.Source, Accounts: inv.Accounts,
			Warnings: []ImportWarning{{Item: "site:a b", Message: "The site's PHP version is older than any here."}}},
		"a site whose root climbs out": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{{
				Type: capabilities.ItemSite, Key: "site:example.com", Title: "example.com",
				Site: &capabilities.SiteItem{Domain: "example.com", Runtime: "php", Root: "../../etc"},
			}}},
		}},
		"an alias that pipes to a program": ImportInventory{Source: inv.Source, Accounts: []ImportAccount{
			{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{{
				Type: capabilities.ItemMailAlias, Key: "mail_alias:help@example.com", Title: "help@example.com",
				MailAlias: &capabilities.MailAliasItem{Address: "help@example.com", Destinations: []string{"|/usr/bin/touch /tmp/x"}},
			}}},
		}},
	} {
		c.answers[MethodImportScan] = answer
		if _, err := imp.Scan(ctx); err == nil {
			t.Errorf("an inventory with %s passed", name)
		}
	}

	// Transfers sign in only with the migration's own secrets, and fill
	// only data of the items asked about.
	for name, bad := range map[string]func(t *ImportTransfer){
		"no host key":                   func(t *ImportTransfer) { t.SSH = &SSHEndpoint{Host: "old.example.com", User: "root", Key: "ssh.key"} },
		"another resource's secret":     func(t *ImportTransfer) { t.SSH.Key = "other" },
		"a setting that isn't there":    func(t *ImportTransfer) { t.SSH.Key = "ssh.password" },
		"a setting that holds no ref":   func(t *ImportTransfer) { t.SSH.Key = "host" },
		"a reference rather than a set": func(t *ImportTransfer) { t.SSH.Key = SecretSetting(mig) + "/ssh.key.chg_1" },
		"an item not asked about":       func(t *ImportTransfer) { t.Item = "site:other.example" },
		"data the item doesn't have":    func(t *ImportTransfer) { t.Data = "logs" },
		"this server":                   func(t *ImportTransfer) { t.SSH.Host = "127.0.0.1" },
		"this server in shorthand":      func(t *ImportTransfer) { t.SSH.Host = "127.1" },
		// What an add-on answers reaches ssh and rsync as arguments, so
		// none of it can become an option or a second line.
		"a user that is an ssh option":   func(t *ImportTransfer) { t.SSH.User = "-oProxyCommand=touch /tmp/x" },
		"a user with a line break":       func(t *ImportTransfer) { t.SSH.User = "root\nProxyCommand=touch /tmp/x" },
		"a user with a host in it":       func(t *ImportTransfer) { t.SSH.User = "root@evil.example.net" },
		"a host key that isn't one":      func(t *ImportTransfer) { t.SSH.HostKey = "SHA256:abc" },
		"a host key with a line break":   func(t *ImportTransfer) { t.SSH.HostKey = testHostKey + "\n" },
		"a port below the first":         func(t *ImportTransfer) { t.SSH.Port = -5 },
		"a path that is an rsync option": func(t *ImportTransfer) { t.Path = "/home/acme\n--rsh=touch /tmp/x" },
		// The user a copy reads as reaches the source's shell in rsync's
		// remote command.
		"a reader that is an option":  func(t *ImportTransfer) { t.As = "-u" },
		"a reader with a shell in it": func(t *ImportTransfer) { t.As = "acme;sh" },
		"a dump read as another user": func(t *ImportTransfer) {
			t.Method, t.Path, t.Command, t.As = TransferDump, "", []string{"/usr/bin/mysqldump", "db"}, "acme"
		},
		"data of another type": func(t *ImportTransfer) {
			t.Method, t.SSH, t.Path, t.IMAP = TransferIMAP, nil, "", &IMAPEndpoint{Host: "mail.example.com", Username: "jo@example.com"}
		},
	} {
		tr := transfer
		ssh := *transfer.SSH
		tr.SSH = &ssh
		bad(&tr)
		c.answers[MethodImportTransfers] = ImportTransferList{Transfers: []ImportTransfer{tr}}
		if _, err := imp.Transfers(ctx, []capabilities.ArchiveItem{site}); err == nil {
			t.Errorf("a transfer with %s passed", name)
		}
	}
	c.answers[MethodImportTransfers] = ImportTransferList{Transfers: []ImportTransfer{transfer, transfer}}
	if _, err := imp.Transfers(ctx, []capabilities.ArchiveItem{site}); err == nil {
		t.Error("two transfers filling one item's data passed")
	}
}

func withData(it capabilities.ArchiveItem, data ...capabilities.ItemData) capabilities.ArchiveItem {
	it.Data = data
	return it
}

func TestImportTransferValidate(t *testing.T) {
	ssh := &SSHEndpoint{Host: "old.example.com", User: "root", HostKey: testHostKey, Password: "ssh.password"}
	whm := &HTTPEndpoint{URL: "https://old.example.com:2087/download?file=backup-acme.tar.gz", CertSHA256: strings.Repeat("ab", 32),
		Header: "Authorization", Prefix: "whm root:", Secret: "apiToken"}
	good := []ImportTransfer{
		{Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a/public_html"},
		{Item: "site:b", Data: "files", Method: TransferRsync, SSH: &SSHEndpoint{Host: "2001:db8::10", Port: 2222, User: "deploy.bot", HostKey: testHostKey, Key: "ssh.key"}, Path: "/srv/My Sites/b (old)"},
		{Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh, Command: []string{"/usr/bin/mysqldump", "--single-transaction", "a"}},
		{Item: "mailbox:jo@a.example", Data: "mail", Method: TransferIMAP, IMAP: &IMAPEndpoint{Host: "mail.a.example", Username: "jo@a.example", Password: "imap.password"}},
		{Item: "mailbox:al@a.example", Data: "mail", Method: TransferIMAP, IMAP: &IMAPEndpoint{Host: "mail.a.example", Port: 143, Username: "Al Smith"}},
		{Item: "site:a", Data: "files", Method: TransferArchive, Path: "homedir/public_html"},
		{ID: "acme-backup", Method: TransferDownload, HTTP: whm},
		{Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://192.0.2.10/dump.sql"}},
		{Item: "site:a", Data: "files", Method: TransferArchive, Archive: "acme-backup", Path: "cpmove-acme/homedir/public_html"},
		{Item: "share:media", Data: "files", Method: TransferMounted, Path: "disk1/media", Exclude: []string{".Trash-*"}},
		{Item: "share:media", Data: "files", Method: TransferAdopt, Path: "user/media"},
		{Item: "site:c", Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/c.user/public_html", As: "c.user"},
		{ID: "web-a", Method: TransferArchive, Path: "web/a.example/domain_data.tar.zst"},
		{ID: "web-b", Method: TransferArchive, Archive: "acme-backup", Path: "web/b.example/domain_data.tar.gz"},
		{Item: "site:a", Data: "files", Method: TransferArchive, Archive: "web-a", Path: "public_html"},
	}
	for _, tr := range good {
		if err := tr.Validate(); err != nil {
			t.Errorf("%s: %v", tr.Method, err)
		}
	}
	rsync := func(change func(s *SSHEndpoint)) ImportTransfer {
		s := *ssh
		change(&s)
		return ImportTransfer{Item: "site:a", Data: "files", Method: TransferRsync, SSH: &s, Path: "/home/a"}
	}
	imap := func(change func(m *IMAPEndpoint)) ImportTransfer {
		m := IMAPEndpoint{Host: "mail.a.example", Username: "jo@a.example"}
		change(&m)
		return ImportTransfer{Item: "mailbox:jo@a.example", Data: "mail", Method: TransferIMAP, IMAP: &m}
	}
	// Each of these reaches ssh, rsync or the IMAP server as it is: an
	// option where a user belongs, a second line, a port no socket has or a
	// host key no connection could be checked against.
	for name, tr := range map[string]ImportTransfer{
		"an ssh user that is an option":   rsync(func(s *SSHEndpoint) { s.User = "-oProxyCommand=touch /tmp/x" }),
		"an ssh user with a line break":   rsync(func(s *SSHEndpoint) { s.User = "root\n-oProxyCommand=touch /tmp/x" }),
		"an ssh user with a host":         rsync(func(s *SSHEndpoint) { s.User = "root@evil.example.net" }),
		"an ssh user with a space":        rsync(func(s *SSHEndpoint) { s.User = "root x" }),
		"an ssh user with a colon":        rsync(func(s *SSHEndpoint) { s.User = "root:x" }),
		"an ssh user too long":            rsync(func(s *SSHEndpoint) { s.User = strings.Repeat("a", 33) }),
		"a host key too short":            rsync(func(s *SSHEndpoint) { s.HostKey = "SHA256:abc" }),
		"a host key with a line break":    rsync(func(s *SSHEndpoint) { s.HostKey = testHostKey + "\n" }),
		"a host key of MD5":               rsync(func(s *SSHEndpoint) { s.HostKey = "MD5:16:27:ac:a5:76:28:2d:36:63:1b:56:4d:eb:df:a6:48" }),
		"a host key of padded base64":     rsync(func(s *SSHEndpoint) { s.HostKey = testHostKey[:len(testHostKey)-1] + "=" }),
		"a host key of no hash":           rsync(func(s *SSHEndpoint) { s.HostKey = "SHA256:" + strings.Repeat("!", 43) }),
		"a negative ssh port":             rsync(func(s *SSHEndpoint) { s.Port = -5 }),
		"an ssh port past the last":       rsync(func(s *SSHEndpoint) { s.Port = 70000 }),
		"an ssh host on an interface":     rsync(func(s *SSHEndpoint) { s.Host = "2001:db8::1%eth0" }),
		"an IMAP user with a line break":  imap(func(m *IMAPEndpoint) { m.Username = "jo@a.example\r\nA1 LOGOUT" }),
		"an IMAP user with a NUL":         imap(func(m *IMAPEndpoint) { m.Username = "jo\x00@a.example" }),
		"an IMAP user that is an option":  imap(func(m *IMAPEndpoint) { m.Username = "--host2=evil.example.net" }),
		"an IMAP user starting blank":     imap(func(m *IMAPEndpoint) { m.Username = " jo@a.example" }),
		"an IMAP user too long":           imap(func(m *IMAPEndpoint) { m.Username = strings.Repeat("a", 256) }),
		"an IMAP port past the last":      imap(func(m *IMAPEndpoint) { m.Port = 99999 }),
		"a negative IMAP port":            imap(func(m *IMAPEndpoint) { m.Port = -1 }),
		"a path with a line break":        {Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a\n--rsh=x"},
		"a path for an IMAP transfer":     {Item: "mailbox:a", Data: "mail", Method: TransferIMAP, IMAP: &IMAPEndpoint{Host: "mail.a.example", Username: "u"}, Path: "/var/mail"},
		"an exclusion with an escape":     {Item: "share:a", Data: "files", Method: TransferMounted, Path: "disk1/a", Exclude: []string{"\x1b[31m*"}},
		"a dump argument of two lines":    {Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh, Command: []string{"/usr/bin/mysqldump", "a\nrm -rf /"}},
		"a dump command that isn't clean": {Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh, Command: []string{"/usr/bin/../../bin/sh"}},
		"a negative size":                 {Item: "site:a", Data: "files", Method: TransferArchive, Path: "x", SizeBytes: -1},
		"an item key with a space":        {Item: "site:a b", Data: "files", Method: TransferArchive, Path: "x"},
		"data named with a path":          {Item: "site:a", Data: "../files", Method: TransferArchive, Path: "x"},
		"a download past the last port":   {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://old.example.com:99999/x"}},
		"a prefix with a tab":             {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://old.example.com/x", Header: "Authorization", Prefix: "whm\troot:", Secret: "token"}},
		"a reader that is an option":      {Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a", As: "-u"},
		"a reader with a space":           {Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a", As: "a -- sh"},
		"a dump read as a user":           {Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh, Command: []string{"/usr/bin/mysqldump", "a"}, As: "a"},
		"an archive read as a user":       {Item: "site:a", Data: "files", Method: TransferArchive, Path: "x", As: "a"},
	} {
		if err := tr.Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	if err := ValidateTransfers(good[6:7]); err != nil {
		t.Error(err)
	}
	if err := ValidateTransfers(good[8:9]); err == nil {
		t.Error("an archive transfer out of a download that isn't there passed")
	}
	if err := ValidateTransfers([]ImportTransfer{good[6], good[6]}); err == nil {
		t.Error("two downloads of one name passed")
	}
	if err := ValidateTransfers([]ImportTransfer{good[6], good[8]}); err != nil {
		t.Errorf("an archive transfer out of a download: %v", err)
	}
	// Archives kept out of others, as a panel's backup holds the archives
	// of its sites, and out of a download.
	if err := ValidateTransfers([]ImportTransfer{good[6], good[12], good[13], good[14]}); err != nil {
		t.Errorf("archive transfers out of archives kept: %v", err)
	}
	for name, ts := range map[string][]ImportTransfer{
		"an archive out of one no transfer keeps": {good[13]},
		"two archives of one name":                {good[6], {ID: "acme-backup", Method: TransferArchive, Path: "x.tar"}},
		"archives out of each other": {
			{ID: "one", Method: TransferArchive, Archive: "two", Path: "one.tar"},
			{ID: "two", Method: TransferArchive, Archive: "one", Path: "two.tar"},
		},
	} {
		if err := ValidateTransfers(ts); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	bad := map[string]ImportTransfer{
		"no item":                  {Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a"},
		"a relative rsync path":    {Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "home/a"},
		"an unclean rsync path":    {Item: "site:a", Data: "files", Method: TransferRsync, SSH: ssh, Path: "/home/a/../b"},
		"no secret":                {Item: "site:a", Data: "files", Method: TransferRsync, SSH: &SSHEndpoint{Host: "h", User: "u", HostKey: "k"}, Path: "/home/a"},
		"a secret value":           {Item: "site:a", Data: "files", Method: TransferRsync, SSH: &SSHEndpoint{Host: "h", User: "u", HostKey: "k", Password: "hunter 2"}, Path: "/home/a"},
		"a relative dump command":  {Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh, Command: []string{"mysqldump"}},
		"a dump without a command": {Item: "database:a", Data: "dump", Method: TransferDump, SSH: ssh},
		"IMAP without a server":    {Item: "mailbox:a", Data: "mail", Method: TransferIMAP, IMAP: &IMAPEndpoint{Username: "u"}},
		"IMAP on loopback":         {Item: "mailbox:a", Data: "mail", Method: TransferIMAP, IMAP: &IMAPEndpoint{Host: "::1", Username: "u"}},
		"an archive path out":      {Item: "site:a", Data: "files", Method: TransferArchive, Path: "../etc/passwd"},
		"an absolute archive path": {Item: "site:a", Data: "files", Method: TransferArchive, Path: "/etc/passwd"},
		"a mounted path out":       {Item: "share:a", Data: "files", Method: TransferMounted, Path: "disk1/../../etc"},
		"an adopt path out":        {Item: "share:a", Data: "files", Method: TransferAdopt, Path: "/mnt/user/media"},
		"an unknown method":        {Item: "site:a", Data: "files", Method: "ftp", Path: "/home/a"},
		"a download over HTTP":     {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "http://old.example.com/dump.sql"}},
		"a download with a login":  {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://root:pw@old.example.com/dump.sql"}},
		"a download of metadata":   {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://169.254.169.254/latest"}},
		"a download of localhost":  {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://localhost/x"}},
		"a header without secret":  {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://old.example.com/x", Header: "Authorization"}},
		"a header with a newline":  {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://old.example.com/x", Header: "Authorization", Prefix: "x\r\nHost: evil", Secret: "token"}},
		"a bad certificate pin":    {Item: "database:a", Data: "dump", Method: TransferDownload, HTTP: &HTTPEndpoint{URL: "https://old.example.com/x", CertSHA256: "abc"}},
		"a download both ways":     {ID: "backup", Item: "site:a", Data: "files", Method: TransferDownload, HTTP: whm},
		"an ID elsewhere":          {ID: "backup", Item: "site:a", Data: "files", Method: TransferArchive, Path: "x"},
		"an ID on a mounted copy":  {ID: "backup", Method: TransferMounted, Path: "disk1/a"},
		"an archive kept of none":  {ID: "backup", Method: TransferArchive},
		"an archive out of itself": {ID: "backup", Method: TransferArchive, Archive: "backup", Path: "x.tar"},
		"rsync without SSH":        {Item: "site:a", Data: "files", Method: TransferRsync, Path: "/home/a"},
		"SSH for an archive":       {Item: "site:a", Data: "files", Method: TransferArchive, SSH: ssh, Path: "x"},
		"an archive of a mount":    {Item: "share:a", Data: "files", Method: TransferMounted, Archive: "backup", Path: "disk1/a"},
		"an empty exclusion":       {Item: "share:a", Data: "files", Method: TransferMounted, Path: "disk1/a", Exclude: []string{""}},
	}
	for name, tr := range bad {
		if err := tr.Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
	}

	// Paths start with a place in the source's pools, which the storage
	// module says where it mounted.
	mounts := map[string]string{"array": "/mnt/racksail/media", "disk1": "/mnt/racksail/disks/media/disk1", "cache": "/mnt/racksail/cache"}
	mounted := ImportTransfer{Item: "share:media", Data: "files", Method: TransferAdopt, Path: "disk1/media"}
	if got, err := mounted.Under(mounts); err != nil || got != "/mnt/racksail/disks/media/disk1/media" {
		t.Errorf("Under = %q, %v", got, err)
	}
	mounted.Path = "array/media"
	if got, err := mounted.Under(mounts); err != nil || got != "/mnt/racksail/media/media" {
		t.Errorf("Under = %q, %v", got, err)
	}
	mounted.Path = "cache"
	if got, err := mounted.Under(mounts); err != nil || got != "/mnt/racksail/cache" {
		t.Errorf("a whole pool = %q, %v", got, err)
	}
	mounted.Path = "disk2/media"
	if _, err := mounted.Under(mounts); err == nil {
		t.Error("a place that isn't mounted was joined")
	}
	mounted.Path = "disk1/media"
	if _, err := mounted.Under(map[string]string{"disk1": "mnt/disk1"}); err == nil {
		t.Error("a relative mount was taken")
	}
	mounted.Path = "../../../etc"
	if _, err := mounted.Under(mounts); err == nil {
		t.Error("a path out of the mounted disks was joined")
	}
	if _, err := good[0].Under(mounts); err == nil {
		t.Error("an rsync transfer was taken for mounted disks")
	}
}

// Hosts written as this server, however they are written, are refused
// before anything connects; names are checked again once resolved.
func TestSourceHosts(t *testing.T) {
	for _, host := range []string{
		"old.example.com", "192.0.2.10", "10.0.0.5", "[2001:db8::10]", "2001:db8::10", "cwp-1.example.net", "0.pool.example.com", "1password.example",
	} {
		if err := remoteHost(host); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
	for _, host := range []string{
		"127.0.0.1", "127.1", "0x7f.1", "0177.0.0.1", "2130706433", "0", "0x7f000001", "127.0.1", "10.1", "0.0.0.0",
		"::1", "[::1]", "::ffff:127.0.0.1", "::", "169.254.169.254", "fe80::1%eth0", "ff02::1", "224.0.0.1",
		"localhost", "LOCALHOST.", "app.localhost", "example.123", "host.0x10", "a b", "",
	} {
		if err := remoteHost(host); err == nil {
			t.Errorf("%q passed", host)
		}
	}
	own := []netip.Addr{netip.MustParseAddr("203.0.113.5"), netip.MustParseAddr("2001:db8::5")}
	for addr, ok := range map[string]bool{
		"203.0.113.6": true, "192.168.1.20": true, "203.0.113.5": false, "::ffff:203.0.113.5": false, "2001:db8::5": false,
		"127.0.0.1": false, "::1": false, "169.254.169.254": false, "0.0.0.0": false,
	} {
		if err := SourceAddress(netip.MustParseAddr(addr), own); (err == nil) != ok {
			t.Errorf("SourceAddress(%s) = %v", addr, err)
		}
	}
}
