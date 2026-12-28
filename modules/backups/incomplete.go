package backups

import (
	"errors"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What can't be read when a backup is made doesn't cost an account, or the
// server, the backup of everything else: a database whose dump fails is left
// out, and the backup goes on. Its restore point then says what it lacks. So
// does a tag of the backup, by which restic keeps such backups apart from
// those that hold everything: they never have one of those forgotten.

// The tag of backups that lack something, and its values: a backup of the
// server that lacks the panel's state is one no server can be restored from.
const (
	tagLacks   = "lacks"
	lacksData  = "data"
	lacksPanel = "panel"
)

// lacking is what a backup goes without: what would be on Server, and why it
// can't be read.
type lacking struct {
	Lack
	Server store.ID
	Err    error
}

// said is what people are told of an error that doesn't end what was being
// done. Of one nobody expected that is only that its details are in the
// server log, so it goes there.
func (m *Module) said(err error) string {
	var behind capabilities.StaysBehindError
	if errors.As(err, &behind) {
		return behind.Reason
	}
	e := i18n.From(err)
	if e.Code == i18n.ErrInternal.Code {
		if svc := m.services(); svc != nil && svc.Log != nil {
			svc.Log.Error("backups: something went wrong that people are only told was unexpected", "error", err)
		}
	}
	return e.Message
}

// without notes that the work goes without something.
func (w *scopeWork) without(l Lack, server store.ID, err error) {
	w.Lacks = append(w.Lacks, lacking{Lack: l, Server: server, Err: err})
}

// lacks is what the work goes without, as a restore point says it.
func (w scopeWork) lacks() []Lack {
	var out []Lack
	for _, l := range w.Lacks {
		out = append(out, l.Lack)
	}
	return out
}

// lacksTags are the tags that say what a backup of the work lacks, if it
// lacks anything. took is what was prepared for it.
func (w scopeWork) lacksTags(took prepared) []string {
	switch {
	case took.NoPanel:
		return []string{tag(tagLacks, lacksPanel)}
	case len(w.Lacks) > 0:
		return []string{tag(tagLacks, lacksData)}
	}
	return nil
}

// outlived are the backups that lack something, of those restic kept, that
// the retention doesn't keep once it goes over them together with the ones
// of the same data that hold everything. restic keeps so many of either, and
// so would keep the last few that lack something for good.
func outlived(kept []ResticSnapshot, keep Retention) []string {
	var order []string
	sets := map[string][]dated{}
	incomplete := map[string]bool{}
	for _, s := range kept {
		of := []string{s.Hostname}
		for _, t := range s.Tags {
			if strings.HasPrefix(t, tagLacks+":") {
				incomplete[s.ID] = true
				continue
			}
			of = append(of, t)
		}
		slices.Sort(of[1:])
		set := strings.Join(of, "\x00")
		if _, ok := sets[set]; !ok {
			order = append(order, set)
		}
		sets[set] = append(sets[set], dated{ID: s.ID, Time: s.Time})
	}
	var out []string
	for _, set := range order {
		all := keepOf(sets[set], keep)
		for _, s := range sets[set] {
			if incomplete[s.ID] && !all[s.ID] && snapshotIDPattern.MatchString(s.ID) {
				out = append(out, s.ID)
			}
		}
	}
	return out
}

// lacks reports whether a backup goes without a resource's data, or its dump.
func (p Point) lacks(id store.ID) bool {
	return slices.ContainsFunc(p.Lacks, func(l Lack) bool { return l.Resource == id && id != "" })
}

// lacksIn reports whether a backup goes without a directory, or without
// something in it.
func (p Point) lacksIn(dir string) bool {
	return slices.ContainsFunc(p.Lacks, func(l Lack) bool {
		return l.Path != "" && (underAny(l.Path, []string{dir}) || underAny(dir, []string{l.Path}))
	})
}

// source is what a server's restore takes from one backup. With is what comes
// back in the folders of each of those besides, all by ID or path.
type source struct {
	Point     string
	Resources []store.ID
	Paths     []string
	With      map[string][]string
}

// sourcesOf says from which backups of an account, or of the server, the best
// first, a server's restore takes what: the data of each resource wanted and
// each of some further directories, from the best that holds all of it, or
// else the best that holds any.
func sourcesOf(points []Point, wanted func(store.ID) bool, dirs []string) []source {
	type pick struct {
		at    int
		name  string
		dir   bool
		dumps bool
		paths []string
	}
	var picks []pick
	missing := func(name string) bool {
		return !slices.ContainsFunc(picks, func(o pick) bool { return o.name == name })
	}
	for _, partly := range []bool{false, true} {
		for i, p := range points {
			for _, r := range p.Resources {
				if (partly || !p.lacks(r.ID)) && missing(string(r.ID)) && wanted(r.ID) {
					picks = append(picks, pick{at: i, name: string(r.ID), dumps: r.Dumps != "", paths: r.Paths})
				}
			}
			for _, dir := range dirs {
				if (partly || !p.lacksIn(dir)) && missing(dir) && underAny(dir, p.Paths) {
					picks = append(picks, pick{at: i, name: dir, dir: true, paths: []string{dir}})
				}
			}
		}
	}
	// Restores go on side by side. What lies in the folders of something that
	// comes from another backup comes with it, or one of them might put the
	// older files over the newer. A directory in another one needs no naming
	// at all. in is what each comes back in, if it does.
	in := make([]int, len(picks))
	for i, p := range picks {
		in[i] = slices.IndexFunc(picks, func(o pick) bool {
			switch {
			case p.dumps || o.name == p.name || !holdsAll(o.paths, p.paths):
				return false
			case o.at == p.at:
				return o.dir && p.dir
			}
			return o.at < p.at || !holdsAll(p.paths, o.paths)
		})
	}
	out := make([]source, len(points))
	for i, p := range points {
		out[i].Point, out[i].With = p.ID, map[string][]string{}
	}
	for i, p := range picks {
		at := i
		for in[at] >= 0 {
			at = in[at]
		}
		src := &out[picks[at].at]
		switch {
		case at != i:
			src.With[picks[at].name] = append(src.With[picks[at].name], p.name)
		case p.dir:
			src.Paths = append(src.Paths, p.name)
		default:
			src.Resources = append(src.Resources, store.ID(p.name))
		}
	}
	return slices.DeleteFunc(out, func(s source) bool { return len(s.Resources)+len(s.Paths) == 0 })
}

// holdsAll reports whether every one of some paths is one of dirs, or lies
// below one.
func holdsAll(dirs, paths []string) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool { return !underAny(p, dirs) })
}
