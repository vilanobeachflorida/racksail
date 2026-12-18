package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
)

// trialFolder is the folder that the items made to try restic back up.
const trialFolder = "/srv/racksail/trial"

// fillScript changes what is in that folder: a folder in a folder, another
// owner and another mode, a link, and more random data than restic packs into
// one of its files. Its names are plain, as the check of a destination
// restores files by name, which the backups module takes only so.
const fillScript = `# Changes the folder that is backed up.
set -e
mkdir -p "` + trialFolder + `/Fotos/Gruesse-aus-Koeln"
cd "` + trialFolder + `"
echo "So war es beim $1. Mal." >"Fotos/Gruesse-aus-Koeln/lies-mich.txt"
echo "$1" >>journal
chown 1234:2345 journal
chmod 640 journal
head -c 20M /dev/urandom >"Fotos/$1.raw"
rm -f "Fotos/$(($1 - 2)).raw"
ln -sfn "Fotos/Gruesse-aus-Koeln/lies-mich.txt" latest
`

// holdsScript lists what is in the folder: of each thing the type, the mode,
// the owner and where a link leads, and of each file the checksum.
const holdsScript = `# Lists what is in the folder that is backed up.
set -e
cd "` + trialFolder + `"
find . ! -type d -printf '%y %m %U:%G %p %l\n' | LC_ALL=C sort
find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
`

// emptyScript loses the folder.
const emptyScript = `# Loses the folder that is backed up.
rm -rf "` + trialFolder + `"
`

// backupTrial has restic back a folder up and restore it.
type backupTrial struct {
	*appServer
	destination, policy string
	// held is what the folder held in each backup that the panel still has,
	// by the backup's ID, and times how often the folder was filled.
	held  map[string]string
	times int
}

// use restores the backups that a use before made, with another release of
// restic maybe, then backs the folder up twice, has restic delete what isn't
// kept any more and check the rest, and restores all that is left.
func (b *backupTrial) use(ctx context.Context, release string) error {
	if err := b.until(ctx, func(ctx context.Context) error {
		destination, err := only[struct {
			ID     string
			Status struct{ Restic string }
		}](ctx, b.appServer, "/backups/destinations")
		if err == nil && destination.Status.Restic != release {
			err = fmt.Errorf("the panel says that restic %q opened the backups last, not %q", destination.Status.Restic, release)
		}
		b.destination = destination.ID
		return err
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
	if _, err := b.script(ctx, fillScript, strconv.Itoa(b.times)); err != nil {
		return fmt.Errorf("filling the folder: %w", err)
	}
	holds, err := b.script(ctx, holdsScript)
	if err != nil {
		return fmt.Errorf("listing the folder: %w", err)
	}
	before, err := b.points(ctx)
	if err != nil {
		return err
	}
	if err := b.finish(ctx, "/backups/policies/"+b.policy+"/actions/run"); err != nil {
		return err
	}
	policy, err := only[struct {
		Status struct {
			Last struct{ Outcome, Message string }
		}
	}](ctx, b.appServer, "/backups/policies")
	if err != nil {
		return err
	}
	if last := policy.Status.Last; last.Outcome != "succeeded" {
		return fmt.Errorf("the run was %s: %s", last.Outcome, last.Message)
	}
	after, err := b.points(ctx)
	if err != nil {
		return err
	}
	if len(after) == 0 || slices.Contains(before, after[0]) {
		return errors.New("the panel doesn't list it")
	}
	b.held[after[0]] = holds
	return nil
}

// restoreAll restores the backups that the panel still has, which have to be
// so many, each after the folder is lost, and compares what comes back.
func (b *backupTrial) restoreAll(ctx context.Context, want int) error {
	points, err := b.points(ctx)
	if err != nil {
		return err
	}
	maps.DeleteFunc(b.held, func(point, _ string) bool { return !slices.Contains(points, point) })
	if len(b.held) != want {
		return fmt.Errorf("the panel has %d of the backups, not %d", len(b.held), want)
	}
	for _, point := range slices.Sorted(maps.Keys(b.held)) {
		if err := b.restore(ctx, point); err != nil {
			return fmt.Errorf("restoring the backup %s: %w", point, err)
		}
	}
	return nil
}

// restore restores a backup.
func (b *backupTrial) restore(ctx context.Context, point string) error {
	if _, err := b.script(ctx, emptyScript); err != nil {
		return err
	}
	id, err := b.create(ctx, "/backups/restores", map[string]any{
		"scope": b.scope, "spec": map[string]any{"point": point, "paths": []string{trialFolder}, "noSnapshot": true},
	})
	if err != nil {
		return err
	}
	if err := b.wait(ctx, func(ctx context.Context) (string, error) {
		var restore struct{ Status struct{ State, Error string } }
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
	}); err != nil {
		return err
	}
	holds, err := b.script(ctx, holdsScript)
	if err != nil {
		return err
	}
	if holds != b.held[point] {
		return fmt.Errorf("it holds something else than what was backed up: %s", differ(b.held[point], holds))
	}
	return nil
}
