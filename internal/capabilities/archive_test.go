package capabilities

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/spec"
)

func sum(data string) string {
	h := sha256.Sum256([]byte(data))
	return hex.EncodeToString(h[:])
}

// archiveManifest is what an archive of an account with a site, its
// database and a mailbox looks like.
func archiveManifest() *ArchiveManifest {
	site, db := store.NewID("site"), store.NewID("db")
	return &ArchiveManifest{
		Format: ArchiveFormat, CreatedAt: time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC),
		Source:  ArchiveSource{Product: ProductRacksail, Version: "1.0.0", Hostname: "web1.example.com"},
		Account: ArchivedAccount{Slug: "acme", Name: "Acme", Email: "ops@example.com"},
		Resources: []ArchivedResource{
			{Kind: "web.site", ID: site, Spec: json.RawMessage(`{"domains":["example.com"],"deployKey":""}`)},
			{Kind: "databases.database", ID: db, Spec: json.RawMessage(`{"name":"acme_wp"}`)},
		},
		Items: []ArchiveItem{
			{Type: ItemDatabase, Key: "database:acme_wp", Title: "acme_wp", Resource: db,
				Database: &DatabaseItem{Engine: "mariadb", Version: "11.4", Name: "acme_wp"},
				Data:     []ItemData{{Name: "dump", Type: ContentDatabase, Format: FormatSQL, Engine: "mariadb 11.4"}}},
			{Type: ItemSite, Key: "site:example.com", Title: "example.com", Resource: site,
				Site: &SiteItem{Domain: "example.com", Runtime: "php", RuntimeVersion: "8.3", Databases: []string{"database:acme_wp"}},
				Data: []ItemData{{Name: "files", Type: ContentFiles, Format: FormatTar, SizeBytes: 4096}}},
			{Type: ItemMailbox, Key: "mailbox:jo@example.com", Title: "jo@example.com",
				Mailbox: &MailboxItem{Address: "jo@example.com", QuotaBytes: 5 << 30},
				Data:    []ItemData{{Name: "mail", Type: ContentMailbox, Format: FormatMaildir}}},
		},
		Contents: []ArchiveContent{
			{Type: ContentDatabase, Resource: db, Item: "database:acme_wp", Name: "dump", Path: "data/databases/acme_wp.sql", Format: FormatSQL, Engine: "mariadb 11.4", SHA256: sum("dump"), Size: 4},
			{Type: ContentFiles, Resource: site, Item: "site:example.com", Name: "files", Path: "data/web/example.com.tar.zst", Format: FormatTar, SHA256: sum("files"), Size: 5},
			{Type: ContentMailbox, Item: "mailbox:jo@example.com", Name: "mail", Path: "data/mail/example.com/jo.tar", Format: FormatMaildir, SHA256: sum("mail"), Size: 4},
		},
		Secrets: &ArchiveSecrets{Encryption: SecretsAge, Recipients: []string{"age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"}},
	}
}

// What the Go types write is what the schema in spec/ describes, so
// backups, downloads and migrations read one format.
func TestArchiveManifestMatchesTheSchema(t *testing.T) {
	m := archiveManifest()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.ValidateJSON(spec.Archive, raw); err != nil {
		t.Fatal(err)
	}
	var back ArchiveManifest
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.Validate(); err != nil {
		t.Errorf("a manifest read back: %v", err)
	}
	if back.Items[2].Mailbox.QuotaBytes != 5<<30 || back.Contents[1].SHA256 != sum("files") || !back.CreatedAt.Equal(m.CreatedAt) {
		t.Errorf("round trip = %s", raw)
	}
	if strings.Contains(string(raw), "passwordHash") || strings.Contains(string(raw), `"value"`) {
		t.Errorf("the manifest holds secret values: %s", raw)
	}

	// An empty account still has the lists the schema requires.
	empty := &ArchiveManifest{Format: ArchiveFormat, CreatedAt: m.CreatedAt, Source: ArchiveSource{Product: "cwp"}, Account: ArchivedAccount{Slug: "acme"}}
	if err := empty.Validate(); err != nil {
		t.Errorf("an empty archive: %v", err)
	}
	raw, _ = json.Marshal(empty)
	if !strings.Contains(string(raw), `"resources":[]`) || !strings.Contains(string(raw), `"contents":[]`) {
		t.Errorf("empty lists are written as %s", raw)
	}

	// Archives other producers make with the schema's resources and
	// contents alone are read too.
	other := `{"format":1,"createdAt":"2026-10-15T12:00:00Z","source":{"product":"cpanel","version":"120"},"account":{"slug":"blog"},
		"resources":[{"kind":"web.site","id":"site_01h455vb4pex5vsknk084sn02q","spec":{"domains":["blog.example"]}}],
		"contents":[{"type":"files","resource":"site_01h455vb4pex5vsknk084sn02q","path":"data/site.tar","format":"tar","sha256":"` + sum("x") + `","size":1}]}`
	var read ArchiveManifest
	if err := json.Unmarshal([]byte(other), &read); err != nil {
		t.Fatal(err)
	}
	if err := read.Validate(); err != nil {
		t.Errorf("a manifest of resources and contents alone: %v", err)
	}
}

func TestArchiveManifestRefuses(t *testing.T) {
	for name, change := range map[string]func(m *ArchiveManifest){
		"a path out of the archive":       func(m *ArchiveManifest) { m.Contents[0].Path = "../../../etc" },
		"a path climbing back":            func(m *ArchiveManifest) { m.Contents[0].Path = "data/../../etc/passwd" },
		"an absolute path":                func(m *ArchiveManifest) { m.Contents[0].Path = "/etc/passwd" },
		"a path that isn't clean":         func(m *ArchiveManifest) { m.Contents[0].Path = "data//web/a.tar" },
		"a path outside data":             func(m *ArchiveManifest) { m.Contents[0].Path = "manifest.json" },
		"two contents at a path":          func(m *ArchiveManifest) { m.Contents[1].Path = m.Contents[0].Path },
		"a content without its checksum":  func(m *ArchiveManifest) { m.Contents[0].SHA256 = "" },
		"a negative size":                 func(m *ArchiveManifest) { m.Contents[0].Size = -1 },
		"a content of no item":            func(m *ArchiveManifest) { m.Contents[2].Item = "mailbox:al@example.com" },
		"a content of no data":            func(m *ArchiveManifest) { m.Contents[2].Name = "attachments" },
		"a content of nothing":            func(m *ArchiveManifest) { m.Contents[2].Item, m.Contents[2].Name = "", "" },
		"a content not as its data says":  func(m *ArchiveManifest) { m.Contents[1].Format = FormatRaw },
		"a content of no resource":        func(m *ArchiveManifest) { m.Contents[0].Resource = store.NewID("db") },
		"an item of no resource":          func(m *ArchiveManifest) { m.Items[0].Resource = store.NewID("db") },
		"two items of one key":            func(m *ArchiveManifest) { m.Items[1].Key = m.Items[0].Key },
		"an item that isn't valid":        func(m *ArchiveManifest) { m.Items[1].Site = nil },
		"a resource twice":                func(m *ArchiveManifest) { m.Resources[1].ID = m.Resources[0].ID },
		"age without recipients":          func(m *ArchiveManifest) { m.Secrets.Recipients = nil },
		"a recipient that isn't one":      func(m *ArchiveManifest) { m.Secrets.Recipients = []string{"jo@example.com"} },
		"recipients of plain text":        func(m *ArchiveManifest) { m.Secrets.Encryption = SecretsNone },
		"an unknown encryption":           func(m *ArchiveManifest) { m.Secrets.Encryption = "rot13" },
		"another format":                  func(m *ArchiveManifest) { m.Format = 2 },
		"a source without its product":    func(m *ArchiveManifest) { m.Source.Product = "" },
		"a slug this server can't use":    func(m *ArchiveManifest) { m.Account.Slug = "Acme Inc" },
		"an unknown content type":         func(m *ArchiveManifest) { m.Contents[0].Type = "website" },
		"data of an unknown format":       func(m *ArchiveManifest) { m.Items[1].Data[0].Format = "zip" },
		"two data of one name":            func(m *ArchiveManifest) { m.Items[1].Data = append(m.Items[1].Data, m.Items[1].Data[0]) },
		"data named with a path":          func(m *ArchiveManifest) { m.Items[1].Data[0].Name = "../files" },
		"a resource of a kind not a kind": func(m *ArchiveManifest) { m.Resources[0].Kind = "site" },
	} {
		m := archiveManifest()
		change(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}

func TestArchiveItemValidate(t *testing.T) {
	site := ArchiveItem{Type: ItemSite, Key: "site:example.com", Title: "example.com", Site: &SiteItem{Domain: "example.com", Runtime: "php"}}
	if err := site.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, it := range map[string]ArchiveItem{
		"no payload":       {Type: ItemSite, Key: "site:a", Title: "a"},
		"two payloads":     {Type: ItemSite, Key: "site:a", Title: "a", Site: site.Site, Mailbox: &MailboxItem{Address: "jo@example.com"}},
		"other payload":    {Type: ItemMailbox, Key: "mailbox:a", Title: "a", Site: site.Site},
		"unknown type":     {Type: "domain", Key: "domain:a", Title: "a"},
		"no key":           {Type: ItemSite, Title: "a", Site: site.Site},
		"no title":         {Type: ItemSite, Key: "site:a", Site: site.Site},
		"unnamed data":     {Type: ItemSite, Key: "site:a", Title: "a", Site: site.Site, Data: []ItemData{{Type: ContentFiles, Format: FormatTar}}},
		"data of no type":  {Type: ItemSite, Key: "site:a", Title: "a", Site: site.Site, Data: []ItemData{{Name: "files", Format: FormatTar}}},
		"data of no shape": {Type: ItemSite, Key: "site:a", Title: "a", Site: site.Site, Data: []ItemData{{Name: "files", Type: ContentFiles}}},
	} {
		if err := it.Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	// Every item type has a payload, and ItemOrder imports each once.
	if len(payloads) != len(ItemOrder) {
		t.Errorf("%d item types have payloads, and ItemOrder has %d", len(payloads), len(ItemOrder))
	}
	for _, typ := range ItemOrder {
		if _, ok := payloads[typ]; !ok {
			t.Errorf("%s has no payload", typ)
		}
	}
	items := archiveManifest().Items
	items[0], items[2] = items[2], items[0]
	SortItems(items)
	if items[0].Type != ItemDatabase || items[1].Type != ItemMailbox || items[2].Type != ItemSite {
		t.Errorf("sorted = %v, %v, %v", items[0].Type, items[1].Type, items[2].Type)
	}
}

func TestCleanArchivePath(t *testing.T) {
	for _, ok := range []string{"data/web/example.com.tar.zst", "data/mail/example.com/jo.tar", "data/a_b-c.sql"} {
		if err := CleanArchivePath(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "../x", "data/../../x", "/data/x", "data/./x", "data/x/", "data/x\x00"} {
		if err := CleanArchivePath(bad); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for _, odd := range []string{"data/ x", "data/jo@example.com.tar", "data/.hidden", "data/-x"} {
		if err := CleanArchivePath(odd); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%q: %v", odd, err)
		}
	}
}

func TestArchiveContentVerify(t *testing.T) {
	c := ArchiveContent{Path: "data/web/a.tar", SHA256: sum("files"), Size: 5}
	if err := c.Verify(strings.NewReader("files")); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"filez", "file", "files and more"} {
		if err := c.Verify(strings.NewReader(other)); !errors.Is(err, ErrContentChanged) {
			t.Errorf("%q: %v", other, err)
		}
	}
}

func TestArchiveSecrets(t *testing.T) {
	m := archiveManifest()
	f := ArchiveSecretsFile{Format: ArchiveFormat, Secrets: []ArchiveSecret{
		{Item: "mailbox:jo@example.com", Name: "passwordHash", Value: "{SHA512-CRYPT}$6$salt$hash"},
		{Item: "site:example.com", Name: "spec.deployKey", Value: "-----BEGIN OPENSSH PRIVATE KEY-----"},
	}}
	if err := m.ValidateSecrets(f); err != nil {
		t.Fatal(err)
	}
	if m.Secrets.File() != SecretsFileAge || (ArchiveSecrets{Encryption: SecretsNone}).File() != SecretsFile {
		t.Error("the secrets file isn't named after its encryption")
	}
	for name, s := range map[string]ArchiveSecret{
		"of no item":        {Item: "mailbox:al@example.com", Name: "passwordHash", Value: "x"},
		"of an odd name":    {Item: "mailbox:jo@example.com", Name: "password", Value: "x"},
		"of a field's path": {Item: "site:example.com", Name: "spec.", Value: "x"},
		"twice":             f.Secrets[0],
	} {
		bad := f
		bad.Secrets = append([]ArchiveSecret{f.Secrets[0]}, s)
		if err := m.ValidateSecrets(bad); err == nil {
			t.Errorf("a secret %s passed", name)
		}
	}
	m.Secrets = nil
	if err := m.ValidateSecrets(f); err == nil {
		t.Error("secrets were read for an archive that says it carries none")
	}
}

func TestArchiveImportData(t *testing.T) {
	m := archiveManifest()
	data, err := m.ImportData("/srv/racksail/restore/rst_1")
	if err != nil {
		t.Fatal(err)
	}
	req := ArchiveImport{Data: data, Secrets: []ArchiveSecret{{Item: "mailbox:jo@example.com", Name: "passwordHash", Value: "{SHA512-CRYPT}x"}}}
	d, ok := req.DataOf("site:example.com", "files")
	if !ok || d.Path != "/srv/racksail/restore/rst_1/data/web/example.com.tar.zst" || d.Format != FormatTar || d.Unpacked || d.InPlace {
		t.Errorf("site files = %+v, %v", d, ok)
	}
	if _, ok := req.DataOf("site:example.com", "logs"); ok {
		t.Error("data the site doesn't have was found")
	}
	if v, ok := req.Secret("mailbox:jo@example.com", "passwordHash"); !ok || v != "{SHA512-CRYPT}x" {
		t.Errorf("secret = %q, %v", v, ok)
	}
	if _, err := m.ImportData("restore"); err == nil {
		t.Error("a relative directory was taken")
	}
	// The paths are checked again, whether or not the manifest was.
	m.Contents[0].Path = "data/../../../../etc/shadow"
	if _, err := m.ImportData("/srv/racksail/restore/rst_1"); !errors.Is(err, ErrLeavesDirectory) {
		t.Errorf("a path out of the archive: %v", err)
	}

	renamed := ArchiveImport{Domains: map[string]string{"old.example": "new.example"}}
	if got := renamed.Domain("old.example"); got != "new.example" {
		t.Errorf("renamed domain = %q", got)
	}
	if got := renamed.Domain("example.com"); got != "example.com" {
		t.Errorf("kept domain = %q", got)
	}
}

// Archives come from backups' storage, downloads people bring back and
// migrations. Whatever a manifest holds, reading and checking it never
// panics, and the data of one that passes is inside the directory it is
// unpacked in.
func FuzzArchiveManifest(f *testing.F) {
	good, _ := json.Marshal(archiveManifest())
	f.Add(good)
	f.Add([]byte(`{"format":1,"contents":[{"type":"files","item":"site:a","name":"files","path":"data/../x","sha256":"","size":0}]}`))
	f.Add([]byte(`{"items":[{"type":"site","key":"","title":"a","site":{}}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var m ArchiveManifest
		if json.Unmarshal(data, &m) != nil {
			return
		}
		valid := m.Validate() == nil
		got, err := m.ImportData("/srv/archive")
		if valid && err != nil {
			t.Fatalf("a valid manifest's data can't be found: %v", err)
		}
		for _, d := range got {
			if !strings.HasPrefix(d.Path, "/srv/archive/data/") && valid || !strings.HasPrefix(d.Path, "/srv/archive/") {
				t.Fatalf("data at %s, out of the archive", d.Path)
			}
		}
	})
}
