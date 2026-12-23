package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A server that has run an earlier release from its stick is updated with
// everything that release left it: a home server whose disks came from
// another system. The server's own data is on one of them, and two more are
// a pool that got a parity disk since. What the disks held before must be
// there after every update and every way back.

const (
	// adoptedPool is the pool of the one disk with the server's own data.
	adoptedPool = "cache"
	// mediaFolder is a folder that is on both data disks of parityPool.
	mediaFolder = "/mnt/racksail/" + parityPool + "/media"
)

// olderSteps are what a run with an earlier release's image takes the server
// through.
func (u *USBRun) olderSteps() []step {
	steps := []step{
		{"a new server starts from the stick", u.newServer},
		{"it gets what a server at home has", u.homeServer},
		{"its data moves to a disk another system left", u.adoptData},
		{"it takes in two more disks and builds parity for them", u.adoptMedia},
		{"it keeps its settings across a restart", u.restart},
		{"SnapRAID's list of the files goes bad on a disk", u.spoilList},
	}
	if u.c.USBRelease != "" {
		return append(steps, u.releaseSteps()...)
	}
	steps = append(steps,
		step{"it is updated to the image " + u.next.Version, u.update},
		step{"its disks and their parity are fine", u.disksFine},
		step{"it goes back to its first image", u.goBack},
		step{"its disks and their parity are fine there, too", u.disksFine},
		step{"it is updated once more", u.updateAgain},
		step{"its parity is built from scratch", u.parityAnew})
	if u.c.USBMedia {
		steps = append(steps,
			step{"a folder of its disks is shared where it is", u.shareMedia},
			step{"a media server plays from the share", u.mediaServer},
			step{"an app gets the pool with the server's own data", u.poolApp})
	}
	steps = append(steps,
		step{"it starts from a spare stick", u.spareStick},
		step{"it comes back on a new stick", u.newStick},
		step{"its pool is missing and comes back", u.missingPool},
		step{"its disks and their parity are fine at the end", u.disksFine})
	if u.c.USBMedia {
		steps = append(steps, step{"the media server still plays from the share", u.mediaPlays})
	}
	return steps
}

// homeServer turns on what the profile for servers at home has, and leaves
// updates to the harness.
func (u *USBRun) homeServer(ctx context.Context) error {
	var profile struct {
		ChangeSet changeSet
		Skipped   []struct{ Module, Reason string }
	}
	if err := u.admin.call(ctx, http.MethodPost, "/modules/profiles/home-server", struct{}{}, &profile); err != nil {
		return err
	}
	if err := u.admin.applied(ctx, profile.ChangeSet, time.Second); err != nil {
		return err
	}
	for _, s := range profile.Skipped {
		log.Printf("  without the module %s: %s", s.Module, s.Reason)
	}
	if err := u.answers(ctx); err != nil {
		return err
	}
	return u.setUpdates(ctx, func(spec map[string]any) {
		spec["automatic"], spec["packages"] = false, map[string]any{"security": false}
	})
}

// updateSettings are how the server updates itself, and how that went.
type updateSettings struct {
	ID     string
	Spec   map[string]any
	Status struct {
		Running, CheckError string
		Available, Last     *struct{ Version, State, From, To, Reason string }
		CanRollBack         bool
	}
}

func (u *USBRun) updates(ctx context.Context) (updateSettings, error) {
	var settings struct{ Items []updateSettings }
	if err := u.admin.call(ctx, http.MethodGet, "/core/update-settings", nil, &settings); err != nil {
		return updateSettings{}, err
	}
	if len(settings.Items) != 1 {
		return updateSettings{}, fmt.Errorf("the panel has %d update settings", len(settings.Items))
	}
	return settings.Items[0], nil
}

// setUpdates changes how the server updates itself.
func (u *USBRun) setUpdates(ctx context.Context, change func(spec map[string]any)) error {
	settings, err := u.updates(ctx)
	if err != nil {
		return err
	}
	change(settings.Spec)
	return u.admin.apply(ctx, http.MethodPut, "/core/update-settings/"+settings.ID, map[string]any{"spec": settings.Spec}, time.Second)
}

// poolID finds a pool in the panel by its name.
func (p *session) poolID(ctx context.Context, name string) (string, error) {
	var pools struct {
		Items []struct {
			ID   string
			Spec struct{ Name string }
		}
	}
	if err := p.call(ctx, http.MethodGet, "/storage/pools", nil, &pools); err != nil {
		return "", err
	}
	for _, pool := range pools.Items {
		if pool.Spec.Name == name {
			return pool.ID, nil
		}
	}
	return "", fmt.Errorf("the panel has no pool %s: %+v", name, pools.Items)
}

// listTheirs is a shell function that lists what another system left on a
// disk that is mounted, leaving out what this server keeps beside it.
const listTheirs = `theirs() (
	cd "$1"
	find . -mindepth 1 -name '.*' -prune -o -printf '%y %m %U:%G %T+ %p\n' | LC_ALL=C sort -k 5
	find . -mindepth 1 -name '.*' -prune -o -type f -print0 | LC_ALL=C sort -z | xargs -0r sha256sum
)
`

// theirDisksScript has the server's empty disks, whose serial numbers it is
// given, look as if they came from another system, and lists what is on
// them. The first has odds and ends, a note and an app's data among them.
// The next two have media, each film whole on one of them, that belongs to
// nobody here and is years old. The last had parity, and no file system.
const theirDisksScript = `# Fills the disks as another system did.
set -eu
` + listTheirs + `
partition() { printf '/dev/disk/by-id/virtio-%s-part1' "$1"; }
for serial; do
	sgdisk --clear --set-alignment=1 --new=1:64:0 --typecode=1:8300 "/dev/disk/by-id/virtio-$serial" >/dev/null
done
udevadm settle
at=$(mktemp -d)
use() {
	mkfs.xfs -q "$(partition "$1")"
	mount "$(partition "$1")" "$at"
	cd "$at"
}
leave() {
	cd /
	theirs "$at"
	umount "$at"
}
media() {
	mkdir -p "media/Films/$1" media/Shows
	head -c 40M /dev/urandom >"media/Films/$1/$1.mkv"
	echo "$1" >"media/Shows/$1.txt"
	find media -type f -exec chmod 666 {} +
	find media -type d -exec chmod 777 {} +
	chown -R 99:100 media
	find media -depth -exec touch --date="2019-03-01 12:34:56.789012345 UTC" {} +
}
use "$1"
echo kept >note
mkdir -p appdata/shelf system
head -c 1M /dev/urandom >appdata/shelf/library.db
chown -R 1000:100 appdata/shelf
leave
use "$2"
media "Metropolis (1927)"
leave
use "$3"
media "Nosferatu (1922)"
leave
dd if=/dev/urandom of="$(partition "$4")" bs=1M count=16 status=none
rmdir "$at"
sync
`

// theirsScript lists what is on those disks now, where they are mounted.
const theirsScript = `# Lists what another system left on the disks.
set -eu
` + listTheirs + `
for at; do
	theirs "$at"
done
`

// theirDisks are where the disks with files are mounted once they are in
// pools.
var theirDisks = []string{"/mnt/racksail/" + adoptedPool + ".disk1", "/mnt/racksail/" + parityPool + ".disk1", "/mnt/racksail/" + parityPool + ".disk2"}

// adoptData takes in one of the disks another system left, and has the
// server keep its data there. The pool stays read-only for everything else.
func (u *USBRun) adoptData(ctx context.Context) error {
	var err error
	if u.theirs, err = u.app().script(ctx, theirDisksScript, DiskSerial(0), DiskSerial(1), DiskSerial(2), DiskSerial(3)); err != nil {
		return fmt.Errorf("filling the disks: %w", err)
	}
	if err := u.admin.adopt(ctx, adoptedPool, DiskSerial(0)); err != nil {
		return err
	}
	return u.usePool(ctx, adoptedPool)
}

// adopt takes disks that have file systems of their own in as one pool, as
// the panel's page for that does.
func (p *session) adopt(ctx context.Context, name string, serials ...string) error {
	type candidate struct {
		Source, FSType string
		Members        []struct {
			Serial    string
			Partition int
		}
	}
	var disks []map[string]any
	err := until(ctx, "the panel doesn't offer the disks", func() (bool, error) {
		var inventory struct{ Candidates []candidate }
		if err := p.call(ctx, http.MethodGet, "/storage/inventory", nil, &inventory); err != nil {
			return false, err
		}
		disks = nil
		for i, serial := range serials {
			at := slices.IndexFunc(inventory.Candidates, func(c candidate) bool {
				return c.Source == "disk" && len(c.Members) == 1 && c.Members[0].Serial == serial
			})
			if at < 0 {
				return false, fmt.Errorf("the disk %s isn't among %+v", serial, inventory.Candidates)
			}
			c := inventory.Candidates[at]
			disks = append(disks, map[string]any{
				"serial": serial, "role": "data", "slot": fmt.Sprintf("disk%d", i+1), "partition": c.Members[0].Partition, "fileSystem": c.FSType,
			})
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	return p.change(ctx, "/storage/pools", map[string]any{"confirm": name, "spec": map[string]any{
		"name": name, "type": "parity", "fileSystem": "xfs", "disks": disks, "import": map[string]string{"source": "disks"}, "readOnly": true,
	}}, time.Second)
}

// adoptMedia takes in the two disks with the media, makes them the server's
// own, and gives them the disk the other system had its parity on for
// SnapRAID's.
func (u *USBRun) adoptMedia(ctx context.Context) error {
	if err := u.admin.adopt(ctx, parityPool, DiskSerial(1), DiskSerial(2)); err != nil {
		return err
	}
	id, err := u.admin.poolID(ctx, parityPool)
	if err != nil {
		return err
	}
	actions := "/storage/pools/" + id + "/actions/"
	if err := u.admin.change(ctx, actions+"make_writable", map[string]string{"confirm": parityPool}, time.Second); err != nil {
		return err
	}
	if err := u.admin.change(ctx, actions+"add_disk", map[string]string{"serial": DiskSerial(3), "role": "parity", "confirm": DiskSerial(3)}, time.Second); err != nil {
		return err
	}
	return u.disksFine(ctx)
}

// disksFine checks that the disks hold what another system left on them, and
// that their parity can be brought up to date.
func (u *USBRun) disksFine(ctx context.Context) error {
	id, err := u.admin.poolID(ctx, parityPool)
	if err != nil {
		return err
	}
	if err := u.syncs(ctx, id); err != nil {
		return errors.Join(err, parityLogs(ctx, u.ssh))
	}
	return u.untouched(ctx)
}

// syncs has SnapRAID bring the pool's parity up to date, and waits until the
// pool's page says so.
func (u *USBRun) syncs(ctx context.Context, id string) error {
	// A run that goes on already is waited for, and may have begun too
	// early. The second start is a run of its own.
	_, _ = u.ssh.Run(ctx, "sudo -n systemctl start "+syncUnit)
	if _, err := u.says(ctx, "sudo -n systemctl start "+syncUnit); err != nil {
		return err
	}
	lists, err := contentFiles(ctx, u.ssh)
	if err != nil {
		return err
	}
	if err := sameLists(ctx, u.ssh, lists); err != nil {
		return err
	}
	if err := u.admin.lookAgain(ctx, id, time.Second); err != nil {
		return err
	}
	if err := u.admin.waitParity(ctx, id, time.Second, func(st parityState) (string, error) { return builtAnew(st), nil }); err != nil {
		return fmt.Errorf("the pool's page doesn't say that all is well: %w", err)
	}
	return nil
}

// untouched checks that the disks still hold what another system left.
func (u *USBRun) untouched(ctx context.Context) error {
	now, err := u.app().script(ctx, theirsScript, theirDisks...)
	if err != nil {
		return err
	}
	if now != u.theirs {
		return fmt.Errorf("the disks don't hold what another system left on them any more: %s", differ(u.theirs, now))
	}
	return nil
}

// spoilList flips a bit in the copy of SnapRAID's list that it reads first,
// as failing memory does, and has the earlier release sync the pool, which
// may fail there.
func (u *USBRun) spoilList(ctx context.Context) error {
	lists, err := contentFiles(ctx, u.ssh)
	if err != nil {
		return err
	}
	if err := flipBits(ctx, u.ssh, lists[:1]); err != nil {
		return err
	}
	how := "goes on without it"
	if _, err := u.ssh.Run(ctx, "sudo -n systemctl start "+syncUnit); err != nil {
		how = "fails"
	}
	log.Printf("  with %s damaged the earlier release's sync %s", lists[0], how)
	return nil
}

// updateAgain has the server try the image that it went back from. The
// newer Racksail takes over the settings as they are, not as it left them.
func (u *USBRun) updateAgain(ctx context.Context) error {
	if err := u.tryNext(ctx); err != nil {
		return err
	}
	u.image = u.c.USBUpdate + ".img.xz"
	return u.disksFine(ctx)
}

// parityAnew loses every copy of SnapRAID's list, and has the parity built
// from scratch.
func (u *USBRun) parityAnew(ctx context.Context) error {
	id, err := u.admin.poolID(ctx, parityPool)
	if err != nil {
		return err
	}
	if err := loseLists(ctx, u.ssh, u.admin, id, time.Second); err != nil {
		return errors.Join(err, parityLogs(ctx, u.ssh))
	}
	return u.untouched(ctx)
}

// app is the server for what the harness does with apps on others.
func (u *USBRun) app() *appServer {
	return &appServer{
		session: u.admin, trialServers: trialServers{host: &host{ssh: u.ssh, url: u.panel}}, scope: map[string]string{"level": "server"},
		trialTimes: trialTimes{settle: 20 * time.Second, every: 2 * time.Second, patience: 5 * time.Minute, engine: "/run/docker.sock"},
	}
}

// lines are the lines of what a program printed, without what a terminal
// puts at their ends.
func lines(said string) []string {
	return strings.Split(strings.TrimSpace(strings.ReplaceAll(said, "\r", "")), "\n")
}
