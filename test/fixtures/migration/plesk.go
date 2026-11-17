package migration

import (
	"embed"
	"io/fs"
)

//go:embed all:plesk
var plesk embed.FS

// Plesk is a Plesk Obsidian server on Ubuntu with two subscriptions:
// example.com, Jane Doe's on the Starter plan, with a WordPress site, an
// additional domain, a subdomain, a domain alias, MySQL databases beside a
// PostgreSQL one, mail accounts with a forwarder, an alias, an automatic
// reply and a catch-all address, DNS zones, a certificate, scheduled tasks
// and FTP users; and example.net, the administrator's, with a static site,
// a forwarding domain and a mailbox whose password can't be carried over.
// What its database answers is under mysql/, by the query's name, and what
// the plesk command prints under commands/; mail passwords Plesk keeps
// encrypted are encrypted with files/etc/psa/private/secret_key.
func Plesk() fs.FS {
	f, err := fs.Sub(plesk, "plesk")
	if err != nil {
		panic(err)
	}
	return f
}
