package remote

import "testing"

// Plesk's command reads only as the Plesk source runs it: its version, its
// PHP handlers and statements that select, through plesk db, and dumps of
// one database.
func TestPleskReadsOnly(t *testing.T) {
	for _, argv := range [][]string{
		{"/usr/sbin/plesk", "version"},
		{"/usr/sbin/plesk", "bin", "php_handler", "--list"},
		{"/usr/sbin/plesk", "db", "-B", "-N", "-e", "SELECT d.id, d.name FROM domains d ORDER BY d.name"},
	} {
		if err := checkRead(argv); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
	for _, argv := range [][]string{
		{"/usr/sbin/plesk", "db", "-B", "-N", "-e", "DELETE FROM domains"},
		{"/usr/sbin/plesk", "db", "-B", "-N", "-e", "SELECT 1; DROP DATABASE psa"},
		{"/usr/sbin/plesk", "db", "-e", "SELECT 1"},
		{"/usr/sbin/plesk", "db", "dump", "psa"},
		{"/usr/sbin/plesk", "bin", "domain", "--remove", "example.com"},
		{"/usr/sbin/plesk", "bin", "php_handler", "--remove", "-id", "x"},
		{"/usr/sbin/plesk", "repair", "all", "-y"},
		{"/usr/sbin/plesk", "login"},
		{"/usr/local/bin/plesk", "version"},
	} {
		if err := checkRead(argv); err == nil {
			t.Errorf("%q was let through", argv)
		}
	}
	// A dump of one database takes mysqldump's options that keep it to one
	// transaction and to its output, after the database's name, where
	// Plesk's reference puts them.
	for _, argv := range [][]string{
		{"/usr/sbin/plesk", "db", "dump", "wp_example"},
		append([]string{"/usr/sbin/plesk", "db", "dump", "wp_example"}, pleskDumpOptions...),
		{"/usr/sbin/plesk", "db", "dump", "blog_example", "--routines", "--single-transaction"},
	} {
		if err := checkDump(argv); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
	for _, argv := range [][]string{
		{"/usr/sbin/plesk", "db", "dump", "--result-file=/etc/passwd"},
		{"/usr/sbin/plesk", "db", "dump", "wp_example", "--result-file=/etc/passwd"},
		{"/usr/sbin/plesk", "db", "dump", "wp_example", "-r", "/etc/passwd"},
		{"/usr/sbin/plesk", "db", "dump", "wp_example", "--tab=/tmp"},
		{"/usr/sbin/plesk", "db", "dump", "wp_example", "--defaults-extra-file=/root/.my.cnf"},
		{"/usr/sbin/plesk", "db", "dump", "wp_example", "--all-databases"},
		{"/usr/sbin/plesk", "db", "dump", "wp_example", "--databases", "psa"},
		{"/usr/sbin/plesk", "db", "dump", "wp_example", "--routines", "--routines"},
		{"/usr/sbin/plesk", "db", "dump", "--routines", "wp_example"},
		{"/usr/sbin/plesk", "db", "dump", "--quick"},
		{"/usr/sbin/plesk", "db", "dump"},
		{"/usr/sbin/plesk", "db", "dump", "a", "b"},
		{"/usr/sbin/plesk", "db", "-B", "-N", "-e", "SELECT pvt_key FROM certificates"},
		{"/usr/sbin/plesk", "bin", "certificate", "--remove", "x"},
	} {
		if err := checkDump(argv); err == nil {
			t.Errorf("the dump %q was let through", argv)
		}
	}
}
