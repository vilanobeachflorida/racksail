package all

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/backups"
)

// Configuration a root service reads to decide what it runs is no write
// root, whichever module manages the service: the agent's general file
// operations reach none of it, so a compromised panel can't have a root
// service run something of its own. Each module's own operations write
// such files from typed input they check.
func TestRootServicesConfigurationIsNoWriteRoot(t *testing.T) {
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		// Postfix's master runs as root and starts what master.cf names.
		"/etc/postfix/main.cf", "/etc/postfix/master.cf", "/etc/postfix/postfix-script", "/etc/postfix/sasl/smtpd.conf",
		// Cyrus's master runs START and binds its services as root.
		"/etc/imapd.conf", "/etc/cyrus.conf",
		// Roundcube's package runs its update script as root on upgrades,
		// which loads config.inc.php and the plugins it turns on, and links
		// its Apache and lighttpd settings into theirs.
		"/etc/roundcube/config.inc.php", "/etc/roundcube/apache.conf", "/etc/roundcube/lighttpd.conf",
		"/usr/share/roundcube/plugins/jqueryui/jqueryui.php", "/usr/share/roundcube/plugins/racksail/racksail.php",
		"/usr/share/roundcube/plugins/filesystem_attachments/filesystem_attachments.php", "/usr/share/roundcube/program/include/clisetup.php",
		// Docker Engine and Podman run as root what their settings name.
		"/etc/docker/daemon.json", "/etc/docker/racksail-runtime",
		"/etc/containers/containers.conf", "/etc/containers/containers.conf.d/racksail.conf", "/etc/containers/registries.conf.d/racksail.conf",
		// Samba's smbd and Apache's master run as root.
		"/etc/samba/smb.conf", "/etc/apache2/apache2.conf", "/etc/apache2/racksail-webdav/httpd.conf",
		// pg_createcluster makes the directories createcluster.d names.
		"/etc/postgresql-common/createcluster.conf", "/etc/postgresql-common/createcluster.d/50-racksail.conf",
		// clamd and freshclam start as root.
		"/etc/clamav/clamd.conf", "/etc/clamav/freshclam.conf",
		// SnapRAID's syncs, scrubs and rebuilds write the parity and
		// content files their configuration names, as root; mdadm
		// assembles what its configuration names and smartd runs its
		// mail program, both as root.
		system.SnapraidConfigPath("media"), system.MDConfigPath("tank"), system.SmartdConfigFile,
		// systemd reads a run of restic's environment file as root, and
		// restic runs what it names.
		backups.RunDir + "/racksail-backup-list-usb-0a1b2c3d/env",
		// What systemd, cron, sudo and sshd run as root.
		"/etc/systemd/system/racksail.service", "/etc/systemd/system/racksail.service.d/racksail.conf",
		"/etc/cron.d/racksail", "/etc/sudoers.d/racksail", "/etc/ssh/sshd_config.d/racksail.conf",
		"/etc/apt/apt.conf.d/99racksail", "/etc/ld.so.preload",
	} {
		if err := agent.CheckWrite(p); err == nil {
			t.Errorf("the agent's file operations may write %s", p)
		}
		// Nor may they remove the file and link its name to another file
		// beside it, as a link to a table of Racksail's in the same
		// directory once made root's Postfix read the panel's settings.
		for _, in := range []agent.Input{
			agent.RemovePathInput{Path: p},
			agent.EnsureSymlinkInput{Path: p, Target: "racksail-settings.texthash"},
			agent.EnsureDirInput{Path: p, Mode: 0o755},
		} {
			if err := in.Validate(); err == nil {
				t.Errorf("the agent's file operations take %T for %s", in, p)
			}
		}
	}
}
