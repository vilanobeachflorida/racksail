package agent

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

func TestPanelCopies(t *testing.T) {
	m, c := newStick(t)
	const file, back = "/var/lib/racksail/usb-stick/panel.age", "/var/lib/racksail/usb-stick/back.age"
	files := m.Backend().Files
	mkdirs(t, files, "/var/lib/racksail/usb-stick")
	put := PanelCopyInput{File: file, Made: time.Date(2026, 12, 15, 20, 3, 0, 0, time.UTC)}
	write := func(content string) {
		t.Helper()
		if err := files.WriteFile(t.Context(), file, []byte(content), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(err error, want string) {
		t.Helper()
		if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want) {
			t.Errorf("failed with %v, want %q", err, want)
		}
	}
	if out := must(t, ListPanelCopies, c, Empty{}); len(out.Copies) != 0 {
		t.Errorf("a new stick has %+v", out.Copies)
	}
	_, err := TakePanelCopy.Call(t.Context(), c, TakePanelCopyInput{File: back}, CallOptions{})
	refused(err, "has no copy")

	write("what anyone can read")
	if _, err := PutPanelCopy.Call(t.Context(), c, put, CallOptions{}); err == nil {
		t.Error("put a copy on the stick that isn't encrypted")
	}
	write("age-encryption.org/v1\nsealed")
	if _, err := PutPanelCopy.Call(t.Context(), c, put, CallOptions{Check: true}); err != nil {
		t.Fatal(err)
	}
	if out := must(t, ListPanelCopies, c, Empty{}); len(out.Copies) != 0 {
		t.Errorf("a preview put %+v on the stick", out.Copies)
	}
	if res := must(t, PutPanelCopy, c, put); !res.Changed {
		t.Error("nothing changed")
	}
	if _, err := files.Stat(t.Context(), file); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the copy is still in the panel's folder (%v)", err)
	}
	if out := must(t, ListPanelCopies, c, Empty{}); len(out.Copies) != 1 || !out.Copies[0].Time.Equal(put.Made) {
		t.Errorf("the stick has %+v", out.Copies)
	}
	must(t, TakePanelCopy, c, TakePanelCopyInput{File: back})
	if got, err := files.ReadFile(t.Context(), back, 1<<10); err != nil || string(got) != "age-encryption.org/v1\nsealed" {
		t.Errorf("the copy came back as %q (%v)", got, err)
	}

	m.PullStick(true)
	_, err = ListPanelCopies.Call(t.Context(), c, Empty{}, CallOptions{})
	refused(err, "isn't plugged in")
	write("age-encryption.org/v1\nsealed")
	_, err = PutPanelCopy.Call(t.Context(), c, put, CallOptions{})
	refused(err, "isn't plugged in")

	_, installed := newLocal(t)
	_, err = ListPanelCopies.Call(t.Context(), installed, Empty{}, CallOptions{})
	refused(err, "runs from a disk")
}

func TestReadStickSettings(t *testing.T) {
	_, c := newStick(t)
	if out := must(t, ReadStickSettings, c, Empty{}); len(out.Packed) != 0 {
		t.Errorf("a server without settings has %d bytes of them", len(out.Packed))
	}
	must(t, SetServerLogin, c, ServerLoginInput{Username: "sam", PasswordHash: testHash})
	_, cfg, err := usb.Unpack(must(t, ReadStickSettings, c, Empty{}).Packed)
	if err != nil || cfg.Admin != "sam" {
		t.Errorf("the settings are of %+v (%v)", cfg, err)
	}
	_, installed := newLocal(t)
	if out := must(t, ReadStickSettings, installed, Empty{}); len(out.Packed) != 0 {
		t.Errorf("a server with a system disk has %d bytes of a stick's settings", len(out.Packed))
	}
}
