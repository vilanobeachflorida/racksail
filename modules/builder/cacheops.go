package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

// CacheInput says what the cleanup keeps.
type CacheInput struct {
	// Keep are the recipe hashes recipes use, whose builds stay.
	Keep []string `json:"keep,omitempty" maxItems:"10000" doc:"Recipe hashes whose builds stay, as recipes use them"`
	// KeepUnusedDays is how long a build no recipe uses stays.
	KeepUnusedDays int `json:"keepUnusedDays" minimum:"0" maximum:"3650" doc:"How many days a build no recipe uses stays"`
	// KeepRootsDays is how long a build root, or a downloaded source, no
	// build used stays.
	KeepRootsDays int `json:"keepRootsDays" minimum:"0" maximum:"3650" doc:"How many days a build root or a downloaded source no build used stays"`
	// MaxBytes caps the cache; the unused builds used longest ago go first,
	// then the sources.
	MaxBytes int64 `json:"maxBytes,omitempty" minimum:"0" doc:"The most the cache may hold, in bytes; 0 for no limit"`
	// All removes every unused build, root and source now, whatever their
	// age.
	All bool `json:"all,omitempty" doc:"Remove every unused build, build root and downloaded source now"`
	// Purge removes everything the builder put on the server, in use or
	// not, as removing the module does.
	Purge bool `json:"purge,omitempty" doc:"Remove everything the builder put on the server, builds in use included"`
}

// Validate implements agent.Input.
func (in CacheInput) Validate() error {
	for _, h := range in.Keep {
		if !ValidHash(h) {
			return fmt.Errorf("%q isn't a recipe hash", h)
		}
	}
	if in.KeepUnusedDays < 0 || in.KeepRootsDays < 0 || in.MaxBytes < 0 {
		return fmt.Errorf("retention can't be negative")
	}
	return nil
}

// CachedBundle is a build in the cache.
type CachedBundle struct {
	Hash    string `json:"hash" doc:"The recipe hash"`
	Runtime string `json:"runtime" doc:"The runtime"`
	Version string `json:"version" doc:"The runtime version"`
	Path    string `json:"path" doc:"Where it is installed"`
	Size    int64  `json:"size" doc:"Its size on disk, in bytes"`
	// Packed is the downloaded layer the cache keeps beside it.
	Packed   int64     `json:"packed,omitempty" doc:"What its packed copy in the cache takes, in bytes"`
	Source   string    `json:"source,omitempty" doc:"prebuilt, local or cache"`
	LastUsed time.Time `json:"lastUsed,omitzero" doc:"When a recipe last used it"`
	InUse    bool      `json:"inUse" doc:"Whether a recipe uses it"`
	// Running says a Racksail unit or a running process uses it, as a
	// site does that names a build no recipe uses any more, so no cleanup
	// removes it.
	Running bool `json:"running,omitempty" doc:"Whether a service on the server runs from it"`
}

// CachedRoot is a build root.
type CachedRoot struct {
	Name     string    `json:"name" doc:"The root's directory name"`
	Debian   string    `json:"debian" doc:"The Debian release's codename"`
	Arch     string    `json:"arch" doc:"The architecture"`
	Size     int64     `json:"size,omitempty" doc:"What it takes on disk, in bytes"`
	Created  time.Time `json:"created" doc:"When it was made"`
	LastUsed time.Time `json:"lastUsed,omitzero" doc:"When a build last used it"`
	// Busy says a build runs in it now, so no cleanup removes it.
	Busy bool `json:"busy,omitempty" doc:"Whether a build runs in it now"`
}

// CachedSource is a downloaded source, unpacked.
type CachedSource struct {
	SHA256   string    `json:"sha256" doc:"The checksum of the archive it was unpacked from, which names it"`
	URL      string    `json:"url,omitempty" doc:"Where it was downloaded from"`
	Size     int64     `json:"size" doc:"What it takes unpacked, in bytes"`
	LastUsed time.Time `json:"lastUsed,omitzero" doc:"When a build last used it"`
	Busy     bool      `json:"busy,omitempty" doc:"Whether a build uses it now"`
}

// CacheOutput is what the cache holds, and what a cleanup removed.
type CacheOutput struct {
	agent.Result
	Bundles []CachedBundle `json:"bundles" doc:"The builds in the cache"`
	Roots   []CachedRoot   `json:"roots" doc:"The build roots"`
	Sources []CachedSource `json:"sources" doc:"The downloaded sources"`
	// Leftovers are what builds and downloads that stopped halfway left.
	Leftovers []string `json:"leftovers,omitempty" doc:"What builds and downloads that stopped halfway left, which the next cleanup removes"`
	// Bytes counts the builds and their packed copies, and the sources.
	Bytes   int64    `json:"bytes" doc:"What the builds, their packed copies and the sources take, in bytes; build roots are counted apart"`
	Removed []string `json:"removed,omitempty" doc:"What a cleanup removed, or would remove"`
	Freed   int64    `json:"freed,omitempty" doc:"What a cleanup freed, or would free, in bytes"`
}

// CacheInventory lists the build cache.
var CacheInventory = agent.Register(agent.Def[CacheInput, CacheOutput]{
	Name:     "builder.CacheInventory",
	Summary:  "List the build cache",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in CacheInput) (CacheOutput, error) {
		return inventory(ctx, env, in.Keep, time.Now())
	},
})

// CleanCache removes what the build cache no longer needs: builds no
// recipe uses that weren't used for the days kept, or every unused one, the
// least recently used first while the cache is over its size, build roots
// and sources no build used for their days, and what builds that stopped
// halfway left. Nothing a running build uses goes. In check mode it reports
// what it would remove. Purge removes everything the builder put on the
// server.
var CleanCache = agent.Register(agent.Def[CacheInput, CacheOutput]{
	Name:    "builder.CleanCache",
	Summary: "Clean up the build cache",
	Description: "Removes builds in /opt/racksail/runtimes/builds that no recipe uses, no Racksail unit names and no process runs from, " +
		"once their days are up, with their cached downloads, and build roots and sources no build used for theirs; with purge, " +
		"everything the builder put on the server.",
	Effects: func(in CacheInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: cacheDir, Detail: "builds, build roots and sources nothing uses"}}
	},
	Run: runCleanCache,
})

// Leftovers older than these are taken to be from work that stopped:
// a build's directory once its unit has gone, and the directories roots
// and bundles are staged in, which live while they are made.
const (
	staleWork    = time.Hour
	staleStaging = 24 * time.Hour
)

func readTime(ctx context.Context, files system.Files, p string) (time.Time, bool) {
	data, err := files.ReadFile(ctx, p, 128)
	if err != nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	return t, err == nil
}

func inventory(ctx context.Context, env *agent.Env, keep []string, now time.Time) (CacheOutput, error) {
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	cache := env.System.Files.Beneath(cacheDir)
	out := CacheOutput{Bundles: []CachedBundle{}, Roots: []CachedRoot{}, Sources: []CachedSource{}}
	busyRoots, busySources := map[string]bool{}, map[string]bool{}
	// A build's work directory says what it uses while its unit runs, or
	// while it gets ready to, and is a leftover after.
	if entries, err := cache.ReadDir(ctx, workDir); err == nil {
		for _, e := range entries {
			name := path.Base(e.Path)
			if !e.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			st, err := env.System.Units.Status(ctx, "racksail-build-"+name+".service")
			running := err == nil && (st.Active() || st.ActiveState == "activating" || st.ActiveState == "deactivating")
			if !running && now.Sub(e.ModTime) >= staleWork {
				out.Leftovers = append(out.Leftovers, e.Path)
				continue
			}
			var p BuildPlan
			if data, err := cache.ReadFile(ctx, path.Join(e.Path, "build.json"), 1<<20); err == nil && json.Unmarshal(data, &p) == nil {
				busyRoots[p.Root] = true
				for _, s := range p.Sources {
					busySources[s.SHA256] = true
				}
			}
		}
	}
	running, err := runningBuilds(ctx, env)
	if err != nil {
		return CacheOutput{}, err
	}
	referenced := map[string]bool{}
	if entries, err := runtimes.ReadDir(ctx, buildsDir); err == nil {
		for _, e := range entries {
			name := path.Base(e.Path)
			if strings.HasPrefix(name, system.TreeTempPrefix) && now.Sub(e.ModTime) >= staleStaging {
				out.Leftovers = append(out.Leftovers, e.Path)
				continue
			}
			if !e.IsDir() || !ValidHash(name) {
				continue
			}
			data, err := runtimes.ReadFile(ctx, path.Join(buildsDir, name, bundleFile), 1<<20)
			if err != nil {
				continue
			}
			var m BundleManifest
			if json.Unmarshal(data, &m) != nil || m.Hash != name || !slices.Contains(runtimeNames, m.Recipe.Runtime) {
				continue
			}
			b := CachedBundle{Hash: m.Hash, Runtime: m.Recipe.Runtime, Version: m.Recipe.Version, Path: BundlePath(m.Hash), Size: m.Size, Source: m.Source, InUse: slices.Contains(keep, m.Hash),
				Running: running[m.Hash]}
			b.LastUsed = m.Installed
			if t, ok := readTime(ctx, cache, usedStamp(m.Hash)); ok && t.After(b.LastUsed) {
				b.LastUsed = t
			}
			for _, arch := range []string{AMD64, ARM64} {
				if ref, ok := readRef(ctx, cache, m.Hash, arch); ok {
					referenced[oci.DigestHex(ref.Layer.Digest)] = true
					if info, err := cache.Stat(ctx, blobPath(ref.Layer.Digest)); err == nil {
						b.Packed += info.Size
					}
				}
			}
			out.Bundles = append(out.Bundles, b)
			out.Bytes += b.Size + b.Packed
		}
	}
	if entries, err := cache.ReadDir(ctx, rootsDir); err == nil {
		for _, e := range entries {
			name := path.Base(e.Path)
			if strings.HasPrefix(name, system.TreeTempPrefix) {
				if now.Sub(e.ModTime) >= staleStaging {
					out.Leftovers = append(out.Leftovers, e.Path)
				}
				continue
			}
			if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
				continue
			}
			data, err := cache.ReadFile(ctx, e.Path, 1<<20)
			if err != nil {
				continue
			}
			var s RootStamp
			if json.Unmarshal(data, &s) != nil || s.Name+".json" != name {
				continue
			}
			r := CachedRoot{Name: s.Name, Debian: s.Debian, Arch: s.Arch, Size: s.Size, Created: s.Created, LastUsed: s.Created, Busy: busyRoots[s.Name]}
			if t, ok := readTime(ctx, cache, path.Join(rootsDir, s.Name+".used")); ok && t.After(r.LastUsed) {
				r.LastUsed = t
			}
			out.Roots = append(out.Roots, r)
		}
	}
	if entries, err := cache.ReadDir(ctx, sourcesDir); err == nil {
		for _, e := range entries {
			name := path.Base(e.Path)
			if !e.IsDir() || !hashPattern.MatchString(name) {
				continue
			}
			s := CachedSource{SHA256: name, LastUsed: e.ModTime, Busy: busySources[name]}
			var stamp SourceStamp
			if data, err := cache.ReadFile(ctx, sourceStamp(name), 64<<10); err == nil && json.Unmarshal(data, &stamp) == nil {
				s.URL, s.Size = stamp.URL, stamp.Size
				if !stamp.Used.IsZero() {
					s.LastUsed = stamp.Used
				}
			}
			out.Sources = append(out.Sources, s)
			out.Bytes += s.Size
		}
	}
	// A blob no reference names is a download that stopped halfway.
	if entries, err := cache.ReadDir(ctx, blobsDir); err == nil {
		for _, e := range entries {
			if !referenced[path.Base(e.Path)] && now.Sub(e.ModTime) >= staleStaging {
				out.Leftovers = append(out.Leftovers, e.Path)
			}
		}
	}
	slices.SortFunc(out.Bundles, func(a, b CachedBundle) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(out.Roots, func(a, b CachedRoot) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(out.Sources, func(a, b CachedSource) int { return strings.Compare(a.SHA256, b.SHA256) })
	slices.Sort(out.Leftovers)
	return out, nil
}

// buildReference finds the builds a unit file or a command line names.
var buildReference = lazyregexp.New(regexp.QuoteMeta(buildsDir+"/") + `([0-9a-f]{64})`)

// runningBuilds are the builds Racksail's units name or running processes
// run from. Sites run the build their settings name, which may be one no
// recipe uses any more; removing it would stop the site at its next
// restart. A cleanup that can't tell removes no build.
func runningBuilds(ctx context.Context, env *agent.Env) (map[string]bool, error) {
	out := map[string]bool{}
	mark := func(s string) {
		for _, m := range buildReference.FindAllStringSubmatch(s, -1) {
			out[m[1]] = true
		}
	}
	units, err := env.System.Units.List(ctx, "racksail-*")
	if err != nil {
		return nil, fmt.Errorf("listing the units that may run builds: %w", err)
	}
	for _, u := range units {
		data, err := env.System.Units.ReadUnit(ctx, u.Name)
		switch {
		case errors.Is(err, system.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("reading %s: %w", u.Name, err)
		default:
			mark(string(data))
		}
	}
	procs, err := env.System.Processes.List(ctx, system.ProcessFilter{})
	if err != nil {
		return nil, fmt.Errorf("listing the processes that may run builds: %w", err)
	}
	for _, p := range procs {
		mark(p.Command)
		for _, a := range p.Args {
			mark(a)
		}
	}
	return out, nil
}

// cleanup is what a cleanup removes.
type cleanup struct {
	Bundles   []CachedBundle
	Roots     []CachedRoot
	Sources   []CachedSource
	Leftovers []string
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// planCleanup works out what a cleanup with in removes from what the cache
// holds: the agent's cleanup from the cache as it is, and the preview of
// the clean action from the cache as its status last saw it.
func planCleanup(inv CacheOutput, in CacheInput, now time.Time) cleanup {
	var out cleanup
	var keptUnused []CachedBundle
	total := inv.Bytes
	for _, b := range inv.Bundles {
		switch {
		case in.Purge:
		case slices.Contains(in.Keep, b.Hash), b.Running:
			continue
		case in.All || now.Sub(b.LastUsed) >= days(in.KeepUnusedDays):
		default:
			keptUnused = append(keptUnused, b)
			continue
		}
		out.Bundles = append(out.Bundles, b)
		total -= b.Size + b.Packed
	}
	var keptSources []CachedSource
	for _, s := range inv.Sources {
		switch {
		case in.Purge:
		case s.Busy:
			continue
		case in.All || now.Sub(s.LastUsed) >= days(in.KeepRootsDays):
		default:
			keptSources = append(keptSources, s)
			continue
		}
		out.Sources = append(out.Sources, s)
		total -= s.Size
	}
	if in.MaxBytes > 0 && total > in.MaxBytes {
		slices.SortFunc(keptUnused, func(a, b CachedBundle) int { return a.LastUsed.Compare(b.LastUsed) })
		for _, b := range keptUnused {
			if total <= in.MaxBytes {
				break
			}
			out.Bundles = append(out.Bundles, b)
			total -= b.Size + b.Packed
		}
		slices.SortFunc(keptSources, func(a, b CachedSource) int { return a.LastUsed.Compare(b.LastUsed) })
		for _, s := range keptSources {
			if total <= in.MaxBytes {
				break
			}
			out.Sources = append(out.Sources, s)
			total -= s.Size
		}
	}
	for _, r := range inv.Roots {
		if in.Purge || (!r.Busy && (in.All || now.Sub(r.LastUsed) >= days(in.KeepRootsDays))) {
			out.Roots = append(out.Roots, r)
		}
	}
	out.Leftovers = slices.Clone(inv.Leftovers)
	return out
}

// effects are what removing the cleanup's things does, with what it frees.
func (c cleanup) effects() (removed []string, freed int64, effects []system.Effect) {
	for _, b := range c.Bundles {
		removed = append(removed, b.Path)
		freed += b.Size + b.Packed
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: b.Path, DiskBytes: -(b.Size + b.Packed),
			Detail: fmt.Sprintf("the build of %s %s nothing uses", runtimeTitles[b.Runtime], b.Version)})
	}
	for _, r := range c.Roots {
		removed = append(removed, rootDir(r.Name))
		freed += r.Size
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: rootDir(r.Name), DiskBytes: -r.Size,
			Detail: "a build root no build used for its days"})
	}
	for _, s := range c.Sources {
		removed = append(removed, sourcePath(s.SHA256))
		freed += s.Size
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: sourcePath(s.SHA256), DiskBytes: -s.Size,
			Detail: "the downloaded source " + path.Base(s.URL)})
	}
	for _, l := range c.Leftovers {
		removed = append(removed, l)
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: l, Detail: "left by a build or download that stopped"})
	}
	return removed, freed, effects
}

func runCleanCache(ctx context.Context, env *agent.Env, in CacheInput) (CacheOutput, error) {
	now := time.Now()
	inv, err := inventory(ctx, env, in.Keep, now)
	if err != nil {
		return CacheOutput{}, err
	}
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	cache := env.System.Files.Beneath(cacheDir)
	plan := planCleanup(inv, in, now)
	out := inv
	var effects []system.Effect
	out.Removed, out.Freed, effects = plan.effects()
	var purgeTargets []string
	if in.Purge {
		for _, p := range []string{cacheDir, linksDir} {
			if _, err := env.System.Files.Stat(ctx, p); err == nil {
				purgeTargets = append(purgeTargets, p)
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: p})
			}
		}
	}
	if len(effects) == 0 {
		return out, nil
	}
	out.Result = agent.Changed(effects...)
	if env.Check {
		return out, nil
	}
	for _, b := range plan.Bundles {
		if err := runtimes.RemoveAll(ctx, b.Path); err != nil {
			return out, err
		}
		cache.Remove(ctx, usedStamp(b.Hash))
		for _, arch := range []string{AMD64, ARM64} {
			if ref, ok := readRef(ctx, cache, b.Hash, arch); ok {
				cache.Remove(ctx, blobPath(ref.Layer.Digest))
				cache.Remove(ctx, refPath(b.Hash, arch))
			}
		}
		// A runtime's directory goes once its last build has.
		parent := path.Dir(b.Path)
		if entries, err := runtimes.ReadDir(ctx, parent); err == nil && len(entries) == 0 {
			runtimes.Remove(ctx, parent)
		}
	}
	for _, r := range plan.Roots {
		if err := cache.RemoveAll(ctx, rootDir(r.Name)); err != nil {
			return out, err
		}
		cache.Remove(ctx, rootStamp(r.Name))
		cache.Remove(ctx, path.Join(rootsDir, r.Name+".used"))
	}
	for _, s := range plan.Sources {
		if err := cache.RemoveAll(ctx, sourcePath(s.SHA256)); err != nil {
			return out, err
		}
		cache.Remove(ctx, sourceStamp(s.SHA256))
	}
	for _, l := range plan.Leftovers {
		files := cache
		if strings.HasPrefix(l, system.RuntimesDir+"/") {
			files = runtimes
		}
		if err := files.RemoveAll(ctx, l); err != nil {
			return out, err
		}
	}
	for _, p := range purgeTargets {
		if err := env.System.Files.RemoveAll(ctx, p); err != nil {
			return out, err
		}
	}
	if in.Purge {
		// The runtimes directory goes too when the builder was all it held.
		if entries, err := env.System.Files.ReadDir(ctx, system.RuntimesDir); err == nil && len(entries) == 0 {
			env.System.Files.Remove(ctx, system.RuntimesDir)
		}
		// The parent of the cache holds nothing else of Racksail's.
		if entries, err := env.System.Files.ReadDir(ctx, path.Dir(cacheDir)); err == nil && len(entries) == 0 {
			env.System.Files.Remove(ctx, path.Dir(cacheDir))
		}
	}
	return out, nil
}
