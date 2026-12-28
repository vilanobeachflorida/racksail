package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// parityPool is the parity pool the harness makes of three disks.
	parityPool = "array"
	// damagedFile is where the file whose data goes bad is, from the top of
	// the pool and of the data disk it lands on, as SnapRAID names it.
	damagedFile = "e2e/damaged.bin"
	// parityTimes keeps the file's times while its data is changed.
	parityTimes = "/tmp/racksail-e2e-times"
	// syncUnit is the service that syncs the pool's parity, as its
	// schedule and Sync now do.
	syncUnit = "racksail-snapraid-" + parityPool + "-sync.service"
)

// checkParity makes a parity pool of two data disks and a parity disk the
// way a person does, and has SnapRAID, the real one, take back a file whose
// data went bad on its disk. First a sync is stopped on its way, for the
// pool's page to say how far it is. Then the pool's sync service syncs the
// file, a few of its bytes are changed on the data disk, its size and times
// kept, as a disk that rots does, and a scrub of the blocks no scrub has
// checked yet marks them damaged. The pool's page must then list the file,
// and Repair damaged files must give it back whole and leave nothing damaged.
// The pool's own scrubs check only blocks a day old or more, so that scrub
// is the parity-run the pool's services run, over SSH. Then SnapRAID's list
// of the pool's files is damaged, on one disk and on all of them, and the
// parity built from scratch must give the file back once more. Then one of
// the data disks fills up, and the pool must go on on the other. Last, a
// folder of the pool is backed up, lost and restored. The admin's password
// goes in passwordFile. All of it must finish within timeout.
func checkParity(ctx context.Context, s SSH, panel string, serials [3]string, passwordFile string, timeout, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	log.Printf("making a parity pool of the disks %s and %s, with %s for parity", serials[0], serials[1], serials[2])
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	p, err := signIn(ctx, s, panel, password)
	if err != nil {
		return err
	}
	id, err := p.makeParityPool(ctx, serials, every)
	if err != nil {
		return err
	}
	if err := useParity(ctx, s, p, id, every); err != nil {
		return errors.Join(err, parityLogs(ctx, s))
	}
	return restoreToPool(ctx, &appServer{
		session: p, trialServers: trialServers{host: &host{ssh: s, url: panel}}, scope: map[string]string{"level": "server"}, trialTimes: trialTimes{every: every},
	})
}

// useParity has the pool's page say how far a sync is, and the pool's
// parity give a file back, before and after it is built from scratch.
func useParity(ctx context.Context, s SSH, p *session, id string, every time.Duration) error {
	if err := showProgress(ctx, s, p, id, every); err != nil {
		return err
	}
	f, err := syncFile(ctx, s)
	if err != nil {
		return err
	}
	if err := repairDamage(ctx, s, p, id, f, every); err != nil {
		return err
	}
	log.Print("SnapRAID found the damaged file, and the pool's repair gave it back whole")
	if err := loseLists(ctx, s, p, id, every); err != nil {
		return err
	}
	if err := repairDamage(ctx, s, p, id, f, every); err != nil {
		return fmt.Errorf("with parity built from scratch: %w", err)
	}
	log.Print("the parity built from scratch gave the damaged file back whole too")
	return useBothDisks(ctx, s, p, id, every)
}

// useBothDisks fills one of the pool's disks, and checks that what is
// written, made and moved in the pool then finds room on the other. mergerfs
// first works as earlier versions of Racksail had it mounted, which kept a
// folder on one disk, and the panel must change that when it looks at the
// pool, without mounting it again.
func useBothDisks(ctx context.Context, s SSH, p *session, id string, every time.Duration) error {
	mounted, err := s.Script(ctx, oneDiskScript)
	if err != nil {
		return fmt.Errorf("having mergerfs keep folders on one disk: %w: %s", err, bytes.TrimSpace(mounted))
	}
	if err := p.lookAgain(ctx, id, every); err != nil {
		return fmt.Errorf("having the panel look at the pool with folders kept on one disk: %w", err)
	}
	now, err := s.Script(ctx, unionScript)
	switch {
	case err != nil:
		return fmt.Errorf("asking mergerfs what it works by: %w: %s", err, bytes.TrimSpace(now))
	case !bytes.Equal(now, mounted):
		return fmt.Errorf("mergerfs runs as %s, not as %s any more, so the pool was mounted again", bytes.TrimSpace(now), bytes.TrimSpace(mounted))
	}
	if out, err := s.Script(ctx, bothDisksScript); err != nil {
		return fmt.Errorf("with one of the pool's disks full: %w: %s", err, bytes.TrimSpace(out))
	}
	log.Print("with one of the pool's disks full, new files, folders and moves went on on the other")
	return nil
}

// restoreToPool backs a folder of the pool up, loses it and restores it while
// the backups' staging has less room than the folder takes: what goes to a
// pool is brought back there from the start. All of it must come back as it
// was, and nothing be left beside it.
func restoreToPool(ctx context.Context, a *appServer) error {
	if err := a.turnOn(ctx, "backups", a.every); err != nil {
		return err
	}
	if _, err := a.makeBackupKey(ctx); err != nil {
		return fmt.Errorf("making the key backups are encrypted with: %w", err)
	}
	b := tryBackups(a, poolFolder)
	var err error
	if b.destination, err = a.create(ctx, "/backups/destinations", map[string]any{"scope": a.scope, "spec": map[string]any{"name": "trial", "type": "local"}}); err != nil {
		return fmt.Errorf("adding a place for backups: %w", err)
	}
	if b.policy, err = a.create(ctx, "/backups/policies", map[string]any{"scope": a.scope, "spec": map[string]any{
		"name": "films", "target": map[string]any{"paths": []string{poolFolder}}, "frequency": "weekly", "paused": true, "destinations": []string{b.destination},
	}}); err != nil {
		return fmt.Errorf("adding a backup policy: %w", err)
	}
	if _, err := a.script(ctx, filmsScript); err != nil {
		return fmt.Errorf("filling a folder of the pool: %w", err)
	}
	was, err := a.script(ctx, poolHoldsScript)
	if err != nil {
		return fmt.Errorf("listing the folder of the pool: %w", err)
	}
	if err := a.finish(ctx, "/backups/policies/"+b.policy+"/actions/run"); err != nil {
		return fmt.Errorf("backing up a folder of the pool: %w", err)
	}
	points, err := b.points(ctx)
	if err != nil {
		return err
	}
	if len(points) != 1 {
		return fmt.Errorf("the panel lists the backups %q of the pool's folder, not one", points)
	}
	if _, err := a.script(ctx, loseFilmsScript); err != nil {
		return fmt.Errorf("losing the folder of the pool: %w", err)
	}
	if _, err := b.restore(ctx, points[0], poolFolder, false); err != nil {
		return fmt.Errorf("restoring a folder of the pool with little room in the staging: %w", err)
	}
	holds, err := a.script(ctx, poolHoldsScript)
	if err != nil {
		return fmt.Errorf("listing the restored folder of the pool: %w", err)
	}
	if err := differs(was, holds); err != nil {
		return fmt.Errorf("restoring a folder of the pool: %w", err)
	}
	left, err := a.script(ctx, leftOnPoolScript)
	if err != nil {
		return fmt.Errorf("looking for what a restore to the pool left behind: %w", err)
	}
	if left != "" {
		return fmt.Errorf("a restore to the pool left behind%s", quote(strings.Split(left, "\n")))
	}
	log.Print("a folder of the pool came back as it was, with less room in the staging than it takes")
	return nil
}

// makeParityPool turns the storage module on, makes the parity pool of disks
// picked from those the panel lists, and returns its ID.
func (p *session) makeParityPool(ctx context.Context, serials [3]string, every time.Duration) (string, error) {
	if err := p.turnOn(ctx, "storage", every); err != nil {
		return "", err
	}
	type disk struct {
		Serial    string
		Available bool
	}
	var inventory struct{ Disks []disk }
	if err := p.call(ctx, http.MethodGet, "/storage/inventory", nil, &inventory); err != nil {
		return "", fmt.Errorf("listing the disks: %w", err)
	}
	for _, serial := range serials {
		i := slices.IndexFunc(inventory.Disks, func(d disk) bool { return d.Serial == serial })
		switch {
		case i < 0:
			return "", fmt.Errorf("the panel doesn't list the disk %s: %+v", serial, inventory.Disks)
		case !inventory.Disks[i].Available:
			return "", fmt.Errorf("the disk %s isn't free for a pool; give the machine three disks more than the system takes, with -disks", serial)
		}
	}
	var set changeSet
	if err := p.call(ctx, http.MethodPost, "/storage/pools", map[string]any{"confirm": parityPool, "spec": paritySpec(serials)}, &set); err != nil {
		return "", fmt.Errorf("making the parity pool: %w", err)
	}
	if err := p.applied(ctx, set, every); err != nil {
		return "", fmt.Errorf("making the parity pool: %w", err)
	}
	id := set.made("storage.pool")
	if id == "" {
		return "", fmt.Errorf("the panel didn't say which pool it made: %+v", set)
	}
	return id, nil
}

// paritySpec is the parity pool's: XFS on two data disks and a parity disk.
func paritySpec(serials [3]string) map[string]any {
	return map[string]any{
		"name": parityPool, "type": "parity", "fileSystem": "xfs",
		"disks": []map[string]string{
			{"serial": serials[0], "role": "data"},
			{"serial": serials[1], "role": "data"},
			{"serial": serials[2], "role": "parity"},
		},
	}
}

// syncedFile is a file of the pool that its parity covers.
type syncedFile struct {
	// path is where it is on its data disk, and disk the disk's slot.
	path, disk string
	// whole is the SHA-256 of what was written to it.
	whole string
}

// showProgress stops a sync of the pool on its way, and has the pool's page
// say how far it is. Once the sync has gone on to its end the page must take
// that back by itself, long before the panel's regular look at everything.
func showProgress(ctx context.Context, s SSH, p *session, id string, every time.Duration) error {
	out, err := s.Script(ctx, stopSyncScript)
	if err != nil {
		return fmt.Errorf("stopping a sync of the pool on its way: %w: %s", err, bytes.TrimSpace(out))
	}
	if err := p.lookAgain(ctx, id, every); err != nil {
		return fmt.Errorf("having the panel look at the pool while a sync runs: %w", err)
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return progressShown(st), nil }); err != nil {
		return fmt.Errorf("the pool's page doesn't say how far the sync is, which said %s: %w", bytes.TrimSpace(out), err)
	}
	if out, err := s.Script(ctx, goOnScript); err != nil {
		return fmt.Errorf("having the sync go on: %w: %s", err, bytes.TrimSpace(out))
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return progressOver(st), nil }); err != nil {
		return fmt.Errorf("the pool's page doesn't say that the sync came to its end: %w", err)
	}
	log.Print("the pool's page said how far the sync was while it ran, and that it came to its end")
	return nil
}

// syncFile writes the file and has the pool's sync service sync it.
func syncFile(ctx context.Context, s SSH) (syncedFile, error) {
	var f syncedFile
	out, err := s.Run(ctx, writeScript)
	if err != nil {
		return f, fmt.Errorf("writing a file to the pool: %w: %s", err, bytes.TrimSpace(out))
	}
	if f.whole, err = sha256Of(out); err != nil {
		return f, err
	}
	// The pool's first parity build, of no files, may still run: starting
	// its service then waits for it, without a run of its own, and fails
	// when it did. The second start is a run of its own, which covers the
	// file.
	_, _ = s.Run(ctx, "sudo -n systemctl start "+syncUnit)
	if out, err := s.Run(ctx, "sudo -n systemctl start "+syncUnit); err != nil {
		return f, fmt.Errorf("syncing the pool's parity: %w: %s", err, bytes.TrimSpace(out))
	}
	out, err = s.Run(ctx, "sudo -n sh -c 'ls -d /mnt/racksail/"+parityPool+".disk*/"+damagedFile+"'")
	if err != nil {
		return f, fmt.Errorf("finding the file on its data disk: %w: %s", err, bytes.TrimSpace(out))
	}
	f.path = strings.TrimSpace(string(out))
	f.disk, err = slotOf(f.path)
	return f, err
}

// repairDamage damages the file on its data disk, has SnapRAID find the
// damage and the pool's page list it, and the pool's repair give the file
// back.
func repairDamage(ctx context.Context, s SSH, p *session, id string, f syncedFile, every time.Duration) error {
	out, err := s.Run(ctx, damageScript(f.path))
	if err != nil {
		return fmt.Errorf("damaging the file on %s: %w: %s", f.disk, err, bytes.TrimSpace(out))
	}
	if bad, err := sha256Of(out); err != nil || bad == f.whole {
		return fmt.Errorf("the file on %s didn't change: %s, %v", f.disk, bytes.TrimSpace(out), err)
	}
	log.Printf("damaged %s on %s, its size and times kept", damagedFile, f.disk)
	// SnapRAID ends the scrub with an error, as it finds the damage.
	scrubbed, _ := s.Run(ctx, "sudo -n racksail parity-run --lock "+parityPool+" -- scrub -p new")
	// The panel looks at a pool again when its settings change, and asks
	// SnapRAID then, since no run holds its lock.
	if err := p.lookAgain(ctx, id, every); err != nil {
		return fmt.Errorf("changing the pool's scrub share, to have the panel look at it again: %w", err)
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return damageListed(st, f.disk), nil }); err != nil {
		return fmt.Errorf("the pool's page doesn't list the damaged file: %w\nThe scrub said:\n%s", err, bytes.TrimSpace(scrubbed))
	}
	log.Printf("the pool's page lists %s on %s as damaged; repairing it", damagedFile, f.disk)
	var started struct{ Job string }
	if err := p.act(ctx, "/storage/pools/"+id+"/actions/repair", struct{}{}, &started, every); err != nil {
		return fmt.Errorf("repairing the damaged files: %w", err)
	}
	if err := p.waitJob(ctx, started.Job, every); err != nil {
		return err
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return repairedWhole(st, f.disk) }); err != nil {
		return err
	}
	out, err = s.Run(ctx, "sudo -n sha256sum "+f.path)
	if err != nil {
		return fmt.Errorf("reading the repaired file: %w: %s", err, bytes.TrimSpace(out))
	}
	if after, err := sha256Of(out); err != nil || after != f.whole {
		return fmt.Errorf("the repaired file isn't what was written: %s, not %s, %v", bytes.TrimSpace(out), f.whole, err)
	}
	return nil
}

// loseLists flips a bit of SnapRAID's list of the pool's files, as failing
// memory does: first in the copy SnapRAID reads, which the pool's sync must
// do without and write anew, and then in every copy, which the pool's page
// must say, until its parity is built from scratch.
func loseLists(ctx context.Context, s SSH, p *session, id string, every time.Duration) error {
	lists, err := contentFiles(ctx, s)
	if err != nil {
		return err
	}
	if err := flipBits(ctx, s, lists[:1]); err != nil {
		return err
	}
	if out, err := s.Run(ctx, "sudo -n systemctl start "+syncUnit); err != nil {
		return fmt.Errorf("the sync didn't go on with another copy of SnapRAID's list, with %s damaged: %w: %s", lists[0], err, bytes.TrimSpace(out))
	}
	if err := sameLists(ctx, s, lists); err != nil {
		return fmt.Errorf("the sync didn't write the damaged copy of SnapRAID's list anew: %w", err)
	}
	log.Printf("the sync went on without the damaged %s, and wrote it anew", lists[0])

	if err := flipBits(ctx, s, lists); err != nil {
		return err
	}
	if _, err := s.Run(ctx, "sudo -n systemctl start "+syncUnit); err == nil {
		return errors.New("the sync succeeded with every copy of SnapRAID's list damaged")
	}
	if err := p.lookAgain(ctx, id, every); err != nil {
		return fmt.Errorf("having the panel look at the pool with every list damaged: %w", err)
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return unreadableShown(st), nil }); err != nil {
		return fmt.Errorf("the pool's page doesn't say that SnapRAID can't read its list: %w", err)
	}
	log.Print("the pool's page says that SnapRAID can't read its list on any disk; building parity from scratch")
	if err := p.change(ctx, "/storage/pools/"+id+"/actions/build_parity", map[string]string{"confirm": parityPool}, every); err != nil {
		return fmt.Errorf("building parity from scratch: %w", err)
	}
	// The build is a run of the pool's sync service, which this waits for,
	// or runs once more when it is over.
	if out, err := s.Run(ctx, "sudo -n systemctl start "+syncUnit); err != nil {
		return fmt.Errorf("building parity from scratch: %w: %s", err, bytes.TrimSpace(out))
	}
	if err := p.lookAgain(ctx, id, every); err != nil {
		return fmt.Errorf("having the panel look at the pool with its parity built from scratch: %w", err)
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return builtAnew(st), nil }); err != nil {
		return fmt.Errorf("the pool's page doesn't show the parity built from scratch: %w", err)
	}
	if err := sameLists(ctx, s, lists); err != nil {
		return fmt.Errorf("with parity built from scratch: %w", err)
	}
	return nil
}

// contentFiles are the copies of SnapRAID's list of the pool's files, one on
// each of its disks, in the order SnapRAID looks for them.
func contentFiles(ctx context.Context, s SSH) ([]string, error) {
	out, err := s.Run(ctx, "sudo -n sed -n 's/^content //p' /etc/snapraid/racksail-"+parityPool+".conf")
	if err != nil {
		return nil, fmt.Errorf("finding SnapRAID's lists of the pool's files: %w: %s", err, bytes.TrimSpace(out))
	}
	lists := strings.Fields(string(out))
	if len(lists) != 3 {
		return nil, fmt.Errorf("SnapRAID keeps %d lists of the pool's files, not one on each of the three disks: %q", len(lists), out)
	}
	return lists, nil
}

// flipBits flips a bit in the middle of each file.
func flipBits(ctx context.Context, s SSH, files []string) error {
	if out, err := s.Run(ctx, "sudo -n sh -c '"+flipScript+"' flip "+strings.Join(files, " ")); err != nil {
		return fmt.Errorf("damaging %s: %w: %s", strings.Join(files, ", "), err, bytes.TrimSpace(out))
	}
	return nil
}

// flipScript flips the lowest bit of the byte in the middle of each file it
// is given.
const flipScript = `set -e
for f; do
	at=$(($(wc -c <"$f") / 2))
	bit=$(printf %03o $(($(od -An -tu1 -j "$at" -N 1 "$f") ^ 1)))
	printf "\\$bit" | dd of="$f" bs=1 seek="$at" conv=notrunc status=none
done
sync`

// sameLists checks that every copy of SnapRAID's list is the same, as each
// is after SnapRAID wrote them.
func sameLists(ctx context.Context, s SSH, lists []string) error {
	out, err := s.Run(ctx, "sudo -n sha256sum "+strings.Join(lists, " "))
	if err != nil {
		return fmt.Errorf("reading SnapRAID's lists: %w: %s", err, bytes.TrimSpace(out))
	}
	var first string
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	for i, line := range lines {
		sum, err := sha256Of(line)
		switch {
		case err != nil:
			return err
		case i == 0:
			first = sum
		case sum != first:
			return fmt.Errorf("SnapRAID's lists differ:\n%s", bytes.TrimSpace(out))
		}
	}
	if len(lines) != len(lists) {
		return fmt.Errorf("sha256sum read %d of SnapRAID's %d lists:\n%s", len(lines), len(lists), bytes.TrimSpace(out))
	}
	return nil
}

// writeScript writes 2 MiB of random data, eight of SnapRAID's blocks of
// 256 KiB, to the file in the pool, and prints its SHA-256.
const writeScript = `set -e
sudo -n mkdir -p /mnt/racksail/` + parityPool + `/e2e
sudo -n dd if=/dev/urandom of=/mnt/racksail/` + parityPool + `/` + damagedFile + ` bs=256K count=8 status=none
sync
sudo -n sha256sum /mnt/racksail/` + parityPool + `/` + damagedFile

// stopSyncScript writes a file that takes SnapRAID a moment to read, and
// freezes the sync that takes it up once that has noted how far it is, which
// it prints. systemd freezes no service that is still starting, as one of a
// single run is until its end, so the script asks the kernel itself.
// goOnScript lets the sync go on, and looks for what it left: its log must
// say that it was done, and not each second how far it was.
const (
	syncNote       = "/var/lib/racksail-agent/parity/" + parityPool + "/progress.json"
	stopSyncScript = `# Stops the pool's sync on its way.
set -e
# The pool's first parity build, of no files, may still run.
systemctl start ` + syncUnit + ` || true
mkdir -p /mnt/racksail/` + parityPool + `/long
head -c 1G /dev/urandom >/mnt/racksail/` + parityPool + `/long/film.mkv
sync
systemctl start --no-block ` + syncUnit + `
for i in $(seq 1200); do
	if [ -s ` + syncNote + ` ]; then
		echo 1 >"/sys/fs/cgroup$(systemctl show --property=ControlGroup --value ` + syncUnit + `)/cgroup.freeze"
		cat ` + syncNote + `
		exit
	fi
	sleep 0.1
done
echo "the sync never said how far it is"
exit 1
`
	goOnScript = `# Has the stopped sync go on.
set -e
echo 0 >"/sys/fs/cgroup$(systemctl show --property=ControlGroup --value ` + syncUnit + `)/cgroup.freeze"
systemctl start ` + syncUnit + `
if [ -e ` + syncNote + ` ]; then
	echo "it came to its end, and still says how far it is"
	exit 1
fi
said=$(mktemp)
journalctl --sync
journalctl --unit=` + syncUnit + ` --output=cat --all >"$said"
if ! grep -q '^100% completed, ' "$said" || grep '^ *[0-9]*%, [0-9]* MB' "$said"; then
	echo "its log doesn't say that it was done, or says each second how far it was:"
	tail -n 40 "$said"
	exit 1
fi
rm "$said"
`
)

// oneDiskScript has the pool's mergerfs keep a folder on the disk it was
// made on, as earlier versions of Racksail mounted it, and prints the ID of
// its process, as unionScript does.
const (
	oneDiskScript = `# Keeps the pool's folders on one disk.
exec python3 -I - <<'END'
import os
union = "/mnt/racksail/` + parityPool + `/.mergerfs"
os.setxattr(union, "user.mergerfs.category.create", b"epmfs")
os.setxattr(union, "user.mergerfs.ignorepponrename", b"false")
print(os.getxattr(union, "user.mergerfs.pid").decode())
END
`
	unionScript = `# Tells the pool's mergerfs from another.
exec python3 -I - <<'END'
import os
print(os.getxattr("/mnt/racksail/` + parityPool + `/.mergerfs", "user.mergerfs.pid").decode())
END
`
)

// bothDisksScript leaves 2 GiB free on the disk a folder of the pool is on,
// less than what mergerfs lets new files into. The folder's next file and a
// new one must go on the other disk. Then the first folder, which is on both
// disks, must move whole into one that is only on the other, and a file on
// the full disk get a second name in another such folder.
const bothDisksScript = `# Fills one of the pool's disks.
set -e
wrong() {
	echo "$1:"
	df /mnt/racksail/` + parityPool + `.disk*
	ls -lR /mnt/racksail/` + parityPool + `.disk*
	exit 1
}
cd /mnt/racksail/` + parityPool + `
mkdir spread
echo first >spread/first
full=$(ls -d /mnt/racksail/` + parityPool + `.disk*/spread)
free=$(df --output=avail --block-size=1 "$full" | tail -n 1)
fallocate -l $((free - 2 * 1024 * 1024 * 1024)) "$full/large"
echo second >spread/second || wrong "a folder whose disk is full takes no files"
if [ -e "$full/second" ]; then
	wrong "a new file went on the full disk"
fi
mkdir next names
if [ -e "${full%/*}/next" ] || [ -e "${full%/*}/names" ]; then
	wrong "a new folder went on the full disk"
fi
mv spread next/
if [ -e spread ] || [ ! -e next/spread/large ] || [ "$(cat next/spread/first next/spread/second)" != "first
second" ]; then
	wrong "a folder on both disks didn't move whole"
fi
ln next/spread/first names/first || wrong "a file on the full disk got no second name in a folder of the other"
rm -r next names
`

// poolFolder is the folder of the pool that is backed up and restored.
const poolFolder = "/mnt/racksail/" + parityPool + "/films"

// filmsScript makes that folder: a film with a second name in another folder
// and something noted beside its data, owners the server has no names for,
// other modes, and dates from years ago. poolHoldsScript lists all of that.
const (
	filmsScript = `# Fills a folder of the pool.
set -e
mkdir -p "` + poolFolder + `/one" "` + poolFolder + `/two"
cd "` + poolFolder + `"
head -c 150M /dev/urandom >one/film.mkv
ln one/film.mkv two/film.mkv
echo "Seen." >two/notes.txt
python3 -I -c 'import os; os.setxattr("one/film.mkv", "user.rating", b"5")'
chown 1234:2345 one one/film.mkv
chmod 2770 one
chmod 640 one/film.mkv
touch --date="2019-03-01 12:34:56.789012345 UTC" one/film.mkv two/notes.txt one two
`
	poolHoldsScript = `# Lists what is in that folder of the pool. mergerfs lets the kernel keep
# what it said about a file for a second, and for each of its names apart: a
# change made through the other name shows only then.
set -e
sleep 1.5
cd "` + poolFolder + `"
find . -printf '%y %m %U:%G %T+ %p\n' | LC_ALL=C sort -k 5
find . -type f -printf '%n %p\n' | LC_ALL=C sort -k 2
find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
python3 -I -c 'import os; print("rating", os.getxattr("one/film.mkv", "user.rating").decode())'
`
)

// loseFilmsScript loses that folder, and has the backups' staging be too
// small for it. leftOnPoolScript gives the staging its room back, and lists
// what a restore left there and on the pool.
const (
	loseFilmsScript = `# Loses that folder of the pool, and leaves the staging little room.
set -e
rm -r "` + poolFolder + `"
mkdir -p -m 700 /var/lib/racksail/backups/staging
mount -t tmpfs -o size=64m,mode=700 tmpfs /var/lib/racksail/backups/staging
`
	leftOnPoolScript = `# Lists what a restore to the pool left behind.
set -e
for left in /var/lib/racksail/backups/staging/* /mnt/racksail/` + parityPool + `*/.racksail-restore; do
	if [ -e "$left" ]; then
		echo "$left"
	fi
done
umount /var/lib/racksail/backups/staging
`
)

// damageScript changes 64 bytes of the file at path, 300,800 bytes in, in
// its second block, keeping its size and times, so SnapRAID can't take it
// for changed, and prints its SHA-256.
func damageScript(path string) string {
	return `set -e
F='` + path + `'
sudo -n touch -r "$F" ` + parityTimes + `
sudo -n dd if=/dev/urandom of="$F" bs=64 count=1 seek=4700 conv=notrunc status=none
sudo -n touch -r ` + parityTimes + ` "$F"
sync
sudo -n sha256sum "$F"`
}

// sha256Of reads the hash from what sha256sum printed.
func sha256Of(out []byte) (string, error) {
	fields := strings.Fields(string(out))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", fmt.Errorf("sha256sum printed %q", bytes.TrimSpace(out))
	}
	return fields[0], nil
}

var slotPattern = regexp.MustCompile(`^/mnt/racksail/` + parityPool + `\.(disk[0-9]+)/` + regexp.QuoteMeta(damagedFile) + `$`)

// slotOf is the slot of the data disk that holds the file at path, which is
// also the disk's name to SnapRAID.
func slotOf(path string) (string, error) {
	m := slotPattern.FindStringSubmatch(path)
	if m == nil {
		return "", fmt.Errorf("the file isn't on exactly one of the pool's data disks: %q", path)
	}
	return m[1], nil
}

// lookAgain has the panel look at the pool again, as a change of its
// settings does: the share of the pool each scrub checks goes from 8% to
// 9%, which runs nothing.
func (p *session) lookAgain(ctx context.Context, id string, every time.Duration) error {
	var pool struct{ Spec map[string]any }
	if err := p.call(ctx, http.MethodGet, "/storage/pools/"+id, nil, &pool); err != nil {
		return err
	}
	share := 9
	if pct, _ := pool.Spec["scrubPercent"].(float64); pct == 9 {
		share = 10
	}
	pool.Spec["scrubPercent"] = share
	return p.apply(ctx, http.MethodPut, "/storage/pools/"+id, map[string]any{"spec": pool.Spec}, every)
}

// waitParity reads the pool until check finds what it waits for, and says
// what it saw last when the time is up, rather than the read the time cut
// short. An error from check ends it at once.
func (p *session) waitParity(ctx context.Context, id string, every time.Duration, check func(parityState) (string, error)) error {
	last := "nothing yet"
	for {
		var st parityState
		if err := p.call(ctx, http.MethodGet, "/storage/pools/"+id, nil, &st); err != nil {
			if ctx.Err() == nil {
				last = err.Error()
			}
		} else {
			why, err := check(st)
			switch {
			case err != nil:
				return err
			case why == "":
				return nil
			}
			last = why
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", last, context.Cause(ctx))
		case <-time.After(every):
		}
	}
}

// waitJob waits for the repair's job to succeed.
func (p *session) waitJob(ctx context.Context, id string, every time.Duration) error {
	for {
		var job struct {
			State    string
			Progress struct{ Message string }
			Error    struct{ Message string }
		}
		if err := p.call(ctx, http.MethodGet, "/jobs/"+id, nil, &job); err != nil {
			return fmt.Errorf("following the repair's job: %w", err)
		}
		switch job.State {
		case "succeeded":
			log.Printf("the repair's job succeeded: %s", job.Progress.Message)
			return nil
		case "queued", "running":
		default:
			return fmt.Errorf("the repair's job %s: %s", job.State, job.Error.Message)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the repair's job is still %s: %s: %w", job.State, job.Progress.Message, context.Cause(ctx))
		case <-time.After(every):
		}
	}
}

// parityState is what the pool's page shows of its parity.
type parityState struct {
	Status struct {
		Health      string   `json:"health"`
		Problems    []string `json:"problems"`
		ParityBuilt bool     `json:"parityBuilt"`
		Parity      *struct {
			Sync       string `json:"sync"`
			Synced     bool   `json:"synced"`
			Unreadable bool   `json:"unreadable"`
			Building   bool   `json:"building"`
			Errors     int    `json:"errors"`
			Repair     string `json:"repair"`
			Progress   *struct {
				Run     string `json:"run"`
				Percent int    `json:"percent"`
			} `json:"progress"`
			Damaged *struct {
				Files snapraidFiles `json:"files"`
			} `json:"damaged"`
			Repaired *struct {
				Fixed         int           `json:"fixed"`
				Left          int           `json:"left"`
				Failed        string        `json:"failed"`
				Recovered     snapraidFiles `json:"recovered"`
				Unrecoverable snapraidFiles `json:"unrecoverable"`
			} `json:"repaired"`
		} `json:"parity"`
	} `json:"status"`
}

// snapraidFiles are files SnapRAID named, the first of them, and how many
// there are.
type snapraidFiles struct {
	Count int `json:"count"`
	Files []struct {
		Disk string `json:"disk"`
		Path string `json:"path"`
	} `json:"files"`
}

// has reports whether the files name the one at path on disk.
func (f snapraidFiles) has(disk, path string) bool {
	return slices.ContainsFunc(f.Files, func(file struct {
		Disk string `json:"disk"`
		Path string `json:"path"`
	}) bool {
		return file.Disk == disk && file.Path == path
	})
}

// progressShown says what keeps the pool's page from showing how far the
// sync is, or nothing once it does.
func progressShown(st parityState) string {
	switch p := st.Status.Parity; {
	case p == nil:
		return "the pool shows no parity"
	case p.Sync != "running":
		return fmt.Sprintf("the pool's sync is %s", p.Sync)
	case p.Progress == nil || p.Progress.Run != "sync":
		return fmt.Sprintf("the pool's sync runs, and is this far: %+v", p.Progress)
	}
	return ""
}

// progressOver says what keeps the pool's page from showing that the sync
// came to its end, or nothing once it does.
func progressOver(st parityState) string {
	switch p := st.Status.Parity; {
	case p == nil:
		return "the pool shows no parity"
	case p.Sync == "running" || p.Progress != nil:
		return fmt.Sprintf("the pool's sync is %s, and this far: %+v", p.Sync, p.Progress)
	case !p.Synced:
		return "the pool's parity isn't up to date"
	}
	return ""
}

// damageListed says what keeps the pool's page from listing the damaged
// file on its disk, or nothing once it does.
func damageListed(st parityState, disk string) string {
	p := st.Status.Parity
	switch {
	case p == nil:
		return "the pool shows no parity"
	case p.Errors == 0:
		return "SnapRAID counts no damaged blocks"
	case p.Damaged == nil:
		return "the pool lists no damaged files"
	case !p.Damaged.Files.has(disk, damagedFile):
		return fmt.Sprintf("the pool lists %+v as damaged, not %s on %s", p.Damaged.Files, damagedFile, disk)
	}
	return ""
}

// repairedWhole says what keeps the pool's page from showing the file
// repaired and nothing damaged, or nothing once it does. A repair that
// failed, or couldn't give the file back, is an error no waiting puts
// right.
func repairedWhole(st parityState, disk string) (string, error) {
	p := st.Status.Parity
	switch {
	case p == nil:
		return "the pool shows no parity", nil
	case p.Repair == "running":
		return "the repair still runs", nil
	case p.Repaired == nil:
		return "the pool shows no repair", nil
	case p.Repaired.Failed != "":
		return "", fmt.Errorf("the repair failed: %s", p.Repaired.Failed)
	case p.Repaired.Unrecoverable.Count > 0:
		return "", fmt.Errorf("the repair couldn't give back %+v", p.Repaired.Unrecoverable)
	case !p.Repaired.Recovered.has(disk, damagedFile):
		return "", fmt.Errorf("the repair repaired %+v, not %s on %s", p.Repaired.Recovered, damagedFile, disk)
	case p.Damaged != nil && p.Damaged.Files.Count > 0:
		return fmt.Sprintf("the pool still lists %+v as damaged", p.Damaged.Files), nil
	case p.Errors > 0:
		return fmt.Sprintf("SnapRAID still counts %d damaged blocks", p.Errors), nil
	}
	return "", nil
}

// unreadableShown says what keeps the pool's page from saying that SnapRAID
// can't read its list of the pool's files, or nothing once it does.
func unreadableShown(st parityState) string {
	switch p := st.Status.Parity; {
	case p == nil:
		return "the pool shows no parity"
	case !p.Unreadable || !slices.Contains(st.Status.Problems, "parity_unreadable"):
		return fmt.Sprintf("the pool is %s, with the problems %q", st.Status.Health, st.Status.Problems)
	}
	return ""
}

// builtAnew says what keeps the pool's page from showing the parity built
// and the pool healthy, or nothing once it does.
func builtAnew(st parityState) string {
	switch p := st.Status.Parity; {
	case p == nil:
		return "the pool shows no parity"
	case p.Building || !st.Status.ParityBuilt:
		return "the pool's parity is still being built"
	case !p.Synced:
		return "the pool's parity isn't up to date"
	case st.Status.Health != "healthy" || len(st.Status.Problems) > 0:
		return fmt.Sprintf("the pool is %s, with the problems %q", st.Status.Health, st.Status.Problems)
	}
	return ""
}

// parityLogs is what the server says of the pool's runs, and the notes they
// left for the panel, for a check that failed.
func parityLogs(ctx context.Context, s SSH) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	out, _ := s.Run(ctx, `sudo -n journalctl --no-pager -n 200 -u 'racksail-snapraid-`+parityPool+`-*'; `+
		`sudo -n sh -c 'for f in /var/lib/racksail-agent/parity/`+parityPool+`/*; do echo "$f:"; cat "$f"; echo; done'; `+
		`sudo -n snapraid --conf /etc/snapraid/racksail-`+parityPool+`.conf status`)
	return fmt.Errorf("the pool's runs and their notes:\n%s", bytes.TrimSpace(out))
}
