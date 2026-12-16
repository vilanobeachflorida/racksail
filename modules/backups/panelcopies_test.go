package backups

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// copyPanel is a panel with its database in a folder, as a real one has it.
type copyPanel struct {
	panelCopies
	svc     *modules.Services
	machine *sim.Machine
	dir     string
}

func newCopyPanel(t *testing.T, onStick bool) *copyPanel {
	t.Helper()
	dir := t.TempDir()
	db, err := store.OpenDB(ctx, filepath.Join(dir, stateDatabase))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	reg := store.NewKindRegistry()
	if err := reg.Register(Key); err != nil {
		t.Fatal(err)
	}
	sq, err := store.NewSQLite(ctx, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.NewBox(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	p := &copyPanel{dir: dir, machine: sim.New(sim.Options{Stick: onStick})}
	p.svc = &modules.Services{Store: sq, Agent: agent.NewLocal(p.machine.Backend(), quiet), Secrets: secrets.NewMemory(box), Stick: stick.New(stick.Options{OnStick: onStick})}
	p.svc.Config.Paths.State = dir
	p.m = New()
	p.m.use(p.svc)
	return p
}

// key gives the panel a backup key and returns it.
func (p *copyPanel) key(t *testing.T) string {
	t.Helper()
	key, err := newBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := keyRecipient(key)
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewID(Key.Info().Prefix)
	ref := secrets.NewRef(id, "key")
	if err := p.svc.Secrets.Put(ctx, ref, []byte(key)); err != nil {
		t.Fatal(err)
	}
	obj := Key.New(store.ServerScope(), KeySpec{Key: string(ref), Fingerprint: keyFingerprint(key), Recipient: recipient})
	obj.ID = id
	res, err := Key.Encode(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.svc.Store.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, res) }); err != nil {
		t.Fatal(err)
	}
	return key
}

func (p *copyPanel) exists(file string) bool {
	_, err := p.machine.Backend().Files.Stat(ctx, file)
	return err == nil
}

// A copy of the panel's settings opens with the backup key alone, and takes
// the place of a new server's.
func TestPanelCopies(t *testing.T) {
	old := newCopyPanel(t, true)
	var sealed bytes.Buffer
	if err := old.Write(ctx, &sealed); !ErrNoKey.Is(err) || sealed.Len() > 0 {
		t.Errorf("a copy without a backup key: %v", err)
	}
	if _, err := old.Key(ctx, old.svc.Store); !ErrNoKey.Is(err) {
		t.Errorf("without a backup key: %v", err)
	}
	key := old.key(t)
	if got, err := old.Key(ctx, old.svc.Store); err != nil || got != keyFingerprint(key) {
		t.Errorf("the key is %q (%v)", got, err)
	}
	if err := os.WriteFile(filepath.Join(old.dir, stateSetup), []byte("the old wizard"), 0o600); err != nil {
		t.Fatal(err)
	}
	login := agent.ServerLoginInput{Username: "anna", PasswordHash: "$y$j9T$abcdefgh$0123456789012345678901234567890123456789012"}
	if _, err := agent.SetServerLogin.Call(ctx, old.svc.Agent, login, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := old.Write(ctx, &sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed.Bytes(), []byte("the old wizard")) || !strings.HasPrefix(sealed.String(), "age-encryption.org/v1\n") {
		t.Error("the copy isn't encrypted")
	}
	copied := sealed.Bytes()

	fresh := newCopyPanel(t, true)
	other, err := newBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		what, key string
		copied    []byte
		refused   func(error) bool
	}{
		{"a key typed wrong", "abcd", copied, ErrCopyKey.Is},
		{"another key", other, copied, ErrCopyKey.Is},
		{"a file that is something else", key, []byte("PK\x03\x04"), ErrCopyFile.Is},
		{"a copy cut short", key, copied[:len(copied)-20], ErrCopyFile.Is},
	} {
		if err := fresh.Restore(ctx, bytes.NewReader(tt.copied), tt.key, false); !tt.refused(err) {
			t.Errorf("%s: %v", tt.what, err)
		}
	}
	// A simulated server doesn't read its users from /etc/passwd, where the
	// settings have them.
	if err := fresh.machine.Backend().Users.CreateUser(ctx, system.User{Name: "anna", Home: "/home/anna"}); err != nil {
		t.Fatal(err)
	}
	// As people type it.
	typed := strings.ToLower(strings.ReplaceAll(key, "-", " "))
	if err := fresh.Restore(ctx, bytes.NewReader(copied), typed, true); err != nil {
		t.Fatal(err)
	}
	if fresh.exists(copyArchive) || fresh.exists(system.StateDir+"/"+stateDatabase) || waitsForPool(ctx, fresh.svc) {
		t.Error("a check restored the copy")
	}
	if err := fresh.Restore(ctx, bytes.NewReader(copied), typed, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the restored state in place", func() bool {
		data, err := fresh.machine.Backend().Files.ReadFile(ctx, system.StateDir+"/"+stateSetup, 0)
		return err == nil && string(data) == "the old wizard" && !fresh.exists(restoredState)
	})
	// The server has the old one's login too, and sets nothing else up in
	// its memory, nor backs anything up.
	cfg, err := usb.ReadConfig(ctx, fresh.machine.Backend().Files)
	if err != nil || cfg.Admin != "anna" {
		t.Errorf("the server's own settings are %+v (%v)", cfg, err)
	}
	facts, err := fresh.machine.Backend().Facts.Facts(ctx)
	if err != nil || !facts.Stick.Restored || !waitsForPool(ctx, fresh.svc) {
		t.Errorf("the server is %+v (%v)", facts.Stick, err)
	}
	left, _ := filepath.Glob(filepath.Join(fresh.dir, ".restore-*"))
	if len(left) > 0 || fresh.exists(markerFile) {
		t.Errorf("restoring left %v behind", left)
	}

	// A server with a system disk restores only the panel.
	installed := newCopyPanel(t, false)
	if err := installed.Restore(ctx, bytes.NewReader(copied), key, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the restored state in place", func() bool {
		return installed.exists(system.StateDir+"/"+stateDatabase) && !installed.exists(restoredState)
	})
	if installed.exists("/etc/racksail-usb") || waitsForPool(ctx, installed.svc) {
		t.Error("a server with a system disk took a stick's settings")
	}
}

// A panel can't go on with the database of a newer one.
func TestPanelCopyFromNewer(t *testing.T) {
	newer, p := newCopyPanel(t, false), newCopyPanel(t, false)
	key := newer.key(t)
	db := newer.svc.Store.(*store.SQLite).DB()
	if _, err := db.Exec(context.Background(), `INSERT INTO schema_migrations (owner, version, name, checksum, applied_at) VALUES ('core', 9999, 'later', 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	var sealed bytes.Buffer
	if err := newer.Write(ctx, &sealed); err != nil {
		t.Fatal(err)
	}
	if err := p.Restore(ctx, &sealed, key, true); !ErrCopyNewer.Is(err) {
		t.Errorf("restoring a newer panel's settings: %v", err)
	}
}
