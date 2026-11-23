package migration

import (
	"embed"
	"io/fs"
)

//go:embed all:plesk
var plesk embed.FS

// Plesk is a Plesk Obsidian server on Ubuntu with three subscriptions:
// example.com, Jane Doe's on the Starter plan, with a WordPress site, an
// additional domain, a subdomain, a domain alias, MySQL databases with a
// user of each, one of all of them and one whose password Plesk doesn't
// keep, beside a PostgreSQL database with two users, mail accounts with a
// forwarder, a mailbox that forwards too, an alias, an automatic reply and
// a catch-all address, DNS zones, certificates, scheduled tasks and FTP
// users; example.info, hers too, for mail alone, without hosting; and
// example.net, the administrator's, with a static site, a forwarding
// domain, a locked system user and a mailbox whose password can't be
// carried over. What its databases answer is under mysql/, by the query's
// name, and what the plesk command prints under commands/; passwords Plesk
// keeps encrypted are encrypted with files/etc/psa/private/secret_key.
func Plesk() fs.FS {
	f, err := fs.Sub(plesk, "plesk")
	if err != nil {
		panic(err)
	}
	return f
}
