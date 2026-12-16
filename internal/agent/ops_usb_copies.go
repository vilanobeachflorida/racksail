package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// PanelCopies are the copies of the panel's settings on the stick.
type PanelCopies struct {
	Copies []usb.PanelCopy `json:"copies" doc:"The copies, the newest first"`
}

// ListPanelCopies looks for copies of the panel's settings on the stick.
var ListPanelCopies = Register(Def[Empty, PanelCopies]{
	Name:    "ListPanelCopies",
	Summary: "List the copies of the panel's settings on the USB stick",
	Description: "On a server that runs from a USB stick, reads off the stick which copies of the panel's settings it has. They are encrypted with a server's backup key. " +
		"The stick must be plugged in.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (PanelCopies, error) {
		stick, err := ownStick(ctx, env, "ListPanelCopies")
		if err != nil {
			return PanelCopies{}, err
		}
		list, err := stick.Copies(ctx)
		return PanelCopies{Copies: list}, stickAway("ListPanelCopies", err)
	},
})

// ownStick opens the stick this server runs from.
func ownStick(ctx context.Context, env *Env, op string) (*usb.Stick, error) {
	st, ok, err := usb.ReadState(ctx, env.System.Files)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrConflict.New("op", op, "reason", "this server runs from a disk")
	}
	return usb.Open(env.System, st.Stick)
}

// stickAway says that the stick isn't there as a refusal.
func stickAway(op string, err error) error {
	if errors.Is(err, usb.ErrNoStick) {
		return ErrConflict.New("op", op, "reason", "the USB stick isn't plugged in")
	}
	return err
}

// PanelCopyInput names a copy of the panel's settings to put on the stick.
type PanelCopyInput struct {
	File string    `json:"file" doc:"The copy, a file that age encrypted; it is deleted once it is on the stick"`
	Made time.Time `json:"made" doc:"When it was made"`
}

// Validate implements Input.
func (in PanelCopyInput) Validate() error {
	if in.Made.IsZero() || in.Made.Year() > 9999 {
		return fmt.Errorf("the copy needs the time it was made")
	}
	return checkWrite(in.File)
}

// PutPanelCopy puts a copy of the panel's settings on the stick.
var PutPanelCopy = Register(Def[PanelCopyInput, Result]{
	Name:    "PutPanelCopy",
	Summary: "Put a copy of the panel's settings on the USB stick",
	Description: "On a server that runs from a USB stick, writes an encrypted copy of the panel's settings to the stick and reads it back, and keeps the copy before it. " +
		"A file that isn't encrypted is refused, and so is one that leaves no room for the next system image.",
	Effects: func(PanelCopyInput) []system.Effect { return []system.Effect{putCopy} },
	Run: func(ctx context.Context, env *Env, in PanelCopyInput) (Result, error) {
		files, err := beneath(env, in.File, false)
		if err != nil {
			return Result{}, err
		}
		stick, err := ownStick(ctx, env, "PutPanelCopy")
		if err != nil || env.Check {
			return Changed(putCopy), err
		}
		if err := stick.PutCopy(ctx, files, in.File, in.Made); err != nil {
			return Result{}, stickAway("PutPanelCopy", err)
		}
		return Changed(putCopy), files.Remove(ctx, in.File)
	},
})

var putCopy = system.Effect{Type: system.EffectStorage, Action: "keep-copy", Target: "usb stick", Detail: "the panel's settings, encrypted"}

// TakePanelCopyInput says where a copy of the panel's settings goes.
type TakePanelCopyInput struct {
	File string `json:"file" doc:"The file to write it to"`
}

// Validate implements Input.
func (in TakePanelCopyInput) Validate() error { return checkWrite(in.File) }

// TakePanelCopy copies the newest copy of the panel's settings off the
// stick.
var TakePanelCopy = Register(Def[TakePanelCopyInput, Result]{
	Name:    "TakePanelCopy",
	Summary: "Copy the panel's settings off the USB stick",
	Description: "On a server that runs from a USB stick, writes the newest copy of the panel's settings the stick has to a file, as encrypted as it is there. " +
		"The stick must be plugged in.",
	Effects: func(in TakePanelCopyInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.File}}
	},
	Run: func(ctx context.Context, env *Env, in TakePanelCopyInput) (Result, error) {
		files, err := beneath(env, in.File, false)
		if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.File}
		stick, err := ownStick(ctx, env, "TakePanelCopy")
		if err != nil || env.Check {
			return Changed(effect), err
		}
		switch err := stick.TakeCopy(ctx, files, in.File); {
		case errors.Is(err, system.ErrNotFound):
			return Result{}, ErrConflict.New("op", "TakePanelCopy", "reason", "the USB stick has no copy of the panel's settings")
		case err != nil:
			return Result{}, stickAway("TakePanelCopy", err)
		}
		return Changed(effect), nil
	},
})

// StickSettings are what a stick keeps of its server besides the panel's
// settings.
type StickSettings struct {
	Packed []byte `json:"packed,omitempty" doc:"The settings as a tar archive: the server's name, network, keys and login; none on a server with a system disk"`
}

// ReadStickSettings reads what a copy of the panel has to have with it, for
// another stick to make the same server.
var ReadStickSettings = Register(Def[Empty, StickSettings]{
	Name:    "ReadStickSettings",
	Summary: "Read what the USB stick keeps of the server",
	Description: "On a server that runs from a USB stick, returns the settings the stick keeps: the server's name, network, time zone and keyboard, its SSH keys, and the login " +
		"of whoever administers it. A backup of the panel takes them along. It returns nothing on a server with a system disk, or before there is anything to keep.",
	ReadOnly: true, Sensitive: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (StickSettings, error) {
		_, ok, err := usb.ReadState(ctx, env.System.Files)
		if err != nil || !ok {
			return StickSettings{}, err
		}
		entries, err := usb.Collect(ctx, env.System.Files)
		if errors.Is(err, system.ErrNotFound) {
			return StickSettings{}, nil
		}
		if err != nil {
			return StickSettings{}, err
		}
		packed, err := usb.Pack(entries)
		return StickSettings{Packed: packed}, err
	},
})
