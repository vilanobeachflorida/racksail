package shares

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func fieldPaths(fields []i18n.FieldError) string {
	var paths []string
	for _, f := range fields {
		paths = append(paths, f.Path)
	}
	return strings.Join(paths, ",")
}

func TestCheckShare(t *testing.T) {
	user := store.NewID("shuser")
	group := store.NewID("shgroup")
	smb := Protocols{SMB: true}
	tests := []struct {
		name string
		spec ShareSpec
		want string
	}{
		{"a plain SMB share", ShareSpec{Name: "Media", Protocols: smb, Access: []Grant{{User: user, Access: AccessWrite}, {Group: group, Access: AccessRead}}}, ""},
		{"a reserved name", ShareSpec{Name: "IPC$", Protocols: smb}, "spec.name"},
		{"a name with a space", ShareSpec{Name: "My files", Protocols: smb}, "spec.name"},
		{"a description continued", ShareSpec{Name: "Scans", Description: `Scanned letters\`, Protocols: smb}, "spec.description"},
		{"a description of two lines", ShareSpec{Name: "Scans", Description: "one\nbrowseable = yes", Protocols: smb}, "spec.description"},
		{"no protocol", ShareSpec{Name: "Media"}, "spec.protocols"},
		{"guests over NFS alone", ShareSpec{Name: "Media", Protocols: Protocols{NFS: true}, Guest: GuestRead,
			NFS: NFSSettings{Clients: []NFSClient{{Network: "192.168.1.0/24"}}}}, "spec.guest"},
		{"guests writing a read-only share", ShareSpec{Name: "Media", Protocols: smb, ReadOnly: true, Guest: GuestWrite}, "spec.guest"},
		{"a grant naming both", ShareSpec{Name: "Media", Protocols: smb, Access: []Grant{{User: user, Group: group, Access: AccessRead}}}, "spec.access[0]"},
		{"a grant twice", ShareSpec{Name: "Media", Protocols: smb, Access: []Grant{{User: user, Access: AccessRead}, {User: user, Access: AccessWrite}}}, "spec.access[1]"},
		{"a grant without access", ShareSpec{Name: "Media", Protocols: smb, Access: []Grant{{User: user}}}, "spec.access[0].access"},
		{"Time Machine without SMB", ShareSpec{Name: "TM", Protocols: Protocols{WebDAV: true}, TimeMachine: TimeMachine{Enabled: true}}, "spec.timeMachine.enabled"},
		{"Time Machine on a read-only share", ShareSpec{Name: "TM", Protocols: smb, ReadOnly: true, TimeMachine: TimeMachine{Enabled: true}}, "spec.timeMachine.enabled"},
		{"Time Machine above the quota", ShareSpec{Name: "TM", Protocols: smb, QuotaBytes: 100, TimeMachine: TimeMachine{Enabled: true, MaxBytes: 200}}, "spec.timeMachine.maxBytes"},
		{"a recycle bin without SMB", ShareSpec{Name: "Media", Protocols: Protocols{WebDAV: true}, RecycleBin: RecycleBin{Enabled: true}}, "spec.recycleBin.enabled"},
		{"an unknown schedule", ShareSpec{Name: "Media", Protocols: smb, Snapshots: Snapshots{Enabled: true, Schedule: "monthly"}}, "spec.snapshots.schedule"},
		{"NFS without clients", ShareSpec{Name: "Media", Protocols: Protocols{NFS: true}}, "spec.nfs.clients"},
		{"a network with host bits", ShareSpec{Name: "Media", Protocols: Protocols{NFS: true},
			NFS: NFSSettings{Clients: []NFSClient{{Network: "192.168.1.5/24"}}}}, "spec.nfs.clients[0].network"},
		{"a client twice", ShareSpec{Name: "Media", Protocols: Protocols{NFS: true},
			NFS: NFSSettings{Clients: []NFSClient{{Network: "10.0.0.1"}, {Network: "10.0.0.1"}}}}, "spec.nfs.clients[1].network"},
		{"NFS clients with NFS off", ShareSpec{Name: "Media", Protocols: smb,
			NFS: NFSSettings{Clients: []NFSClient{{Network: "10.0.0.1"}}}}, "spec.nfs.clients"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fieldPaths(checkShare(tt.spec)); got != tt.want {
				t.Errorf("fields = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckUserAndGroup(t *testing.T) {
	if got := fieldPaths(checkUser(UserSpec{Name: "alice", FullName: "Alice"})); got != "" {
		t.Errorf("a plain user: %s", got)
	}
	if got := fieldPaths(checkUser(UserSpec{Name: "root"})); got != "spec.name" {
		t.Errorf("root: %q", got)
	}
	if got := fieldPaths(checkUser(UserSpec{Name: "Alice"})); got != "spec.name" {
		t.Errorf("an uppercase name: %q", got)
	}
	g := store.NewID("shgroup")
	if got := fieldPaths(checkUser(UserSpec{Name: "bob", Groups: []store.ID{g, g}})); got != "spec.groups[1]" {
		t.Errorf("a group twice: %q", got)
	}
	if got := fieldPaths(checkGroup(GroupSpec{Name: "family"})); got != "" {
		t.Errorf("a plain group: %s", got)
	}
	if got := fieldPaths(checkGroup(GroupSpec{Name: "-x"})); got != "spec.name" {
		t.Errorf("a bad group name: %q", got)
	}
}
