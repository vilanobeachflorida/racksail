package agent

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"
)

// TakenSnapshot is a snapshot SnapshotPaths took, as a server has it.
type TakenSnapshot struct {
	// Label says what it was taken for, as SnapshotPaths was given it.
	Label string
	Path  string
	// Taken is when, or zero when the server's agent doesn't say.
	Taken time.Time
}

// TakenSnapshots lists the snapshots SnapshotPaths took on a server, those of
// the system included, from every Btrfs filesystem. Whoever has snapshots
// taken finds those there that its records don't have, as after the server
// stopped before they were written, and deletes them.
func TakenSnapshots(ctx context.Context, c Client) ([]TakenSnapshot, error) {
	mounts, err := ListMounts.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil {
		return nil, err
	}
	// Where SnapshotPaths puts them.
	dirs := []string{SnapshotDir, SystemSnapshotDir}
	filesystems := map[string]string{}
	for _, m := range mounts.Mounts {
		if m.FSType == "btrfs" {
			dirs = append(dirs, path.Join(m.Target, ".snapshots", "racksail"))
			if _, ok := filesystems[m.Source]; !ok {
				filesystems[m.Source] = m.Target
			}
		}
	}
	var out []TakenSnapshot
	// Every mount of a filesystem lists all of its subvolumes.
	for _, mount := range filesystems {
		list, err := ListSubvolumes.Call(ctx, c, MountPointInput{Mount: mount}, CallOptions{})
		if err != nil {
			return nil, err
		}
		for _, sv := range list.Subvolumes {
			dir := path.Dir(sv.Path)
			label := path.Base(dir)
			if slices.Contains(dirs, path.Dir(dir)) && snapshotLabelPattern.MatchString(label) && snapshotNamePattern.MatchString(path.Base(sv.Path)) {
				out = append(out, TakenSnapshot{Label: label, Path: sv.Path, Taken: sv.CreatedAt})
			}
		}
	}
	slices.SortFunc(out, func(a, b TakenSnapshot) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}
