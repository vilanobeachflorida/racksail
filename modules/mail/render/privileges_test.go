package render

import (
	"bytes"
	"maps"
	"strings"
	"testing"
)

// Postfix's master runs as root and starts what master.cf names from the
// directories main.cf names, so no setting that decides what runs as root
// or as whom passes, in main.cf or as a service's option, and no service
// starts anything but Postfix's own daemons.
func TestPostfixRootStaysPostfixs(t *testing.T) {
	for name, value := range map[string]string{
		"daemon_directory":             "/opt/racksail/x",
		"command_directory":            "/opt/racksail/x",
		"meta_directory":               "/opt/racksail/x",
		"shlib_directory":              "/opt/racksail/x",
		"queue_directory":              "/opt/racksail/x",
		"config_directory":             "/opt/racksail/x",
		"mail_spool_directory":         "/etc/cron.d",
		"process_id_directory":         "../../etc",
		"alternate_config_directories": "/opt/racksail/x",
		"readme_directory":             "/etc",
		"sendmail_path":                "/opt/racksail/x/sendmail",
		"openssl_path":                 "/opt/racksail/x/openssl",
		"forward_path":                 "/opt/racksail/x/.forward",
		"cyrus_sasl_config_path":       "/opt/racksail/x",
		"smtpd_sasl_path":              "/opt/racksail/x/auth",
		"import_environment":           "LD_PRELOAD=/opt/racksail/x/evil.so",
		"export_environment":           "LD_PRELOAD=/opt/racksail/x/evil.so",
		"debugger_command":             "/opt/racksail/x/evil",
		"mailbox_command":              "/opt/racksail/x/evil",
		"allow_mail_to_commands":       "alias,forward,include",
		"mail_owner":                   "root",
		"setgid_group":                 "root",
		"default_privs":                "root",
		"home_mailbox":                 "../etc/cron.d/racksail",
		"virtual_uid_maps":             "static:0",
		"virtual_minimum_uid":          "0",
		"virtual_mailbox_base":         "/",
		"alias_maps":                   "inline:{root=|/opt/racksail/x/evil}",
		"maillog_file":                 "/etc/cron.d/racksail",
		"maillog_file_compressor":      "/opt/racksail/x/evil",
		"multi_instance_wrapper":       "/opt/racksail/x/evil",
		"tls_config_file":              "/opt/racksail/x/openssl.cnf",
	} {
		doc := MainDoc(server())
		doc[name] = value
		if err := CheckMain(doc); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("main.cf takes %s = %s: %v", name, value, err)
		}
		master := MasterDoc(server())
		services := master["services"].(Patched)
		smtp := services["smtp/unix"].(Patched)
		opts := maps.Clone(smtp["options"].(Patched))
		opts[name] = value
		smtp["options"] = opts
		if err := CheckMaster(master); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("master.cf takes -o %s=%s: %v", name, value, err)
		}
	}
	// Settings that only look like those pass.
	doc := MainDoc(server())
	doc["disable_vrfy_command"] = true
	doc["smtpd_forbidden_commands"] = "CONNECT GET POST"
	doc["smtpd_tls_mandatory_ciphers"] = "high"
	if err := CheckMain(doc); err != nil {
		t.Errorf("main.cf refuses ordinary settings: %v", err)
	}

	for what, change := range map[string]func(s Patched){
		"pipe":                 func(s Patched) { s["command"] = "pipe flags=Rq user=root argv=/opt/racksail/x/evil" },
		"spawn":                func(s Patched) { s["command"] = "spawn" },
		"a path":               func(s Patched) { s["command"] = "../../../../opt/racksail/x/evil" },
		"an absolute path":     func(s Patched) { s["command"] = "/usr/bin/sh" },
		"the debugger":         func(s Patched) { s["command"] = "smtp -D" },
		"an option as an arg":  func(s Patched) { s["command"] = "smtp -o daemon_directory=/opt/racksail/x" },
		"root's privileges":    func(s Patched) { s["unpriv"] = "n" },
		"a flag that isn't":    func(s Patched) { s["chroot"] = "maybe" },
		"a wakeup that isn't":  func(s Patched) { s["wakeup"] = "soon" },
		"a maxproc that isn't": func(s Patched) { s["maxproc"] = "many" },
	} {
		master := MasterDoc(server())
		services := master["services"].(Patched)
		smtp := maps.Clone(services["smtp/unix"].(Patched))
		change(smtp)
		services["smtp/unix"] = smtp
		if err := CheckMaster(master); err == nil || !strings.Contains(err.Error(), "smtp/unix") {
			t.Errorf("master.cf takes a service with %s: %v", what, err)
		}
	}
	// local keeps root's privileges, as in Postfix's own master.cf, and a
	// daemon may log more.
	master := MasterDoc(server())
	services := master["services"].(Patched)
	smtp := maps.Clone(services["smtp/unix"].(Patched))
	smtp["command"] = "smtp -v -v"
	services["smtp/unix"] = smtp
	if err := CheckMaster(master); err != nil {
		t.Errorf("master.cf refuses Postfix's own: %v", err)
	}
}

// verify(8), postscreen(8) and tlsmgr(8) open their caches, making them if
// need be, and tlsmgr(8) writes its random state, as root, so those stay
// files of Postfix's data directory: anywhere else a .db or .lmdb file, or
// any file, would be made or overwritten as root.
func TestPostfixCachesStayInItsDataDirectory(t *testing.T) {
	for name, value := range map[string]string{
		"address_verify_map":               "btree:/etc/cron.d/racksail",
		"postscreen_cache_map":             "lmdb:/root/.ssh/authorized_keys",
		"smtpd_tls_session_cache_database": "btree:$data_directory/../../../etc/racksail",
		"smtp_tls_session_cache_database":  "btree:$queue_directory/smtp_scache",
		"lmtp_tls_session_cache_database":  "hash:${config_directory}/lmtp_scache",
		"smtp_sasl_auth_cache_name":        "proxy:btree:/etc/sasl_auth_cache",
		"address_verify_cache_map":         "btree:$data_directory/$evil",
		"postscreen_dnsbl_cache_map":       "pipemap:{btree:$data_directory/a,btree:/etc/b}",
		"tls_random_exchange_name":         "/etc/racksail/prng_exch",
	} {
		doc := MainDoc(server())
		doc[name] = value
		if err := CheckMain(doc); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("main.cf takes %s = %s: %v", name, value, err)
		}
		master := MasterDoc(server())
		services := master["services"].(Patched)
		smtp := services["smtp/unix"].(Patched)
		opts := maps.Clone(smtp["options"].(Patched))
		opts[name] = value
		smtp["options"] = opts
		if err := CheckMaster(master); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("master.cf takes -o %s=%s: %v", name, value, err)
		}
	}
	// Postfix's own defaults, and the caches turned off, pass.
	doc := MainDoc(server())
	for name, value := range map[string]string{
		"address_verify_map":               "btree:$data_directory/verify_cache",
		"postscreen_cache_map":             "$default_cache_db_type:$data_directory/postscreen_cache",
		"smtpd_tls_session_cache_database": "btree:${data_directory}/smtpd_scache",
		"smtp_tls_session_cache_database":  "lmdb:$(data_directory)/smtp_scache",
		"smtp_sasl_auth_cache_name":        "proxy:btree:$data_directory/smtp_sasl_auth_cache",
		"lmtp_tls_session_cache_database":  "",
		"tls_random_exchange_name":         "${data_directory}/prng_exch",
	} {
		doc[name] = value
	}
	if err := CheckMain(doc); err != nil {
		t.Errorf("main.cf refuses Postfix's own caches: %v", err)
	}
}

// The agent writes Postfix's files from the settings and services the
// documents hold, byte for byte as from the documents.
func TestPostfixSettingsWriteTheSame(t *testing.T) {
	main := MainDoc(server())
	if got, want := WriteMain(MainOf(MainSettings(main))), WriteMain(main); !bytes.Equal(got, want) {
		t.Errorf("main.cf from its settings:\n%s\nwant:\n%s", got, want)
	}
	master := MasterDoc(server())
	if got, want := WriteMaster(MasterOf(MasterServices(master))), WriteMaster(master); !bytes.Equal(got, want) {
		t.Errorf("master.cf from its services:\n%s\nwant:\n%s", got, want)
	}
	if err := CheckMaster(MasterOf(MasterServices(master))); err != nil {
		t.Error(err)
	}
}

// Cyrus's master runs as root until it has bound its services, so no
// setting of imapd.conf decides as whom Cyrus runs, where its master
// writes as it starts or which programs it runs, for Cyrus or for one
// service, and cyrus.conf runs only Cyrus's own programs, reading no other
// imapd.conf, with START recovering Cyrus's databases alone and services
// listening on the network or in the mail module's spool.
func TestCyrusRootStaysCyruss(t *testing.T) {
	for name, value := range map[string]string{
		"cyrus_user":           "root",
		"imap_cyrus_user":      "root",
		"cyrus_group":          "root",
		"master_pid_file":      "/etc/cron.d/racksail",
		"master_ready_file":    "/etc/cron.d/racksail",
		"debug_command":        "/srv/racksail/x/evil %s %d %d",
		"imapd_debug_command":  "/srv/racksail/x/evil",
		"annotation_callout":   "/srv/racksail/x/evil",
		"notify_external":      "/srv/racksail/x/evil",
		"lmtp_notify_external": "/srv/racksail/x/evil",
		"@include":             "/srv/racksail/x/imapd.conf",
		"servername":           "mail.example.net\ncyrus_user: root",
	} {
		doc := IMAPDDoc(server())
		doc[name] = value
		if CheckIMAPD(doc) == nil {
			t.Errorf("imapd.conf took %s = %q", name, value)
		}
	}
	for what, change := range map[string]func(doc Patched){
		"a start of another program": func(doc Patched) { doc["start"] = Patched{"recover": Patched{"cmd": "squatter"}} },
		"recovery with more":         func(doc Patched) { doc["start"] = Patched{"recover": Patched{"cmd": "ctl_cyrusdb -r -x"}} },
		"a section of no one's":      func(doc Patched) { doc["evil"] = Patched{"x": Patched{"cmd": "imapd"}} },
		"a program by path": func(doc Patched) {
			doc["services"].(Patched)["imap"] = Patched{"cmd": "/srv/racksail/x/imapd", "listen": "imap"}
		},
		"another imapd.conf": func(doc Patched) {
			doc["services"].(Patched)["imap"] = Patched{"cmd": "imapd -C /srv/racksail/x/imapd.conf", "listen": "imap"}
		},
		"another imapd.conf among flags": func(doc Patched) {
			doc["services"].(Patched)["imap"] = Patched{"cmd": "imapd -sC x", "listen": "imap"}
		},
		"an argument that's a path": func(doc Patched) {
			doc["events"].(Patched)["tlsprune"] = Patched{"cmd": "tls_prune /srv/racksail/x", "at": "0400"}
		},
		"a socket outside the spool": func(doc Patched) {
			doc["services"].(Patched)["lmtpunix"] = Patched{"cmd": "lmtpd", "listen": "/etc/shadow"}
		},
		"a socket climbing out of the spool": func(doc Patched) {
			doc["services"].(Patched)["lmtpunix"] = Patched{"cmd": "lmtpd", "listen": SpoolDir + "/lmtp/../../../etc/shadow"}
		},
		"a setting entries don't have": func(doc Patched) {
			doc["services"].(Patched)["imap"] = Patched{"cmd": "imapd", "listen": "imap", "env": "LD_PRELOAD=/x.so"}
		},
		"a value that isn't one": func(doc Patched) {
			doc["services"].(Patched)["imap"] = Patched{"cmd": "imapd", "listen": "imap", "maxchild": "1 listen=/etc/shadow"}
		},
		"an event at no time": func(doc Patched) {
			doc["events"].(Patched)["tlsprune"] = Patched{"cmd": "tls_prune", "at": "2500"}
		},
	} {
		doc := CyrusDoc(server())
		change(doc)
		if CheckCyrus(doc) == nil {
			t.Errorf("cyrus.conf took %s", what)
		}
	}
	// What the module renders passes, also with a service listening on a
	// socket of its own in the spool.
	doc := CyrusDoc(server())
	doc["services"].(Patched)["lmtpother"] = Patched{"cmd": "lmtpd -a", "listen": LMTPDir + "/other.sock", "proto": "tcp", "babysit": "yes"}
	if err := CheckCyrus(doc); err != nil {
		t.Error(err)
	}
}

// The agent takes imapd.conf and cyrus.conf as settings and entries, and
// writes what the module would have written from its documents.
func TestCyrusDocumentsRoundTrip(t *testing.T) {
	imapd := WithCyrusSenders(IMAPDDoc(server()), "sieve-s3cret", "jmap-s3cret")
	if got, want := WriteIMAPD(IMAPDOf(IMAPDSettings(imapd))), WriteIMAPD(imapd); !bytes.Equal(got, want) {
		t.Errorf("imapd.conf from its settings =\n%s\nwant\n%s", got, want)
	}
	cyrus := CyrusDoc(server())
	if got, want := WriteCyrus(CyrusOf(CyrusEntries(cyrus))), WriteCyrus(cyrus); !bytes.Equal(got, want) {
		t.Errorf("cyrus.conf from its entries =\n%s\nwant\n%s", got, want)
	}
	if err := CheckCyrus(CyrusOf(CyrusEntries(cyrus))); err != nil {
		t.Error(err)
	}
}
