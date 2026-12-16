package stick_test

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// copier stands in for the backups module, whose copies really are
// encrypted.
type copier struct {
	key, settings string
	broken        error
	restored      string
}

const copyHead = "age-encryption.org/v1\n"

var errKey = i18n.Define("test.no_key", 409, "There is no key.")

func (c *copier) Key(context.Context, store.Reader) (string, error) {
	if c.key == "" {
		return "", errKey.New()
	}
	return c.key, nil
}

func (c *copier) Write(_ context.Context, w io.Writer) error {
	if c.broken != nil {
		return c.broken
	}
	_, err := io.WriteString(w, copyHead+c.key+" "+c.settings)
	return err
}

func (c *copier) Restore(_ context.Context, copied io.Reader, key string, check bool) error {
	data, err := io.ReadAll(copied)
	if err != nil {
		return err
	}
	settings, ok := strings.CutPrefix(string(data), copyHead+key+" ")
	if !ok {
		return errKey.New()
	}
	if !check {
		c.restored = settings
	}
	return nil
}

// changed notes that someone changed or did something.
func (p *panel) changed(action string) {
	p.t.Helper()
	if err := p.Services.Audit.Record(p.t.Context(), events.AuditRecord{Time: p.now, Action: action, Scope: store.ServerScope(), Outcome: events.OutcomeSuccess}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *panel) copies() []usb.PanelCopy {
	p.t.Helper()
	list, err := p.service.Copies(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	return list
}

// The stick of a server gets a copy of the panel's settings once a day, if
// anything changed.
func TestDailyCopy(t *testing.T) {
	p := newPanel(t, sim.Options{Stick: true})
	p.turn(0)
	if st := p.status(); len(p.copies()) > 0 || st.CopiedAt != nil {
		t.Errorf("a server that keeps nothing yet has copies: %+v", st)
	}
	p.keep()

	key := p.copier.key
	p.copier.key = ""
	p.turn(time.Minute)
	if st := p.status(); st.CopyProblem == nil || st.CopyProblem.Code != "test.no_key" || !slices.Contains(p.inbox(), "usb_stick_no_copy") {
		t.Errorf("without a backup key the stick is %+v, and the inbox has %v", st, p.inbox())
	}
	p.copier.key = key
	p.turn(time.Minute)
	first := p.now.UTC()
	if st := p.status(); st.CopyProblem != nil || st.CopiedAt == nil || !st.CopiedAt.Equal(first) || st.CopyKey != key || slices.Contains(p.inbox(), "usb_stick_no_copy") {
		t.Errorf("with a key the stick is %+v", st)
	}
	if list := p.copies(); len(list) != 1 || !list[0].Time.Equal(first.Truncate(time.Second)) {
		t.Errorf("the stick has the copies %+v", list)
	}

	// Nothing changed but who is signed in.
	p.turn(25 * time.Hour)
	p.changed("auth.sign_in")
	p.turn(25 * time.Hour)
	if st := p.status(); !st.CopiedAt.Equal(first) {
		t.Errorf("copied again at %v", st.CopiedAt)
	}
	// A change waits for the day to pass.
	p.changed("core.user.create")
	p.turn(time.Minute)
	second := p.now.UTC()
	if st := p.status(); !st.CopiedAt.Equal(second) {
		t.Errorf("a change wasn't copied: %+v", st)
	}
	p.changed("core.user.create")
	p.turn(time.Hour)
	if st := p.status(); !st.CopiedAt.Equal(second) {
		t.Errorf("copied twice a day: %+v", st)
	}
	// A copy that another key opens is no use.
	p.copier.key = "5e6f-7081"
	p.turn(time.Minute)
	if st := p.status(); !st.CopiedAt.Equal(p.now.UTC()) || st.CopyKey != "5e6f-7081" {
		t.Errorf("a new key made no new copy: %+v", st)
	}

	// What goes wrong is tried again an hour later.
	p.changed("core.user.create")
	p.copier.broken = errors.New("the database is busy")
	p.turn(25 * time.Hour)
	if st := p.status(); st.CopyProblem == nil {
		t.Errorf("a copy that failed leaves %+v", st)
	}
	p.copier.broken = nil
	p.turn(time.Minute)
	if st := p.status(); st.CopyProblem == nil {
		t.Error("a copy that failed was tried again at once")
	}
	p.turn(time.Hour)
	if st := p.status(); st.CopyProblem != nil || !st.CopiedAt.Equal(p.now.UTC()) {
		t.Errorf("a copy that failed isn't made later: %+v", st)
	}
	if list := p.copies(); len(list) != 2 {
		t.Errorf("the stick has the copies %+v", list)
	}
}

// A copy can be downloaded, and a new server takes one, from its stick or
// from a file.
func TestRestoreCopy(t *testing.T) {
	ctx := t.Context()
	p := newPanel(t, sim.Options{Stick: true})
	admin := &auth.Actor{}
	onStick, uploaded := stick.RestoreCopyInput{From: stick.CopyOnStick, Key: p.copier.key}, stick.RestoreCopyInput{From: stick.CopyUploaded, Key: p.copier.key}
	for _, in := range []stick.RestoreCopyInput{onStick, uploaded} {
		if err := p.service.RestoreCopy(ctx, admin, in, false); !stick.ErrNoCopy.Is(err) {
			t.Errorf("restored a copy that isn't there: %v", err)
		}
	}
	f, err := p.service.MakeCopy(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	if f.SizeBytes != int64(len(data)) || !strings.HasSuffix(f.Name, ".age") || !strings.HasSuffix(string(data), "of this server") {
		t.Errorf("the file %s of %d bytes is %q", f.Name, f.SizeBytes, data)
	}
	if left, err := os.ReadDir(p.state); err != nil || len(left) > 0 {
		t.Errorf("a download leaves %v (%v)", left, err)
	}

	if err := p.service.TakeCopy(ctx, data); err != nil {
		t.Fatal(err)
	}
	wrong := uploaded
	wrong.Key = "another"
	if err := p.service.RestoreCopy(ctx, admin, wrong, false); !errKey.Is(err) {
		t.Errorf("opened a copy with another key: %v", err)
	}
	if err := p.service.RestoreCopy(ctx, admin, uploaded, true); err != nil || p.copier.restored != "" {
		t.Errorf("a check restored %q (%v)", p.copier.restored, err)
	}
	if err := p.service.RestoreCopy(ctx, admin, uploaded, false); err != nil || p.copier.restored != "of this server" {
		t.Errorf("restored %q (%v)", p.copier.restored, err)
	}
	if err := p.service.RestoreCopy(ctx, admin, uploaded, false); !stick.ErrNoCopy.Is(err) {
		t.Errorf("the upload is still there: %v", err)
	}

	// The screens say that the settings are another server's until this
	// one's data has a pool.
	if isNew, err := usb.NoteRestored(ctx, p.Machine.Backend().Files); err != nil || !isNew {
		t.Fatalf("the server counts as new: %t (%v)", isNew, err)
	}
	if p.look(); !p.status().Restored {
		t.Errorf("the stick is %+v", p.status())
	}

	// Once the server keeps its own data, its stick has a copy that a new
	// server takes.
	p.keep()
	p.turn(time.Minute)
	for _, err := range []error{p.service.RestoreCopy(ctx, admin, onStick, false), p.service.TakeCopy(ctx, data)} {
		if !stick.ErrHasData.Is(err) {
			t.Errorf("a server with data took another's settings: %v", err)
		}
	}
	if p.status().Restored {
		t.Errorf("the settings of a server with data still count as another's: %+v", p.status())
	}
}

// A server with a system disk has no part in this.
func TestCopiesOfInstalledServer(t *testing.T) {
	ctx := t.Context()
	p := newPanel(t, sim.Options{})
	_, listed := p.service.Copies(ctx)
	_, made := p.service.MakeCopy(ctx, &auth.Actor{})
	for _, err := range []error{listed, made, p.service.TakeCopy(ctx, []byte("x")), p.service.RestoreCopy(ctx, &auth.Actor{}, stick.RestoreCopyInput{}, true)} {
		if !stick.ErrNoStick.Is(err) {
			t.Errorf("a server with a system disk answers %v", err)
		}
	}
}
