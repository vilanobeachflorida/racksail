package shares

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// On a server the installer, install.sh or a cloud image set up, the
// racksail executable is in /usr/local/bin, not where its package puts it,
// and the WebDAV server's wake proxy runs it from there, or WebDAV would
// never start.
func TestWebDAVRunsRacksailWhereItIs(t *testing.T) {
	te := newEnv(t)
	if err := te.Machine.MoveRacksail(system.InstalledRacksail); err != nil {
		t.Fatal(err)
	}
	server := store.ServerScope()
	alice, media := store.NewID("shuser"), store.NewID("share")
	te.apply(t, "Share Media",
		create(t, User.Name(), alice, server, UserSpec{Name: "alice"}, map[string]string{"password": "correct horse"}),
		create(t, Share.Name(), media, server, ShareSpec{Name: "Media", Protocols: Protocols{WebDAV: true}, Access: []Grant{{User: alice, Access: AccessWrite}}}, nil),
	)
	if !te.active(t, webdavUnits[0]) {
		t.Fatal("the WebDAV socket doesn't listen")
	}
	if unit := te.read(t, system.UnitDir+"/"+webdavUnits[1]); !strings.Contains(unit, "ExecStart=/usr/local/bin/racksail wake-proxy ") {
		t.Errorf("%s:\n%s", webdavUnits[1], unit)
	}
}
