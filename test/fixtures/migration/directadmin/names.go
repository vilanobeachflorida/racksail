package directadmin

// SiteNames are domains, in the order their sites are imported into an
// account, with the names the web module gives the sites: the domain's
// first label but www, in lowercase letters, digits and hyphens, made
// unique with a number. The DirectAdmin importer names the folders of FTP
// users kept to a site's files by them, and the web module's tests check
// the names it gives against these, so the two can't drift apart.
var SiteNames = []struct{ Domain, Name string }{
	{"example.com", "example"},
	{"www.example.net", "example-2"},
	{"blog.example.com", "blog"},
	{"1shop.example", "site-1shop"},
	{"a-rather-long-subdomain-name-x.example", "a-rather-long-subdomain-name"},
	{"abcdefghijklmnopqrstuvwxyz0-123.example", "abcdefghijklmnopqrstuvwxyz0"},
	{"example.org", "example-3"},
}

// SFTPNames are FTP logins of other panels, in the order they are imported
// into an account, with the names the files module gives the SFTP users
// they become, which sign in after the account's name and a dash: the
// login before its @, in the characters a login takes, up to 15 of them,
// made unique with a number. The DirectAdmin importer says what each FTP
// user signs in as by them, and the files module's tests check the names
// it gives against these.
var SFTPNames = []struct{ Login, Name string }{
	{"designer@example.com", "designer"},
	{"designer@acme.example", "designer2"},
	{"web.master@example.com", "web-master"},
	{"user+tag@example.com", "user-tag"},
	{"shell@example.com", "user"},
	{"user@example.com", "user2"},
	{"a-very-long-ftp-login@example.com", "a-very-long-ftp"},
	{"a-very-long-ftp-user@example.com", "a-very-long-ft2"},
}
