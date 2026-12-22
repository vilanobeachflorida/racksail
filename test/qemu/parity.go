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
// data went bad on its disk. The pool's sync service syncs the file, then a
// few of its bytes are changed on the data disk, its size and times kept,
// as a disk that rots does, and a scrub of the blocks no scrub has checked
// yet marks them damaged. The pool's page must then list the file, and
// Repair damaged files must give it back whole and leave nothing damaged.
// The pool's own scrubs check only blocks a day old or more, so that scrub
// is the parity-run the pool's services run, over SSH. The admin's password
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
	if err := repairDamage(ctx, s, p, id, every); err != nil {
		return errors.Join(err, parityLogs(ctx, s))
	}
	log.Print("SnapRAID found the damaged file, and the pool's repair gave it back whole")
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

// repairDamage writes the file and syncs it, damages it on its data disk,
// has SnapRAID find the damage and the pool's page list it, and the pool's
// repair give the file back.
func repairDamage(ctx context.Context, s SSH, p *session, id string, every time.Duration) error {
	out, err := s.Run(ctx, writeScript)
	if err != nil {
		return fmt.Errorf("writing a file to the pool: %w: %s", err, bytes.TrimSpace(out))
	}
	whole, err := sha256Of(out)
	if err != nil {
		return err
	}
	// The pool's first parity build, of no files, may still run: starting
	// its service then waits for it, without a run of its own, and fails
	// when it did. The second start is a run of its own, which covers the
	// file.
	_, _ = s.Run(ctx, "sudo -n systemctl start "+syncUnit)
	if out, err := s.Run(ctx, "sudo -n systemctl start "+syncUnit); err != nil {
		return fmt.Errorf("syncing the pool's parity: %w: %s", err, bytes.TrimSpace(out))
	}
	out, err = s.Run(ctx, "sudo -n sh -c 'ls -d /mnt/racksail/"+parityPool+".disk*/"+damagedFile+"'")
	if err != nil {
		return fmt.Errorf("finding the file on its data disk: %w: %s", err, bytes.TrimSpace(out))
	}
	path := strings.TrimSpace(string(out))
	disk, err := slotOf(path)
	if err != nil {
		return err
	}
	if out, err = s.Run(ctx, damageScript(path)); err != nil {
		return fmt.Errorf("damaging the file on %s: %w: %s", disk, err, bytes.TrimSpace(out))
	}
	if bad, err := sha256Of(out); err != nil || bad == whole {
		return fmt.Errorf("the file on %s didn't change: %s, %v", disk, bytes.TrimSpace(out), err)
	}
	log.Printf("damaged %s on %s, its size and times kept", damagedFile, disk)
	// SnapRAID ends the scrub with an error, as it finds the damage.
	scrubbed, _ := s.Run(ctx, "sudo -n racksail parity-run --lock "+parityPool+" -- scrub -p new")
	// The panel looks at a pool again when its settings change, and asks
	// SnapRAID then, since no run holds its lock.
	if err := p.lookAgain(ctx, id, every); err != nil {
		return fmt.Errorf("changing the pool's scrub share, to have the panel look at it again: %w", err)
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return damageListed(st, disk), nil }); err != nil {
		return fmt.Errorf("the pool's page doesn't list the damaged file: %w\nThe scrub said:\n%s", err, bytes.TrimSpace(scrubbed))
	}
	log.Printf("the pool's page lists %s on %s as damaged; repairing it", damagedFile, disk)
	var started struct{ Job string }
	if err := p.act(ctx, "/storage/pools/"+id+"/actions/repair", struct{}{}, &started, every); err != nil {
		return fmt.Errorf("repairing the damaged files: %w", err)
	}
	if err := p.waitJob(ctx, started.Job, every); err != nil {
		return err
	}
	if err := p.waitParity(ctx, id, every, func(st parityState) (string, error) { return repairedWhole(st, disk) }); err != nil {
		return err
	}
	out, err = s.Run(ctx, "sudo -n sha256sum "+path)
	if err != nil {
		return fmt.Errorf("reading the repaired file: %w: %s", err, bytes.TrimSpace(out))
	}
	if after, err := sha256Of(out); err != nil || after != whole {
		return fmt.Errorf("the repaired file isn't what was written: %s, not %s, %v", bytes.TrimSpace(out), whole, err)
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
		Parity *struct {
			Errors  int    `json:"errors"`
			Repair  string `json:"repair"`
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
