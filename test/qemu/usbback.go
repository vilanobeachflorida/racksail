package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A server on a USB stick outlives its stick, and its settings outlive the
// pool they are on.

// spareDevice is a second stick beside the server's own.
func spareDevice() []property {
	return []property{{"driver", "usb-storage"}, {"id", "spare"}, {"bus", "xhci.0"}, {"drive", "spare"}, {"removable", "on"}, {"serial", "SPARE"}}
}

// spareStick has the server make a spare stick, and starts it from that one
// alone. What was changed since the spare one was made is on the pool.
func (u *USBRun) spareStick(ctx context.Context) error {
	spare := filepath.Join(u.c.Work, "spare.img")
	if err := emptyStick(spare, u.c.StickSizeGB); err != nil {
		return err
	}
	if err := u.qmp.Do(ctx, "blockdev-add", map[string]any{
		"driver": "raw", "node-name": "spare", "file": map[string]any{"driver": "file", "filename": spare},
	}); err != nil {
		return err
	}
	if err := u.plugIn(ctx, spareDevice()); err != nil {
		return err
	}
	var id string
	if err := until(ctx, "the panel doesn't offer the second stick", func() (bool, error) {
		var spares struct {
			Sticks []struct {
				ID     string
				Usable bool
			}
		}
		if err := u.admin.call(ctx, http.MethodGet, "/core/usb-stick/spares", nil, &spares); err != nil {
			return false, err
		}
		if len(spares.Sticks) != 1 || !spares.Sticks[0].Usable {
			return false, fmt.Errorf("it offers %+v", spares.Sticks)
		}
		id = spares.Sticks[0].ID
		return true, nil
	}); err != nil {
		return err
	}
	stick, err := u.panelStick(ctx)
	if err != nil {
		return err
	}
	started := time.Now()
	if err := u.admin.change(ctx, "/core/usb-stick/"+stick.ID+"/actions/make_spare", map[string]string{"stick": id}, time.Second); err != nil {
		return err
	}
	log.Printf("  making the spare stick took %s", time.Since(started).Round(time.Second))
	if err := u.pullOut(ctx, "spare"); err != nil {
		return err
	}
	if err := u.rename(ctx, "nas-spare"); err != nil {
		return err
	}
	if err := u.kept(ctx); err != nil {
		return err
	}
	if err := u.shutDown(ctx); err != nil {
		return err
	}
	if err := PutOnStick(ctx, spare, map[string][]byte{grubLocal: []byte(serialMenu)}); err != nil {
		return err
	}
	u.stick = spare
	if err := u.on(ctx, u.allDisks()...); err != nil {
		return err
	}
	if err := u.withData(ctx, false); err != nil {
		return err
	}
	if _, err := u.runs(ctx, stick.Status.Image, ""); err != nil {
		return err
	}
	return u.kept(ctx)
}

// startNew turns the server off and starts a new one from a stick with the
// image it ran first, with only some of the disks plugged in. The session
// it returns is the new panel's.
func (u *USBRun) startNew(ctx context.Context, stick string, disks ...int) (*session, error) {
	if err := u.shutDown(ctx); err != nil {
		return nil, err
	}
	u.stick, u.hostname = filepath.Join(u.c.Work, stick), "racksail-usb"
	if err := WriteStick(ctx, u.c.USBImage, u.stick, u.c.StickSizeGB, u.pub); err != nil {
		return nil, err
	}
	if err := u.on(ctx, disks...); err != nil {
		return nil, err
	}
	if _, err := u.ready(ctx, usb.PhaseNew); err != nil {
		return nil, err
	}
	if err := u.answers(ctx); err != nil {
		return nil, err
	}
	return u.confirmed(ctx)
}

// confirmed signs in, and confirms it's the person with their password, as
// the panel asks before it makes a backup key or takes settings back.
func (u *USBRun) confirmed(ctx context.Context) (*session, error) {
	password := rand.Text()
	admin, err := signIn(ctx, u.ssh, u.panel, password)
	if err != nil {
		return nil, err
	}
	return admin, admin.call(ctx, http.MethodPost, "/session/step-up", map[string]string{"password": password}, nil)
}

// newStick starts with the image on another stick, as after the server's
// own broke, and brings the server back from its pool.
func (u *USBRun) newStick(ctx context.Context) error {
	name := u.hostname
	admin, err := u.startNew(ctx, "stick-2.img", u.allDisks()[:u.dataDisks()]...)
	if err != nil {
		return err
	}
	if err := admin.change(ctx, "/modules/storage/actions/turn_on", struct{}{}, time.Second); err != nil {
		return err
	}
	if u.c.USBPool == "zfs" {
		if err := admin.allowZFS(ctx); err != nil {
			return err
		}
	}
	started := time.Now()
	if err := admin.takeIn(ctx, u.pool); err != nil {
		return err
	}
	log.Printf("  taking in the pool %s took %s", u.pool, time.Since(started).Round(time.Second))
	var pools struct {
		Pools []struct {
			ID     string
			Server *struct{ Name string }
		}
	}
	if err := until(ctx, "the panel doesn't find the server on its pool", func() (bool, error) {
		if err := admin.call(ctx, http.MethodGet, "/core/usb-stick/pools", nil, &pools); err != nil {
			return false, err
		}
		if len(pools.Pools) != 1 || pools.Pools[0].Server == nil || pools.Pools[0].Server.Name != name {
			return false, fmt.Errorf("it has %+v", pools.Pools)
		}
		return true, nil
	}); err != nil {
		return err
	}
	stick, err := admin.stick(ctx)
	if err != nil {
		return err
	}
	before, err := u.bootID(ctx)
	if err != nil {
		return err
	}
	if err := admin.change(ctx, "/core/usb-stick/"+stick.ID+"/actions/bring_back", map[string]string{"pool": pools.Pools[0].ID}, time.Second); err != nil {
		return err
	}
	if err := u.startsAgain(ctx, before); err != nil {
		return err
	}
	u.hostname = name
	if err := u.withData(ctx, false); err != nil {
		return err
	}
	return u.kept(ctx)
}

// takeIn adds the pool the disks have already to the panel.
func (p *session) takeIn(ctx context.Context, name string) error {
	var inventory struct {
		Candidates []struct {
			Source, Name, UUID, Level, FSType string
			Members                           []struct {
				Serial    string
				Partition int
			}
		}
	}
	if err := p.call(ctx, http.MethodGet, "/storage/inventory", nil, &inventory); err != nil {
		return err
	}
	if len(inventory.Candidates) != 1 {
		return fmt.Errorf("the disks have %d pools to take in: %+v", len(inventory.Candidates), inventory.Candidates)
	}
	c := inventory.Candidates[0]
	var disks []map[string]any
	for _, d := range c.Members {
		disk := map[string]any{"serial": d.Serial}
		if d.Partition != 0 {
			disk["partition"] = d.Partition
		}
		disks = append(disks, disk)
	}
	from := map[string]any{"source": c.Source}
	spec := map[string]any{"name": name, "type": c.Source, "disks": disks, "import": from, "readOnly": true}
	switch c.Source {
	case "mdadm":
		spec["layout"], spec["fileSystem"], from["arrayUuid"] = c.Level, c.FSType, c.UUID
	case "zfs":
		from["zpool"] = c.Name
	}
	return p.change(ctx, "/storage/pools", map[string]any{"confirm": name, "spec": spec}, time.Second)
}

// fromCopy loses the pool with the stick, and brings the panel's settings
// back from a copy that was downloaded before. The server's data then goes
// on a pool of a new disk.
func (u *USBRun) fromCopy(ctx context.Context) error {
	name := u.hostname
	key, settings, err := u.takeCopy(ctx)
	if err != nil {
		return err
	}
	disk := filepath.Join(u.c.Work, "new-disk.qcow2")
	if err := Disk(ctx, disk, "", u.c.DiskSizeGB); err != nil {
		return err
	}
	u.m.Disks = append(u.m.Disks, disk)
	number := len(u.m.Disks) - 1
	admin, err := u.startNew(ctx, "stick-3.img", number)
	if err != nil {
		return err
	}
	if err := admin.change(ctx, "/modules/backups/actions/turn_on", struct{}{}, time.Second); err != nil {
		return err
	}
	if _, err := admin.send(ctx, http.MethodPut, "/core/usb-stick/copy", "application/octet-stream", settings); err != nil {
		return err
	}
	if err := admin.call(ctx, http.MethodPost, "/core/usb-stick/restore", map[string]string{"from": "upload", "key": key}, nil); err != nil {
		return err
	}
	// Whoever was signed in to the panel the copy is from still is.
	if err := until(ctx, "the panel doesn't come back with its settings", func() (bool, error) {
		stick, err := u.panelStick(ctx)
		return stick.Status.Restored, err
	}); err != nil {
		return err
	}
	u.hostname = name
	if have, err := u.says(ctx, "hostname"); err != nil || have != name {
		return errors.Join(err, fmt.Errorf("the server is called %q with the settings of %q", have, name))
	}
	if err := u.makePool(ctx, "fresh", map[string]any{"type": "btrfs", "layout": "single", "disks": []map[string]string{{"serial": DiskSerial(number)}}}); err != nil {
		return err
	}
	if err := u.usePool(ctx, "fresh"); err != nil {
		return err
	}
	return u.kept(ctx)
}

// takeCopy makes a backup key, waits until the stick has a copy of the
// panel's settings and downloads one, as someone does who keeps it
// somewhere else.
func (u *USBRun) takeCopy(ctx context.Context) (key string, settings []byte, err error) {
	if u.admin, err = u.confirmed(ctx); err != nil {
		return "", nil, err
	}
	if err := u.admin.change(ctx, "/modules/backups/actions/turn_on", struct{}{}, time.Second); err != nil {
		return "", nil, err
	}
	var made struct{ Ceremony, Key string }
	if err := u.admin.call(ctx, http.MethodPost, "/backups/key/ceremony", nil, &made); err != nil {
		return "", nil, err
	}
	if err := u.admin.call(ctx, http.MethodPost, "/backups/key/ceremony/"+made.Ceremony+"/confirm", map[string]string{"key": made.Key}, nil); err != nil {
		return "", nil, err
	}
	started := time.Now()
	if err := until(ctx, "the stick gets no copy of the panel's settings", func() (bool, error) {
		stick, err := u.panelStick(ctx)
		return stick.Status.CopiedAt != nil, err
	}); err != nil {
		return "", nil, err
	}
	settings, err = u.admin.send(ctx, http.MethodGet, "/core/usb-stick/copy", "application/json", nil)
	log.Printf("  the stick had a copy of the panel's settings after %s; it has %d KB", time.Since(started).Round(time.Second), len(settings)>>10)
	return made.Key, settings, err
}
