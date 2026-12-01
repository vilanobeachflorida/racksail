package hestia

import (
	"context"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Transfers implements hooks.Importer: each site's files and each
// mailbox's mail out of the archive the backup holds of its web or mail
// domain, which an archive transfer takes out first, and each database's
// dump and each certificate out of the backup itself, decompressed as they
// are taken out.
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	b, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	sites, chosen := map[string]*site{}, map[string]bool{}
	for i := range b.sites {
		s := &b.sites[i]
		if member, _, problem := b.certificate(s.web); problem == "" {
			s.cert = member
		}
		sites[s.key] = s
	}
	for _, it := range items {
		if it.Type == capabilities.ItemSite {
			chosen[it.Key] = true
		}
	}
	mails := map[string]*mailDomain{}
	for _, m := range b.mails {
		mails[m.domain] = m
	}
	dbs := map[string]*database{}
	for _, d := range b.dbs {
		dbs[d.name] = d
	}
	var out []hooks.ImportTransfer
	// Each archive taken out of the backup is kept under a name of its
	// own: two domains such as my-site.com and my.site.com would otherwise
	// share one, and one's data would come out of the other's archive.
	ids, taken := map[string]string{}, map[string]bool{}
	keepArchive := func(prefix, dir, member string) string {
		if id, ok := ids[member]; ok {
			return id
		}
		id := archiveID(prefix, dir)
		for n := 2; taken[id]; n++ {
			id = archiveID(prefix, dir+"-"+strconv.Itoa(n))
		}
		ids[member], taken[id] = id, true
		out = append(out, hooks.ImportTransfer{ID: id, Method: hooks.TransferArchive, Path: member, SizeBytes: b.sizes[member]})
		return id
	}
	for _, it := range items {
		switch it.Type {
		case capabilities.ItemSite:
			s, ok := sites[it.Key]
			if !ok || s.from.data == "" {
				continue
			}
			from := keepArchive("web", s.from.dir, s.from.data)
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferArchive, Archive: from, Path: s.dir,
				Exclude: excludeOf(s, b.sites, chosen), SizeBytes: sizeOf(it, "files")})
		case capabilities.ItemMailbox:
			if it.Mailbox == nil {
				continue
			}
			local, domain, _ := strings.Cut(it.Mailbox.Address, "@")
			m := mails[domain]
			if m == nil || m.data == "" || b.excludes.mailKept(m.dir, local) {
				continue
			}
			from := keepArchive("mail", m.dir, m.data)
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "mail", Method: hooks.TransferArchive, Archive: from, Path: local, SizeBytes: sizeOf(it, "mail")})
		case capabilities.ItemDatabase:
			if it.Database == nil {
				continue
			}
			d := dbs[it.Database.Name]
			if d == nil || d.dump == "" {
				continue
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "dump", Method: hooks.TransferArchive, Path: d.dump, SizeBytes: sizeOf(it, "dump")})
		case capabilities.ItemCertificate:
			s, ok := sites[source.Key(capabilities.ItemSite, strings.TrimPrefix(it.Key, string(capabilities.ItemCertificate)+":"))]
			if !ok || s.cert == "" {
				continue
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "pem", Method: hooks.TransferArchive, Path: s.cert})
		}
	}
	return out, nil
}

func sizeOf(it capabilities.ArchiveItem, name string) int64 {
	d, _ := it.DataNamed(name)
	return d.SizeBytes
}

// Secrets implements source.SecretReader: mailboxes', database users' and
// FTP users' password hashes, as the backup keeps them, and certificates'
// keys.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	b, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	var keyFiles []string
	keyOf := map[string]string{}
	for _, it := range items {
		want[it.Key] = true
		if it.Type != capabilities.ItemCertificate {
			continue
		}
		domain := strings.TrimPrefix(it.Key, string(capabilities.ItemCertificate)+":")
		for _, w := range b.webs {
			if w.domain == domain {
				// The keys are held with the settings, within what a read
				// holds of them in all.
				f := "web/" + w.dir + "/" + b.panel + "/" + w.dir + ".key"
				if size, ok := b.sizes[f]; ok && size <= maxConf && b.held+size <= maxSettings {
					b.held += size
					keyFiles = append(keyFiles, f)
					keyOf[f] = it.Key
				}
			}
		}
	}
	var out []capabilities.ArchiveSecret
	add := func(key, name, value string) {
		if want[key] && value != "" {
			want[key] = false
			out = append(out, capabilities.ArchiveSecret{Item: key, Name: name, Value: value})
		}
	}
	for _, m := range b.mails {
		for _, a := range m.accounts {
			addr := strings.ToLower(strings.TrimSpace(a["ACCOUNT"])) + "@" + m.domain
			if h, err := source.PasswordHash(a["MD5"]); err == nil {
				add(source.Key(capabilities.ItemMailbox, addr), "passwordHash", h)
			}
		}
	}
	for _, d := range b.dbs {
		if h, ok := databaseHash(d.engine, d.conf["MD5"]); ok {
			add(source.Key(capabilities.ItemDatabaseUser, strings.TrimSpace(d.conf["DBUSER"])), "passwordHash", h)
		}
	}
	for _, w := range b.webs {
		for _, u := range ftpUsers(w) {
			add(source.Key(capabilities.ItemSFTPUser, u.login), "passwordHash", u.hash)
		}
	}
	if len(keyFiles) > 0 {
		keys, err := im.arc.ReadFiles(ctx, maxConf, keyFiles...)
		if err != nil {
			return nil, err
		}
		for _, f := range keyFiles {
			if data := keys[f]; HasPrivateKey(data) {
				add(keyOf[f], "key", string(data))
			}
		}
	}
	return out, nil
}
