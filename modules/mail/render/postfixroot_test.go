package render

import (
	"os"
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
	}
	for name, f := range refused {
		if err := CheckPostfixFile(f[0], []byte(f[1])); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	// A hook's patch is held to the same, before the plan is made.
	if err := CheckMain(Patched{"myhostname": "a", "daemon_directory": "/srv/racksail"}); err == nil {
		t.Error("a hook moved Postfix's daemons")
	}
	if err := CheckMain(Patched{"readme_directory": false}); err != nil {
		t.Errorf("main.cf as Racksail has it: %v", err)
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
}
