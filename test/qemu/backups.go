package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// trialFolder is the folder that is backed up: what the items made to try
// restic back up, and what checkBackups does.
const trialFolder = "/srv/racksail/trial"

// A folder that lies directly on a pool is in no subvolume of its own, like
// the shares of a pool that comes from another server. The snapshot it is
// backed up from has everything else that lies there: another folder, and the
// backups themselves when they go to the same pool.
const (
	poolTrial       = "/mnt/racksail/" + poolName + "/trial"
	besidePoolTrial = "/mnt/racksail/" + poolName + "/beside"
	poolBackups     = "/mnt/racksail/" + poolName + "/backups"
)

// trialFile is a file in it that restores bring back alone. On its way to
// restic, a shell, systemd and restic's own patterns would each read some of
// its name as something else. trialFileQuoted is the name for a shell.
const (
	trialFile       = `Fotos/Grüße [aus] Köln/Was? Don't "100%" \* $HOME.txt`
	trialFileQuoted = `'Fotos/Grüße [aus] Köln/Was? Don'\''t "100%" \* $HOME.txt'`
)

// fillScript changes what is in the folder, which it is given with how often
// that was: a folder in a folder, owners the server has no names for, other
// modes, something noted beside a file's data, a file from years ago, a link,
// and more random data than restic packs into one of its files. One folder is
// a Btrfs subvolume where that can be, which a snapshot of what is around it
// doesn't hold. Every second time its name keeps the backup from reading it
// from a snapshot of its own. The script says what filesystem it is on.
const fillScript = `# Changes the folder that is backed up.
set -e
mkdir -p "$2/Filme"
cd "$2"
file=` + trialFileQuoted + `
mkdir -p "${file%/*}"
printf 'So war es beim %s. Mal.\n' "$1" >"$file"
echo "$1" >>journal
python3 -I -c 'import os, sys; os.setxattr("journal", "user.note", os.fsencode(sys.argv[1]))' "gelesen $1"
chown 1234:2345 journal "${file%/*}"
chmod 640 journal
chmod 2770 "${file%/*}"
head -c 20M /dev/urandom >"Fotos/$1.raw"
touch --date="2019-03-0$1 12:34:56.789012345 UTC" "Fotos/$1.raw"
rm -f "Fotos/$(($1 - 2)).raw"
ln -sfn "$file" latest
on=$(stat --file-system --format=%T .)
film="Filme/Film-$1"
if [ $(($1 % 2)) = 0 ]; then
	film="Filme/Film.[1080p] $1"
fi
if [ "$on" = btrfs ] && [ ! -e "$film" ]; then
	btrfs subvolume create "$film" >/dev/null
fi
mkdir -p "$film"
echo "Abspann $1" >"$film/Abspann.txt"
chown 2345:1234 "$film"
chmod 2750 "$film"
rm -rf "Filme/Film-$(($1 - 2))" "Filme/Film.[1080p] $(($1 - 2))"
echo "$on"
`

// readsLive reports whether a backup reads the folder as it is, rather than
// from snapshots, once it was filled so many times on a filesystem.
func readsLive(on string, times int) bool { return on != "btrfs" || times%2 == 0 }

// holdsScript lists what is in a folder: of each thing the type, the mode, the
// owner, when it last changed and where a link leads, of each file the
// checksum, and of each thing what is noted beside its data, such as who else
// may read it. It goes by their paths, in the first list the fifth field and
// what follows.
const holdsScript = `# Lists what is in a folder that is backed up.
set -e
cd "$1"
find . -printf '%y %m %U:%G %T+ %p %l\n' | LC_ALL=C sort -k 5
find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
find . -print0 | LC_ALL=C sort -z | python3 -I -c '
import os, sys
for path in sys.stdin.buffer.read().split(b"\0")[:-1]:
    for name in sorted(os.listxattr(path, follow_symlinks=False)):
        print(os.fsdecode(path), name, os.getxattr(path, name, follow_symlinks=False))'
`

// folderTime is when a folder last changed, as holdsScript lists it: losing
// something in it and bringing that back changes it.
var folderTime = regexp.MustCompile(`(?m)^(d \S+ \S+) \S+`)

// emptyScript loses a folder, and loseScript the file that comes back alone,
// with the folder that one is in.
const (
	emptyScript = `# Loses a folder that is backed up.
rm -rf "$1"
`
	loseScript = `# Loses one file of the folder that is backed up.
set -e
cd "$1"
file=` + trialFileQuoted + `
rm -r "${file%/*}"
`
)

// changeScript changes what a restore puts back: contents, owners, modes, a
// note and a link. Nothing is lost or added, which neither would undo.
const changeScript = `# Changes what was backed up.
set -e
cd "$1"
file=` + trialFileQuoted + `
echo "Nicht so." >>journal
python3 -I -c 'import os; os.setxattr("journal", "user.note", b"nicht so")'
echo "Nicht so." >"$file"
chown 0:0 journal "${file%/*}"
chmod 600 journal
chmod 700 "${file%/*}"
ln -sfn journal latest
for film in Filme/*; do
	echo "Nicht so." >"$film/Abspann.txt"
	chown 0:0 "$film"
	chmod 755 "$film"
done
`

// leftScript lists what backups and restores have to clear away.
// subvolumesScript says where the agent's list of the subvolumes on a folder's
// disk isn't what btrfs says of each. Whoever owns a subvolume names it, so
// one in the folder has a name that looks like more of btrfs's own list. It
// asks at the agent's socket itself, since a new server has no curl.
const (
	leftScript = `# Lists what backups left behind.
for left in /.snapshots/racksail/bkrun_* /mnt/racksail/*/.snapshots/racksail/bkrun_* \
	/srv/racksail/.racksail-restore /mnt/racksail/*/.racksail-restore /var/lib/racksail/backups/staging/*; do
	if [ -e "$left" ]; then
		echo "$left"
	fi
done
`
	subvolumesScript = `# Compares the agent's list of subvolumes with what btrfs says of each.
set -e
odd=$(printf '%s/odd\nID 999999 gen 7 top level 5 path @srv' "$1")
btrfs subvolume create "$odd" >/dev/null
trap 'btrfs subvolume delete "$odd/in it" "$odd" >/dev/null' EXIT
btrfs subvolume create "$odd/in it" >/dev/null
python3 -I - "$1" "$2" <<'END'
import http.client, json, os, re, socket, subprocess, sys

def run(*command):
    env = dict(os.environ, LC_ALL="C.UTF-8", TZ="UTC")
    return subprocess.run(command, check=True, stdout=subprocess.PIPE, encoding="utf-8", env=env).stdout

agent = http.client.HTTPConnection("localhost")
agent.sock = socket.socket(socket.AF_UNIX)
agent.sock.connect(sys.argv[2])
agent.request("POST", "/v1/ops/ListSubvolumes", json.dumps({"mount": sys.argv[1]}), {"Content-Type": "application/json"})
answer = agent.getresponse()
said = answer.read().decode()
if answer.status != 200:
    sys.exit("it answered with %d: %s" % (answer.status, said))
listed = json.loads(said)["subvolumes"]
there = {int(id) for id in re.findall(r"^ID (\d+) ", run("btrfs", "subvolume", "list", "--", sys.argv[1]), re.M)}
there.discard(999999)
if there != {sv["id"] for sv in listed}:
    print("btrfs lists", sorted(there), "and the agent", sorted(sv["id"] for sv in listed))
for sv in listed:
    shown = run("btrfs", "subvolume", "show", "--", sv["path"])
    says = dict(re.findall(r"^\t([^:]+): *\t+(.*)$", shown, re.M))
    for what, agent in {
        "Subvolume ID": str(sv["id"]),
        "UUID": sv.get("uuid", "-"),
        "Parent UUID": sv.get("parentUuid", "-"),
        "Received UUID": sv.get("receivedUuid", "-"),
        "Creation time": sv.get("createdAt", "")[:19].replace("T", " ") + " +0000",
        "Flags": "readonly" if sv["readOnly"] else "-",
    }.items():
        if says.get(what) != agent:
            print("%s: btrfs has %s as the %s, and the agent %s" % (sv["path"], says.get(what), what, agent))
END
`
)

// backupTrial has restic back a folder up and restore it.
type backupTrial struct {
	*appServer
	folder              string
	destination, policy string
	// held is what the folder held in each backup that the panel still has,
	// by the backup's ID, and times how often the folder was filled.
	held  map[string]string
	times int
	// on is the filesystem the folder is on.
	on string
}

// tryBackups returns what backs a folder up and restores it.
func tryBackups(a *appServer, folder string) *backupTrial {
	return &backupTrial{appServer: a, folder: folder, held: map[string]string{}}
}

// checkBackups backs a folder up and restores it on a server, as the panel's
// first admin, whose password goes in passwordFile, within timeout. On Btrfs
// it also has a restore replace what is there, puts that back from the
// snapshot the restore took of it, does all of that with the site of an
// account that has a quota, too, takes another of its sites back to the
// release that was live, and checks that nothing is left of the backups' own
// snapshots and that the agent knows every subvolume.
func checkBackups(ctx context.Context, s SSH, panel, passwordFile string, timeout, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	log.Print("backing a folder up and restoring it")
	b, err := startBackups(ctx, s, panel, passwordFile, trialFolder, map[string]any{"name": "trial", "type": "local"}, every)
	if err != nil {
		return err
	}
	if err := b.use(ctx, ""); err != nil {
		return err
	}
	if b.on != "btrfs" {
		log.Printf("every backup came back as it was; on %s there are no snapshots to put back what a restore replaces", b.on)
		return nil
	}
	if err := b.putBack(ctx); err != nil {
		return err
	}
	if err := b.account(ctx); err != nil {
		return fmt.Errorf("with an account's site: %w", err)
	}
	if err := b.leftNothing(ctx); err != nil {
		return err
	}
	if err := b.subvolumes(ctx); err != nil {
		return err
	}
	log.Print("every backup came back as it was, and so did what a restore replaced")
	return nil
}

// checkPoolBackups does the same, but for the account's site, with a folder
// that lies directly on the pool that checkPool made, and backs it up to the
// pool, too. What lies beside it there has to stay as it is.
func checkPoolBackups(ctx context.Context, s SSH, panel, passwordFile string, timeout, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	log.Print("backing a folder of the pool up and restoring it")
	b, err := startBackups(ctx, s, panel, passwordFile, poolTrial, map[string]any{"name": "trial", "type": "local", "local": map[string]string{"path": poolBackups}}, every)
	if err != nil {
		return err
	}
	if _, err := b.script(ctx, fillScript, "1", besidePoolTrial); err != nil {
		return fmt.Errorf("filling the folder beside it: %w", err)
	}
	beside, err := b.script(ctx, holdsScript, besidePoolTrial)
	if err != nil {
		return fmt.Errorf("listing the folder beside it: %w", err)
	}
	if err := b.use(ctx, ""); err != nil {
		return err
	}
	if b.on != "btrfs" {
		return fmt.Errorf("it's on %s, not on Btrfs", b.on)
	}
	if err := b.putBack(ctx); err != nil {
		return err
	}
	if err := b.compare(ctx, besidePoolTrial, beside); err != nil {
		return fmt.Errorf("the folder beside it: %w", err)
	}
	if err := b.leftNothing(ctx); err != nil {
		return err
	}
	if err := b.subvolumes(ctx); err != nil {
		return err
	}
	log.Print("every backup of the pool's folder came back as it was, and so did what a restore replaced")
	return nil
}

// startBackups signs in as the panel's first admin, whose password goes in
// passwordFile, turns backups on, and has them take a folder to a place.
func startBackups(ctx context.Context, s SSH, panel, passwordFile, folder string, place map[string]any, every time.Duration) (*backupTrial, error) {
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return nil, err
	}
	p, err := signIn(ctx, s, panel, password)
	if err != nil {
		return nil, err
	}
	if err := p.turnOn(ctx, "backups", every); err != nil {
		return nil, err
	}
	a := &appServer{session: p, trialServers: trialServers{host: &host{ssh: s, url: panel}}, scope: map[string]string{"level": "server"}, trialTimes: trialTimes{every: every}}
	if _, err := a.makeBackupKey(ctx); err != nil {
		return nil, fmt.Errorf("making the key backups are encrypted with: %w", err)
	}
	destination, err := a.create(ctx, "/backups/destinations", map[string]any{"scope": a.scope, "spec": place})
	if err != nil {
		return nil, fmt.Errorf("adding a place for backups: %w", err)
	}
	if _, err := a.create(ctx, "/backups/policies", map[string]any{"scope": a.scope, "spec": map[string]any{
		"name": "trial", "target": map[string]any{"paths": []string{folder}}, "frequency": "weekly", "paused": true,
		"keep": map[string]int{"last": 3}, "destinations": []string{destination},
	}}); err != nil {
		return nil, fmt.Errorf("adding a backup policy: %w", err)
	}
	return tryBackups(a, folder), nil
}

// leftNothing checks that nothing is left of the backups' own snapshots and of
// what restores worked with.
func (b *backupTrial) leftNothing(ctx context.Context) error {
	left, err := b.script(ctx, leftScript)
	if err != nil {
		return fmt.Errorf("looking for what backups left behind: %w", err)
	}
	if left != "" {
		return fmt.Errorf("backups and restores left behind%s", quote(strings.Split(left, "\n")))
	}
	return nil
}

// subvolumes checks that the agent lists the subvolumes on the folder's disk as
// they are: where, which of them are read-only, and when each was made, which
// decides when the daily clean-up deletes a snapshot.
func (b *backupTrial) subvolumes(ctx context.Context) error {
	differ, err := b.script(ctx, subvolumesScript, b.folder, system.AgentSocket)
	if err != nil {
		return fmt.Errorf("asking the agent which subvolumes there are: %w", err)
	}
	if differ != "" {
		return fmt.Errorf("the agent lists other subvolumes than there are%s", quote(strings.Split(differ, "\n")))
	}
	return nil
}

// use restores the backups that a use before made, with another release of
// restic maybe, then backs the folder up twice, has restic delete what isn't
// kept any more and check the rest, and restores all that is left. Without a
// release, any will do.
func (b *backupTrial) use(ctx context.Context, release string) error {
	if err := b.until(ctx, func(ctx context.Context) error {
		destination, err := only[struct {
			ID     string
			Status struct{ Restic string }
		}](ctx, b.appServer, "/backups/destinations")
		b.destination = destination.ID
		switch opened := destination.Status.Restic; {
		case err != nil:
			return err
		case opened == "":
			return errors.New("the panel doesn't say that restic opened the backups")
		case release != "" && opened != release:
			return fmt.Errorf("the panel says that restic %q opened the backups last, not %q", opened, release)
		}
		return nil
	}); err != nil {
		return err
	}
	policy, err := only[struct {
		ID   string
		Spec struct{ Keep struct{ Last int } }
	}](ctx, b.appServer, "/backups/policies")
	if err != nil {
		return err
	}
	b.policy = policy.ID
	if err := b.restoreAll(ctx, len(b.held)); err != nil {
		return err
	}
	for range 2 {
		if err := b.backUp(ctx); err != nil {
			return fmt.Errorf("backing up: %w", err)
		}
	}
	for _, action := range []string{"prune", "check"} {
		if err := b.finish(ctx, "/backups/destinations/"+b.destination+"/actions/"+action); err != nil {
			return fmt.Errorf("having restic %s the backups: %w", action, err)
		}
	}
	return b.restoreAll(ctx, min(len(b.held), policy.Spec.Keep.Last))
}

// points lists the backups the panel has, the newest first.
func (b *backupTrial) points(ctx context.Context) ([]string, error) {
	var list struct{ Points []struct{ ID string } }
	if err := b.call(ctx, http.MethodGet, "/backups/points?source=backup&destination="+b.destination, nil, &list); err != nil {
		return nil, err
	}
	var out []string
	for _, p := range list.Points {
		out = append(out, p.ID)
	}
	return out, nil
}

// backUp changes the folder and backs it up.
func (b *backupTrial) backUp(ctx context.Context) error {
	b.times++
	on, err := b.script(ctx, fillScript, strconv.Itoa(b.times), b.folder)
	if err != nil {
		return fmt.Errorf("filling the folder: %w", err)
	}
	b.on = on
	holds, err := b.script(ctx, holdsScript, b.folder)
	if err != nil {
		return fmt.Errorf("listing the folder: %w", err)
	}
	point, err := b.run(ctx, b.policy, readsLive(on, b.times))
	if err != nil {
		return err
	}
	b.held[point] = holds
	return nil
}

// run has a policy back up what it takes, which has to be read as it is when
// live is set and otherwise from snapshots, and returns the restore point.
func (b *backupTrial) run(ctx context.Context, policy string, live bool) (string, error) {
	before, err := b.points(ctx)
	if err != nil {
		return "", err
	}
	job, err := b.start(ctx, "/backups/policies/"+policy+"/actions/run")
	if err != nil {
		return "", err
	}
	if err := b.done(ctx, job); err != nil {
		return "", err
	}
	var ran struct {
		Status struct {
			Last struct{ Outcome, Message string }
		}
	}
	if err := b.call(ctx, http.MethodGet, "/backups/policies/"+policy, nil, &ran); err != nil {
		return "", err
	}
	if last := ran.Status.Last; last.Outcome != "succeeded" {
		return "", fmt.Errorf("the run was %s: %s", last.Outcome, last.Message)
	}
	switch said, err := b.said(ctx, job, "Reading files as they are, not from a snapshot"); {
	case err != nil:
		return "", err
	case said && !live:
		return "", errors.New("it read the files as they are, not from snapshots")
	case live && !said:
		return "", errors.New("its log doesn't say that it read the files as they are")
	}
	after, err := b.points(ctx)
	if err != nil {
		return "", err
	}
	if len(after) == 0 || slices.Contains(before, after[0]) {
		return "", errors.New("the panel doesn't list it")
	}
	return after[0], nil
}

// said reports whether a job's log has a line with this message.
func (b *backupTrial) said(ctx context.Context, job, message string) (bool, error) {
	var log struct{ Lines []struct{ Message string } }
	if err := b.call(ctx, http.MethodGet, "/jobs/"+job+"/logs", nil, &log); err != nil {
		return false, err
	}
	for _, line := range log.Lines {
		if line.Message == message {
			return true, nil
		}
	}
	return false, nil
}

// restoreAll restores the backups that the panel still has, which have to be
// so many, the oldest first and each after the folder is lost, and compares
// what comes back. Then it loses one file, and restores it from the newest.
func (b *backupTrial) restoreAll(ctx context.Context, want int) error {
	points, err := b.points(ctx)
	if err != nil {
		return err
	}
	maps.DeleteFunc(b.held, func(point, _ string) bool { return !slices.Contains(points, point) })
	if len(b.held) != want {
		return fmt.Errorf("the panel has %d of the backups, not %d", len(b.held), want)
	}
	newest := ""
	for _, point := range slices.Backward(points) {
		if _, ok := b.held[point]; !ok {
			continue
		}
		newest = point
		if _, err := b.script(ctx, emptyScript, b.folder); err != nil {
			return err
		}
		if _, err := b.restore(ctx, point, b.folder, false); err != nil {
			return fmt.Errorf("restoring the backup %s: %w", point, err)
		}
		if err := b.compare(ctx, b.folder, b.held[point]); err != nil {
			return fmt.Errorf("restoring the backup %s: %w", point, err)
		}
	}
	if newest == "" {
		return nil
	}
	if _, err := b.script(ctx, loseScript, b.folder); err != nil {
		return err
	}
	if _, err := b.restore(ctx, newest, b.folder+"/"+trialFile, false); err != nil {
		return fmt.Errorf("restoring one file of the backup %s: %w", newest, err)
	}
	// The folders around it changed when it went and when it came back.
	holds, err := b.script(ctx, holdsScript, b.folder)
	if err != nil {
		return err
	}
	untimed := func(holds string) string { return folderTime.ReplaceAllString(holds, "$1") }
	if err := differs(untimed(b.held[newest]), untimed(holds)); err != nil {
		return fmt.Errorf("restoring one file of the backup %s: %w", newest, err)
	}
	return nil
}

// putBack changes what the newest backup holds and restores it over that,
// then puts back what the restore replaced, from the snapshot the panel says
// it took first.
func (b *backupTrial) putBack(ctx context.Context) error {
	for range 2 {
		if err := b.backUp(ctx); err != nil {
			return fmt.Errorf("backing up: %w", err)
		}
	}
	points, err := b.points(ctx)
	if err != nil {
		return err
	}
	if _, err := b.script(ctx, changeScript, b.folder); err != nil {
		return fmt.Errorf("changing the folder: %w", err)
	}
	return b.replace(ctx, points[0], b.folder, b.held[points[0]])
}

// replace restores a folder over what is there now, after which it has to hold
// what was backed up, and then puts back what that replaced.
func (b *backupTrial) replace(ctx context.Context, point, folder, held string) error {
	changed, err := b.script(ctx, holdsScript, folder)
	if err != nil {
		return err
	}
	snapshot, err := b.restore(ctx, point, folder, true)
	if err == nil {
		err = b.compare(ctx, folder, held)
	}
	if err != nil {
		return fmt.Errorf("replacing what is there with the backup %s: %w", point, err)
	}
	if snapshot == "" {
		return errors.New("the panel doesn't say where what a restore replaced is")
	}
	if _, err = b.restore(ctx, snapshot, folder, true); err == nil {
		err = b.compare(ctx, folder, changed)
	}
	if err != nil {
		return fmt.Errorf("putting back what a restore replaced from %s: %w", snapshot, err)
	}
	return nil
}

// restore restores what is at a path from a restore point. Where it replaces
// what is there, that is snapshotted first, and it returns the restore point
// that makes.
func (b *backupTrial) restore(ctx context.Context, point, path string, replace bool) (string, error) {
	return b.bringBack(ctx, map[string]any{"point": point, "paths": []string{path}, "replace": replace, "noSnapshot": !replace})
}

// bringBack has a restore run, and returns the restore point it made of what
// was there.
func (b *backupTrial) bringBack(ctx context.Context, spec map[string]any) (string, error) {
	id, err := b.create(ctx, "/backups/restores", map[string]any{"scope": b.scope, "spec": spec})
	if err != nil {
		return "", err
	}
	var restore struct {
		Status struct{ State, Error, Snapshot string }
	}
	err = b.wait(ctx, func(ctx context.Context) (string, error) {
		if err := b.call(ctx, http.MethodGet, "/backups/restores/"+id, nil, &restore); err != nil {
			return "", err
		}
		switch st := restore.Status; st.State {
		case "done":
			return "", nil
		case "failed":
			return "", errors.New(st.Error)
		default:
			return "it's still " + st.State, nil
		}
	})
	return restore.Status.Snapshot, err
}

// compare checks what a folder holds.
func (b *backupTrial) compare(ctx context.Context, folder, want string) error {
	holds, err := b.script(ctx, holdsScript, folder)
	if err != nil {
		return err
	}
	return differs(want, holds)
}

// differs says what the folder holds that it shouldn't, and what it lacks.
func differs(want, holds string) error {
	if holds == want {
		return nil
	}
	return fmt.Errorf("it holds something else than what was backed up: %s", differ(want, holds))
}
