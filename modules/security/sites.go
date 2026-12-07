package security

import (
	"context"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// noticeGrace is how long a release seen going live waits before the
// module checks it on its own, so the change that made it live, whose
// hooks check it, has time to finish first.
const noticeGrace = time.Minute

// liveRelease is a release seen going live on a site, the folder it is
// served from and the one live before it.
type liveRelease struct {
	account  store.ID
	release  string
	dir      string
	previous string
	at       time.Time
}

// siteWatch follows the releases web hosting makes live. The hooks check
// what changes of sites put live and the releases plans build are read
// before they go live; a release that goes live outside both, as one
// built while the module's checks weren't planned, is only seen in the
// site's live files, as web hosting tells them, and is checked from there.
type siteWatch struct {
	w       *store.Watcher
	dropped int64

	mu sync.Mutex
	// live is each site's live release as last seen; noticed are the
	// releases seen going live that are still to be checked.
	live    map[store.ID]string
	noticed map[store.ID]liveRelease
}

// watchSites starts following web hosting's sites from the releases live
// now; nil without web hosting.
func (m *Module) watchSites(ctx context.Context) *siteWatch {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Kinds == nil {
		return nil
	}
	if _, ok := svc.Kinds.Get(siteKind); !ok {
		return nil
	}
	sw := &siteWatch{
		w:    svc.Store.Watch(store.WatchFilter{Kinds: []string{siteKind}}, 256),
		live: map[store.ID]string{}, noticed: map[store.ID]liveRelease{},
	}
	m.readSites(ctx, sw, false)
	return sw
}

// readSites reads every site's live release: at first only to know them,
// and once notices didn't fit in the watcher's buffer, to notice what went
// live unseen.
func (m *Module) readSites(ctx context.Context, sw *siteWatch, notice bool) {
	svc := m.services()
	sites := m.siteReleases()
	if svc == nil || svc.Store == nil || sites == nil {
		return
	}
	now := m.clock()
	seen := map[store.ID]bool{}
	q := store.Query{Kind: siteKind, Limit: store.MaxLimit}
	for {
		page, err := svc.Store.List(ctx, q)
		if err != nil {
			m.log().Warn("reading the sites' live releases", "error", err)
			return
		}
		for _, r := range page.Items {
			files, ok, err := sites.Files(ctx, svc.Store, r.ID)
			if err != nil {
				m.log().Warn("reading a site's live release", "site", r.ID, "error", err)
				continue
			}
			seen[r.ID] = true
			sw.saw(r.ID, files, ok, notice, now)
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	sw.mu.Lock()
	defer sw.mu.Unlock()
	for id := range sw.live {
		if !seen[id] {
			delete(sw.live, id)
			delete(sw.noticed, id)
		}
	}
}

// saw records a site's live release, as web hosting tells it, and notices
// it when it changed; a site that is gone is forgotten.
func (sw *siteWatch) saw(id store.ID, files capabilities.SiteFiles, ok, notice bool, now time.Time) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if !ok {
		delete(sw.live, id)
		delete(sw.noticed, id)
		return
	}
	prev, known := sw.live[id]
	sw.live[id] = files.Release
	if !notice || files.InPlace || files.Release == "" || files.Live == "" || (known && files.Release == prev) {
		return
	}
	if n, ok := sw.noticed[id]; ok {
		// The release before is still unchecked, so the one to go back to
		// stays the one live before it.
		prev = n.previous
	}
	sw.noticed[id] = liveRelease{account: files.Account, release: files.Release, dir: files.Live, previous: prev, at: now}
}

// siteWritten handles the notice of a write to a site.
func (m *Module) siteWritten(ctx context.Context, sw *siteWatch, n store.Notice) {
	if n.Op == store.NoticeDeleted || n.Op == store.NoticePurged {
		sw.mu.Lock()
		delete(sw.live, n.ID)
		delete(sw.noticed, n.ID)
		sw.mu.Unlock()
		return
	}
	svc := m.services()
	sites := m.siteReleases()
	if svc == nil || svc.Store == nil || sites == nil {
		return
	}
	files, ok, err := sites.Files(ctx, svc.Store, n.ID)
	if err != nil {
		return
	}
	sw.saw(n.ID, files, ok, true, m.clock())
}

// catchUpSites reads the sites again when notices of them were dropped.
func (m *Module) catchUpSites(ctx context.Context, sw *siteWatch) {
	if sw == nil || sw.w.Dropped() == sw.dropped {
		return
	}
	sw.dropped = sw.w.Dropped()
	m.readSites(ctx, sw, true)
}

// checkNoticed checks the releases seen going live a while before now that
// are still live and that no hook or check before them claimed.
func (m *Module) checkNoticed(ctx context.Context, sw *siteWatch, now time.Time) {
	if sw == nil {
		return
	}
	sw.mu.Lock()
	due := map[store.ID]liveRelease{}
	for id, n := range sw.noticed {
		if now.Sub(n.at) >= noticeGrace {
			due[id] = n
			delete(sw.noticed, id)
		}
	}
	sw.mu.Unlock()
	svc := m.services()
	sites := m.siteReleases()
	if svc == nil || svc.Store == nil || sites == nil {
		return
	}
	for id, n := range due {
		if files, ok, err := sites.Files(ctx, svc.Store, id); err != nil || !ok || files.Release != n.release {
			continue
		}
		if !m.firstCheck(checkKey("", id, n.release)) {
			continue
		}
		if m.settingsOf(ctx).BlockDeploys && !m.checkedBefore(id, n.release) {
			m.enqueueReleaseCheck(ctx, releaseArgs{Site: id, Account: n.account, Release: n.release, Previous: n.previous, Action: actionDeploy})
		}
		m.scanNew(ctx, n.account, []string{n.dir}, "deploy")
	}
}

// checkKey names the check of a site's live files: a release by itself,
// whose files don't change once it is built, and the files of a site
// edited in place by the change set that put them there.
func checkKey(changeSet, site store.ID, release string) string {
	if release == "" {
		return string(changeSet) + "/" + string(site)
	}
	return string(site) + "/" + release
}
