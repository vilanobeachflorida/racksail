package migration

import (
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// The software copies need goes by the transfers the source answered with
// at its scan, whatever its reach: a source read over SSH or from an
// upload whose importer answers with a download gets curl, and one whose
// download pins its own certificate gets openssl, though its settings pin
// none.
func TestSyncSoftware(t *testing.T) {
	ssh := &hooks.SSHEndpoint{Host: "old.example.com", User: "root", HostKey: "SHA256:" + strings.Repeat("A", 43), Password: "ssh.password"}
	pinned := &hooks.HTTPEndpoint{URL: "https://old.example.com:2087/backup.tar.gz", CertSHA256: strings.Repeat("ab", 32)}
	for name, c := range map[string]struct {
		transfers []hooks.ImportTransfer
		want      []string
	}{
		"nothing to install":    {[]hooks.ImportTransfer{{Method: hooks.TransferArchive, Path: "x"}, {Method: hooks.TransferMounted, Path: "mounted/x"}}, nil},
		"rsync with a password": {[]hooks.ImportTransfer{{Method: hooks.TransferRsync, SSH: ssh}}, []string{"rsync", "sshpass"}},
		"mail over IMAP":        {[]hooks.ImportTransfer{{Method: hooks.TransferIMAP, IMAP: &hooks.IMAPEndpoint{Host: "mail.example.com", Username: "jo"}}}, []string{"isync", "openssl"}},
		"a pinned download":     {[]hooks.ImportTransfer{{ID: "backup", Method: hooks.TransferDownload, HTTP: pinned}}, []string{"curl", "openssl"}},
		"a plain download":      {[]hooks.ImportTransfer{{Method: hooks.TransferDownload, HTTP: &hooks.HTTPEndpoint{URL: "https://old.example.com/x"}}}, []string{"curl"}},
	} {
		if got := transferSoftware(c.transfers); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}

	// The generic source over SSH, signed in with a key, whose importer
	// answered with a download at the scan.
	overSSH := MigrationSpec{Source: "ssh", Settings: source.Settings{SSH: &source.SSHSettings{Host: "old.example.com", User: "root", Key: "ref"}}}
	if got := syncSoftware(overSSH, MigrationStatus{}); !slices.Equal(got, []string{"rsync"}) {
		t.Errorf("before a scan: %v", got)
	}
	if got := syncSoftware(overSSH, MigrationStatus{Software: []string{"curl"}}); !slices.Equal(got, []string{"curl", "rsync"}) {
		t.Errorf("with a download at the scan: %v", got)
	}
	// An API whose settings pin no certificate, with a download that pins
	// its own.
	api := MigrationSpec{Source: archiveSource, Settings: source.Settings{Reach: source.ReachAPI, API: &source.APISettings{URL: "https://old.example.com/api/"}}}
	if got := syncSoftware(api, MigrationStatus{Software: transferSoftware([]hooks.ImportTransfer{{Method: hooks.TransferDownload, HTTP: pinned}})}); !slices.Contains(got, "openssl") {
		t.Errorf("a pinned download through an API: %v", got)
	}
	// Only the software the manifest names for copies is installed.
	if got := syncSoftware(overSSH, MigrationStatus{Software: []string{"curl", "nmap"}}); slices.Contains(got, "nmap") {
		t.Errorf("software the manifest doesn't name: %v", got)
	}
}
