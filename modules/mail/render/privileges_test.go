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
