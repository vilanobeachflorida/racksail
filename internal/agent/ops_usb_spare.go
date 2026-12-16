package agent

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// SpareStickInput names the stick that becomes a spare one.
type SpareStickInput struct {
	Disk string `json:"disk" doc:"The stick's path under /dev/disk/by-id, which stays the same when others are plugged in"`
}

// Validate implements Input.
func (in SpareStickInput) Validate() error {
	if !strings.HasPrefix(in.Disk, system.DiskByIDDir+"/") || !devicePattern.MatchString(in.Disk) {
		return i18n.Invalid(i18n.Field("disk", i18n.ErrBadValue, "reason", "name the stick by its path under "+system.DiskByIDDir))
	}
	return nil
}

// MakeSpareStick writes a second stick the server can start from.
var MakeSpareStick = Register(Def[SpareStickInput, Result]{
	Name:    "MakeSpareStick",
	Summary: "Make a spare stick for the server",
	Description: "On a server that runs from a USB stick and keeps its own data on a pool, erases another USB stick and makes one of it that starts this server too: " +
		"with the image its own stick starts, the server's settings and the newest encrypted copy of the panel's. Everything is read back before it counts. " +
		"It refuses disks that aren't plugged in by USB, sticks that are in use or belong to a pool, and Unraid's. The server's own stick must be plugged in.",
	Effects: func(in SpareStickInput) []system.Effect { return []system.Effect{spareStick(in.Disk)} },
	Run: func(ctx context.Context, env *Env, in SpareStickInput) (Result, error) {
		refuse := func(reason string) (Result, error) {
			return Result{}, ErrConflict.New("op", "MakeSpareStick", "reason", reason)
		}
		st, ok, err := usb.ReadState(ctx, env.System.Files)
		switch {
		case err != nil:
			return Result{}, err
		case !ok:
			return refuse("this server runs from a disk")
		case st.Phase != usb.PhaseReady:
			return refuse(usb.ErrNoData.Error())
		}
		disks, err := env.System.Disks.List(ctx)
		if err != nil {
			return Result{}, err
		}
		i := slices.IndexFunc(disks, func(d system.Disk) bool { return d.ByID == in.Disk })
		if i < 0 {
			return refuse("the stick " + in.Disk + " isn't plugged in")
		}
		if usb.Runs(disks[i], st.Stick) {
			return refuse("the server runs from that stick")
		}
		if err := usb.CheckSpare(disks[i]); err != nil {
			return refuse(err.Error())
		}
		own, err := usb.Open(env.System, st.Stick)
		if err != nil {
			return Result{}, err
		}
		if !own.Present(ctx) {
			return refuse("the USB stick the server runs from isn't plugged in")
		}
		if env.Check {
			return Changed(spareStick(in.Disk)), nil
		}
		if err := usb.Spare(ctx, env.System, disks[i].Path); errors.Is(err, usb.ErrNoStick) {
			return refuse("a USB stick was pulled out")
		} else if err != nil {
			return Result{}, err
		}
		return Changed(spareStick(in.Disk)), nil
	},
})

func spareStick(disk string) system.Effect {
	return system.Effect{Type: system.EffectStorage, Action: "wipe", Target: disk, Detail: "it becomes a spare stick", Destructive: true}
}
