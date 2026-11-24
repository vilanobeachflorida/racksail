// Package migration holds synthetic servers that migrations import from:
// a CentOS Web Panel server, a plain Debian web server and an Unraid
// server, each a tree of files under files/, the answers its MariaDB gives
// the queries the importers make under mysql/, by the query's name, the
// dumps it makes under dumps/, by database, and source.json, which says how
// it is signed in to and what else it answers, its certificates included,
// which are made with their keys when a test loads the server, and panels'
// backups, such as HestiaCP's and VestaCP's, which are built in code. The
// migration module's tests serve them. Everything here is made up: the
// domains are reserved for examples and the addresses for documentation.
package migration

import (
	"embed"
	"io/fs"
)

//go:embed all:cwp all:generic
var servers embed.FS

func sub(dir string) fs.FS {
	f, err := fs.Sub(servers, dir)
	if err != nil {
		panic(err)
	}
	return f
}

// CWP is a CentOS Web Panel server with three accounts: acme, with a
// WordPress site, an addon domain, a subdomain whose .htaccess needs
// Apache, databases, mail, DNS zones, a certificate, cron jobs and an FTP
// user; bluebird, on a smaller plan, with a mailbox whose password hash
// can't be carried over; and Old_User, whose name isn't a slug here.
func CWP() fs.FS { return sub("cwp") }

// Generic is a Debian server with a Laravel app and a static blog under
// /var/www, two MariaDB databases and a mailbox on its IMAP server.
func Generic() fs.FS { return sub("generic") }
