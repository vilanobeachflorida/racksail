package installer

import (
	"encoding/json"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

const restoreAnswers = `
format: 1
mode: restore
hostname: web1.example.test
network: {mode: dhcp}
disks: {layout: single, devices: [/dev/vda], confirmWipe: true}
account: {username: admin, sshKeys: ["` + testKey + `"]}
restore:
  destination: {type: s3, s3: {endpoint: s3.amazonaws.com, bucket: acme-backups, prefix: web1, accessKeyId: AKIAEXAMPLE}}
  secrets: {s3.secretAccessKey: wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY}
  key: "ABCD-EFGH-IJKL-MNOP-QRST-UVWX"
`

func TestRestorePlansAHandover(t *testing.T) {
	a, err := ParseAnswers([]byte(restoreAnswers))
	if err != nil {
		t.Fatal(err)
	}
	steps, err := InstallSteps(a, inventory(t, installerMachine(t)), Options{Arch: "amd64", Source: ImageSource})
	if err != nil {
		t.Fatal(err)
	}
	var handover []byte
	var setup agent.SystemSetupInput
	for _, s := range steps {
		for _, op := range s.Ops {
			switch in := op.Input.(type) {
			case agent.TargetFilesInput:
				for _, f := range in.Files {
					if f.Path == path.Join(system.StateDir, RestoreFile) {
						if f.Mode != 0o600 {
							t.Errorf("the restore's source is %o; only the panel may read it", f.Mode)
						}
						handover = f.Content
					}
				}
			case agent.SystemSetupInput:
				setup = in
			}
		}
	}
	var got RestoreHandover
	if err := json.Unmarshal(handover, &got); err != nil {
		t.Fatalf("handover %q: %v", handover, err)
	}
	if got.Source.Destination["type"] != "s3" || got.Source.Secrets["s3.secretAccessKey"] == "" || got.Source.Key == "" || got.Snapshot != "" {
		t.Errorf("handover = %+v", got)
	}
	if want := path.Join(system.StateDir, RestoreFile); !strings.Contains(strings.Join(setup.Handovers, " "), want) {
		t.Errorf("the panel's user doesn't get %s: %v", want, setup.Handovers)
	}
}

func TestRestoreAnswersAreChecked(t *testing.T) {
	cases := map[string]struct{ from, to, want string }{
		"no destination type":   {"{type: s3, s3:", "{s3:", "/restore/destination"},
		"an add-on destination": {"type: s3, s3:", "type: provider, provider:", "/restore/destination/type"},
		"a secret of another":   {"s3.secretAccessKey", "sftp.privateKey", "belongs to a sftp destination"},
		"a short key":           {`"ABCD-EFGH-IJKL-MNOP-QRST-UVWX"`, `"ABCD"`, "/restore/key"},
		"no wipe confirmed":     {"confirmWipe: true", "confirmWipe: false", "set disks.confirmWipe"},
		"no restore answer":     {"restore:\n", "unused:\n", "restore"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAnswers([]byte(strings.Replace(restoreAnswers, c.from, c.to, 1)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one about %q", err, c.want)
			}
		})
	}
}

// The terminal installer builds answers itself, so Check repeats what the
// schema says about a restore.
func TestRestoreCheck(t *testing.T) {
	r := Restore{Destination: map[string]any{"type": "provider", "provider": map[string]any{}}, Key: "short"}
	err := (&Answers{Mode: ModeRestore, Restore: &r, Disks: Disks{Layout: "single", Devices: []string{"/dev/vda"}, ConfirmWipe: true}}).Check()
	for _, want := range []string{"add-on", "restore.key"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want one about %q", err, want)
		}
	}
	r = Restore{Destination: map[string]any{"type": "sftp"}, Key: "ABCD-EFGH-IJKL-MNOP"}
	if err := (&Answers{Mode: ModeRestore, Restore: &r, Disks: Disks{Layout: "single", Devices: []string{"/dev/vda"}, ConfirmWipe: true}}).Check(); err == nil || !strings.Contains(err.Error(), "restore.destination.sftp") {
		t.Errorf("err = %v", err)
	}
}
