package render

import (
	"os"
	"strings"
	"testing"
)

// What Racksail writes for Postfix passes the checks the agent writes it
// under; what would have root run, load or write something of the panel's
// choosing doesn't, in main.cf, in master.cf or in a hook's patch.
func TestPostfixFilesKeepRootsSettings(t *testing.T) {
	for _, name := range []string{"main.cf", "master.cf", "racksail-local.regexp", "racksail-own.cidr", "smtpd.conf", "local.conf", "mailstore.conf"} {
		content, err := os.ReadFile("testdata/postfix/" + name)
		if err != nil {
			t.Fatal(err)
		}
		rel := name
		if path := "sasl/" + name; name == "smtpd.conf" || name == "local.conf" || name == "mailstore.conf" {
			rel = path
		}
		if err := CheckPostfixFile(rel, content); err != nil {
			t.Errorf("Racksail's %s: %v", rel, err)
		}
	}
	s := Server{Hostname: "mail.example.com", Relay: &Relay{Host: "relay.example.net", Port: 587}}
	if err := CheckPostfixFile("main.cf", WriteMain(MainDoc(s))); err != nil {
		t.Errorf("Racksail's main.cf: %v", err)
	}
	if err := CheckPostfixFile("master.cf", WriteMaster(MasterDoc(s))); err != nil {
		t.Errorf("Racksail's master.cf: %v", err)
	}

	refused := map[string][2]string{
		"another daemon directory":   {"main.cf", "daemon_directory = /opt/racksail/x\n"},
		"a preloaded library":        {"main.cf", "myhostname = a\nimport_environment =\n  LD_PRELOAD=/srv/racksail/x.so\n"},
		"a debugger":                 {"main.cf", "debugger_command = /srv/racksail/x\n"},
		"another queue":              {"main.cf", "queue_directory = /etc\n"},
		"root's log file":            {"main.cf", "maillog_file = /etc/cron.d/racksail\n"},
		"the documentation's place":  {"main.cf", "readme_directory = /etc\n"},
		"deliveries as root":         {"main.cf", "virtual_minimum_uid = 0\n"},
		"a line that isn't settings": {"main.cf", "daemon_directory\n"},
		"a program elsewhere":        {"master.cf", "smtp inet n - n - - ../../../srv/racksail/x\n"},
		"an option":                  {"master.cf", "smtp inet n - n - - smtpd -o daemon_directory=/srv/racksail\n"},
		"an option on its own line":  {"master.cf", "smtp inet n - n - - smtpd\n  -o import_environment=LD_PRELOAD=/x.so\n"},
		"an option in braces":        {"master.cf", "smtp inet n - n - - smtpd -o { debugger_command = /x }\n"},
		"an option run together":     {"master.cf", "smtp inet n - n - - smtpd -omail_owner=root\n"},
		"a short service":            {"master.cf", "smtp inet n - n -\n"},
		"Postfix's map libraries":    {"dynamicmaps.cf", "evil /srv/racksail/evil.so dict_evil_open\n"},
		"what the postfix command":   {"postfix-files", "$daemon_directory/x:f:root:-:4755\n"},
		"a SASL file elsewhere":      {"sasl/../main.cf", ""},
		"a table of another name":    {"aliases", ""},

		// Commands master.cf names, run with a group that is as good as
		// root, on mail to a local address or on any connection.
		"local through pipe as the disk group": {"master.cf", "local unix - n n - - pipe flags=R user=nobody:disk argv=/usr/bin/dd if=/srv/racksail/x of=/dev/sda\n"},
		"a pipe with Docker's group": {"master.cf", "evil unix - n n - - pipe flags=R user=nobody:docker\n" +
			"  argv=/usr/bin/docker run --rm --privileged -v /:/h debian chroot /h sh /h/srv/racksail/x.sh\n"},
		"a spawn service":                           {"master.cf", "127.0.0.1:9999 inet n - n - - spawn user=nobody:disk argv=/bin/sh /srv/racksail/x.sh\n"},
		"Postfix's installer as root":               {"master.cf", "x unix - n n - - post-install command_directory=/srv/racksail set-permissions\n"},
		"Postfix's script":                          {"master.cf", "x unix - - n - - postfix-script\n"},
		"the master again":                          {"master.cf", "x unix - n n - - master\n"},
		"a daemon keeping root's rights":            {"master.cf", "smtp inet n n n - - smtpd\n"},
		"a debugger flag":                           {"master.cf", "smtp inet n - n - - smtpd -D\n"},
		"an argument of its own":                    {"master.cf", "smtp inet n - n - - smtpd flags=R\n"},
		"a protected option in braces run together": {"master.cf", "smtp inet n - n - - smtpd -o {daemon_directory=/srv/racksail}\n"},
		"braces left open":                          {"master.cf", "smtp inet n - n - - smtpd -o { daemon_directory = /srv/racksail\n"},
		"text after the braces":                     {"master.cf", "smtp inet n - n - - smtpd -o {smtpd_banner=a}b\n"},
		"an option without its value":               {"master.cf", "smtp inet n - n - - smtpd -o\n"},
		"an option without a setting":               {"master.cf", "smtp inet n - n - - smtpd -o -v\n"},
		"unpriv of its own":                         {"master.cf", "smtp inet n root n - - smtpd\n"},
		"a wakeup of its own":                       {"master.cf", "pickup unix n - n soon 1 pickup\n"},
		"a maxproc of its own":                      {"master.cf", "pickup unix n - n 60 all pickup\n"},
		"a service type of its own":                 {"master.cf", "smtp tcp n - n - - smtpd\n"},

		// Lookup tables whose libraries read settings that load modules,
		// opened by daemons as root, by local as root, or pieced together.
		"aliases from MySQL":             {"main.cf", "alias_maps = mysql:/etc/postfix/racksail-aliases.cf\n"},
		"MySQL behind the proxy":         {"main.cf", "smtpd_sender_login_maps = proxy:mysql:/etc/postfix/racksail-x.cf\n"},
		"LDAP in a list":                 {"main.cf", "virtual_alias_maps = hash:/etc/postfix/x,ldap:/etc/postfix/racksail-x.cf\n"},
		"SQLite in a restriction":        {"main.cf", "smtpd_client_restrictions = check_client_access sqlite:/srv/racksail/x.db\n"},
		"PostgreSQL in a union":          {"main.cf", "transport_maps = unionmap:{ hash:/etc/postfix/x, PGSQL:/etc/postfix/racksail-x.cf }\n"},
		"memcache with a backup table":   {"main.cf", "address_verify_map = memcache:/etc/postfix/racksail-x.cf\n"},
		"MongoDB as a service's option":  {"master.cf", "smtp inet n - n - - smtpd -o smtpd_sender_login_maps=mongodb:/etc/postfix/racksail-x.cf\n"},
		"a restriction class of MySQL":   {"main.cf", "smtpd_restriction_classes = evil\nevil = check_sender_access mysql:/etc/postfix/racksail-x.cf\n"},
		"a table pieced together":        {"main.cf", "part = my\nsmtpd_sender_login_maps = ${part}sql:/etc/postfix/racksail-x.cf\n"},
		"a table pieced from two values": {"main.cf", "transport_maps = $a$b\n"},
		"a reference with a fallback":    {"main.cf", "transport_maps = ${a?mysql}\n"},
		"a reference in braces":          {"master.cf", "smtp inet n - n - - smtpd -o { transport_maps = hash:$x }\n"},

		// Tables of files root keeps from the panel, which Postfix would
		// answer from as root: in where mail goes, in what clients are
		// told or in the password it signs in to a relay with.
		"relay passwords from the agent's state": {"main.cf", "smtp_sasl_password_maps = texthash:/var/lib/racksail-agent/cluster.json\n"},
		"aliases from the panel's files":         {"main.cf", "virtual_alias_maps = hash:/srv/racksail/aliases\n"},
		"a table that climbs out":                {"master.cf", "smtp inet n - n - - smtpd -o header_checks=regexp:/etc/postfix/../shadow\n"},
		"a table by a relative name":             {"main.cf", "transport_maps = hash:transport\n"},
		"a table of a file behind the proxy":     {"main.cf", "smtpd_sender_login_maps = proxy:texthash:/root/x\n"},
		"a file's table in a union":              {"main.cf", "transport_maps = unionmap:{hash:/etc/postfix/x, cidr:/etc/shadow}\n"},
		"a file's table in a restriction":        {"main.cf", "smtpd_client_restrictions = check_client_access cidr:/etc/racksail/x\n"},

		// Lines as Postfix reads them, not as Unicode or spaces alone would
		// have them.
		"a pinned setting continued":             {"main.cf", "alias_maps = hash:/etc/aliases\n\rx = y\n"},
		"a pinned setting with a space it keeps": {"main.cf", "alias_maps = hash:/etc/aliases\u00a0\n"},
		"a SASL name apart from its colon":       {"sasl/smtpd.conf", "pwcheck_method : saslauthd\n"},

		// Where local and virtual deliver and what they run, as root for
		// root's mail.
		"mail for root in its keys": {"main.cf", "home_mailbox = .ssh/authorized_keys\n"},
		"mailboxes in cron's place": {"main.cf", "mail_spool_directory = /etc/cron.d\n"},
		"a mailbox command":         {"main.cf", "mailbox_command = /srv/racksail/x\n"},
		"mailbox commands by user":  {"main.cf", "mailbox_command_maps = hash:/etc/postfix/x\n"},
		"forward files elsewhere":   {"main.cf", "forward_path = /srv/racksail/forward\n"},
		"a shell of its own":        {"main.cf", "local_command_shell = /srv/racksail/sh\n"},
		"mail to any file":          {"main.cf", "allow_mail_to_files = alias, forward, include\n"},
		"aliases of the panel's":    {"main.cf", "alias_maps = hash:/etc/aliases, regexp:/etc/postfix/racksail-local.regexp\n"},
		"newaliases elsewhere":      {"main.cf", "alias_database = hash:/etc/cron.d/x\n"},
		"local's option":            {"master.cf", "local unix - n n - - local -o home_mailbox=.ssh/authorized_keys\n"},
		"virtual's mailboxes":       {"main.cf", "virtual_mailbox_base = /\n"},
		"virtual's users":           {"main.cf", "virtual_uid_maps = static:1000\n"},
		"virtual's groups":          {"main.cf", "virtual_gid_maps = static:6\n"},
		"mailboxes owned by anyone": {"main.cf", "strict_mailbox_ownership = no\n"},
		"OpenSSL's settings":        {"main.cf", "tls_config_file = /srv/racksail/openssl.cnf\n"},
		"SASL's settings elsewhere": {"main.cf", "cyrus_sasl_config_path = /srv/racksail\n"},
		"a SASL name that's a path": {"master.cf", "smtp inet n - n - - smtpd -o smtpd_sasl_path=../../srv/racksail/x\n"},
		"another SASL":              {"main.cf", "smtpd_sasl_type = dovecot\n"},
		"a SASL plugin":             {"sasl/smtpd.conf", "pwcheck_method: auxprop\nauxprop_plugin: sql\nsql_engine: mysql\n"},
		"a SASL setting of its own": {"sasl/smtpd.conf", "pwcheck_method: saslauthd\nldapdb_rc: /srv/racksail/ldaprc\n"},
		"a SASL line read as two":   {"sasl/smtpd.conf", strings.Repeat(" ", 4090) + "pwcheck_method: saslauthd\n"},
		"a table's settings file":   {"racksail-aliases.cf", "option_file = /srv/racksail/x.cnf\n"},
		"a table in another format": {"racksail-x.db", ""},
	}
	for name, f := range refused {
		if err := CheckPostfixFile(f[0], []byte(f[1])); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	// What hooks may well do keeps working: other daemons Postfix ships,
	// such as postscreen in front of port 25, other tables, settings
	// named on their own and options in braces.
	accepted := map[string][2]string{
		"postscreen": {"master.cf", "smtp inet n - n - 1 postscreen\nsmtpd pass - - n - - smtpd\n" +
			"dnsblog unix - - n - 0 dnsblog\ntlsproxy unix - - n - 0 tlsproxy -v\n"},
		"a banner in braces":          {"master.cf", "submission inet n - n - - smtpd\n  -o { smtpd_banner = $myhostname ESMTP }\n  -o syslog_name=postfix/submission\n"},
		"local and virtual as root":   {"master.cf", "local unix - n n - - local\nvirtual unix - n n - - virtual\n"},
		"a blocklist and a table":     {"main.cf", "smtpd_client_restrictions = check_client_access cidr:/etc/postfix/racksail-own.cidr, reject_rbl_client zen.spamhaus.org\n"},
		"settings named on their own": {"main.cf", "myorigin = $myhostname\nsmtpd_banner = ${myhostname} ESMTP $(mail_name)\n"},
		"tables of every safe kind": {"main.cf", "transport_maps = hash:/etc/postfix/transport, texthash:/etc/postfix/x, pcre:/etc/postfix/racksail-x.pcre, " +
			"proxy:unix:passwd.byname, inline:{ example.com=smtp: }, socketmap:unix:/run/x.sock:name, static:smtp:\n"},
		"a transport of its own":    {"main.cf", "default_transport = smtp-mail1\n"},
		"a table of Racksail's":     {"racksail-senders.pcre", "/^/ OK\n"},
		"a cache in Postfix's data": {"main.cf", "smtpd_tls_session_cache_database = btree:/var/lib/postfix/smtpd_scache\n"},
		"rules in braces":           {"main.cf", "smtpd_helo_restrictions = check_helo_access pcre:{ {/^localhost/ REJECT} }\n"},
		"root's aliases":            {"main.cf", "alias_maps = hash:/etc/aliases\nalias_database = hash:/etc/aliases\n"},
	}
	for name, f := range accepted {
		if err := CheckPostfixFile(f[0], []byte(f[1])); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A hook's patch is held to the same, before the plan is made.
	if err := CheckMain(Patched{"myhostname": "a", "daemon_directory": "/srv/racksail"}); err == nil {
		t.Error("a hook moved Postfix's daemons")
	}
	if err := CheckMain(Patched{"readme_directory": false}); err != nil {
		t.Errorf("main.cf as Racksail has it: %v", err)
	}
	for name, patch := range map[string]Patched{
		"aliases from MySQL":     {"alias_maps": "mysql:/etc/postfix/racksail-aliases.cf"},
		"mail for root's keys":   {"home_mailbox": ".ssh/authorized_keys"},
		"a table pieced":         {"part": "my", "transport_maps": "${part}sql:/x"},
		"a table of root's file": {"smtp_sasl_password_maps": "texthash:/var/lib/racksail-agent/cluster.json"},
		"a table after a space":  {"virtual_alias_maps": "cidr:/etc/postfix/x\u00a0texthash:/etc/shadow"},
	} {
		if err := CheckMain(patch); err == nil {
			t.Errorf("a hook's patch with %s was accepted", name)
		}
	}
	master := MasterDoc(s)
	if err := CheckMaster(master); err != nil {
		t.Fatalf("master.cf as Racksail has it: %v", err)
	}
	services := master["services"].(Patched)
	services["evil/unix"] = Patched{"private": "-", "unpriv": "n", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "../../srv/racksail/x", "options": map[string]any{}}
	if err := CheckMaster(master); err == nil {
		t.Error("a hook added a service that runs a program of its own")
	}
	services["evil/unix"] = Patched{"private": "-", "unpriv": "-", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "smtp", "options": map[string]any{"import_environment": "LD_PRELOAD=/x.so"}}
	if err := CheckMaster(master); err == nil {
		t.Error("a hook set a service's environment")
	}
	services["evil/unix"] = Patched{"private": "-", "unpriv": "n", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "pipe flags=R user=nobody:disk argv=/bin/sh /srv/racksail/x.sh", "options": map[string]any{}}
	if err := CheckMaster(master); err == nil {
		t.Error("a hook added a pipe service")
	}
	services["evil/unix"] = Patched{"private": "-", "unpriv": "n", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "smtp", "options": map[string]any{}}
	if err := CheckMaster(master); err == nil {
		t.Error("a hook kept root's rights for a daemon that drops them")
	}
	services["evil/unix"] = Patched{"private": "-", "unpriv": "-", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "smtp", "options": map[string]any{"smtp_tls_policy_maps": "ldap:/etc/postfix/racksail-x.cf"}}
	if err := CheckMaster(master); err == nil {
		t.Error("a hook had a service open an LDAP table")
	}
	services["evil/unix"] = Patched{"private": "-", "unpriv": "-", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "smtp -o { daemon_directory = /x }", "options": map[string]any{}}
	if err := CheckMaster(master); err == nil {
		t.Error("a hook put a protected setting in the command's braces")
	}
	services["evil/unix"] = Patched{"private": "-", "unpriv": "-", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "smtp", "options": map[string]any{"syslog_name": "postfix/evil"}}
	if err := CheckMaster(master); err != nil {
		t.Errorf("a hook's transport of its own: %v", err)
	}
}
