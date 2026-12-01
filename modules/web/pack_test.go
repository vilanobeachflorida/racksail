package web

import (
	"context"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A site's files go into a fresh archive, whose directory for the web
// module's data isn't there until the site is packed into it.
func TestPackSiteMakesTheArchiveDirectories(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackStatic}, nil)
	dir := system.StateDir + "/backups/archives/arc_1"
	if _, err := agent.EnsureDir.Call(ctx, e.Agent, agent.EnsureDirInput{Path: dir + "/data", Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	dest := dir + "/data/web/blog.example.com.tar.gz"
	res, err := PackSite.Call(ctx, e.Agent, PackSiteInput{Site: SiteDir{Account: e.slug, Name: "blog"}, Dest: dest}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !e.exists(dest) || res.Stats.Dirs == 0 {
		t.Errorf("the site was packed into %s: %v, %+v", dest, e.exists(dest), res.Stats)
	}
}

// Making a directory whose parents the view can't see is an error, not a
// climb past the filesystem's root.
func TestMkdirAllStopsAtWhatTheViewCantSee(t *testing.T) {
	ctx := context.Background()
	files := sim.New(sim.Options{}).Backend().Files
	view := files.Beneath(system.StateDir + "/archives")
	if err := mkdirAll(ctx, view, system.StateDir+"/archives/arc_1/data", system.Owner{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("making directories above the view = %v", err)
	}
	if err := mkdirAll(ctx, files, system.StateDir+"/archives/arc_1/data", system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if info, err := files.Stat(ctx, system.StateDir+"/archives/arc_1/data"); err != nil || !info.Mode.IsDir() {
		t.Errorf("the directory and its parents weren't made: %+v, %v", info, err)
	}
}
