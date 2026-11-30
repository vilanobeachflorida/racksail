package backups

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Backups run on the panel's own server and reach what is there. A backup
// of an account whose site runs on another server of the cluster takes
// the rest and says what it left out, and the account's archive leaves
// that site's data out. Once the account runs there, its files aren't
// restored or imported on the panel's own server.
func TestWhatRunsOnAnotherServer(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	srv, _ := te.standby(t, "web2")
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	here := te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	away := store.NewID(siteKind.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add blog on web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), ID: away, Scope: scope, Server: srv, Spec: modulestest.JSON(t, siteSpec{Name: "blog"}),
	}}})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})

	rec := te.run(t, pol)
	if rec.Outcome != OutcomePartial || len(rec.Destinations) != 1 || rec.Destinations[0].Snapshots != 1 {
		t.Fatalf("the backup = %+v", rec)
	}
	if p := rec.Destinations[0].Problems; len(p) != 1 || !strings.Contains(p[0], "Site blog runs on web2") {
		t.Errorf("the backup's problems = %q", p)
	}
	if !strings.Contains(rec.Message, "Site blog runs on web2") {
		t.Errorf("the backup's message = %q", rec.Message)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 {
		t.Fatalf("restore points = %+v", points)
	}
	if _, ok := points[0].Holds(here); !ok {
		t.Error("the point doesn't hold the site on the panel's own server")
	}
	if _, ok := points[0].Holds(away); ok {
		t.Error("the point holds the site on web2")
	}

	// The archive keeps what the site on web2 is, but not its data.
	arc := store.NewID(Archive.Info().Prefix)
	te.archive.Exported(away, capabilities.ArchiveExport{Steps: []agent.Step{
		agent.WriteFile.Step(agent.WriteFileInput{Path: archiveDir(arc) + "/data/blog", Content: []byte("the blog's files"), Mode: 0o600}),
	}})
	te.MustApply(t, changeset.Request{Title: "Archive the account", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Archive.Name(), ID: arc, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{Secrets: SecretsOmit}),
	}}})
	st := statusOf(t, te, Archive, arc, "the archive in its status", func(st ArchiveStatus) bool { return st.State == StateDone || st.State == StateFailed })
	if st.State != StateDone || len(st.Skipped) != 1 || !strings.HasPrefix(st.Skipped[0], string(away)+": Site blog runs on web2") {
		t.Errorf("the archive = %+v", st)
	}

	// The account moves to web2 with its site.
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for _, id := range []store.ID{scope.ID, here} {
			r, err := tx.Get(ctx, id)
			if err != nil {
				return err
			}
			r.Server = srv
			if err := tx.Update(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	te.write(t, siteDir(slug, "shop"), map[string]string{"index.php": "left on the panel's own server"})
	r := te.restore(t, scope, RestoreSpec{Point: points[0].ID, Paths: []string{siteDir(slug, "shop")}, Replace: true}, owner(scope))
	if r.Status.State != StateFailed || !strings.Contains(r.Status.Error, "Account "+slug+" runs on web2") {
		t.Errorf("restoring the files of an account on web2 = %+v", r.Status)
	}
	r = te.restore(t, scope, RestoreSpec{Point: points[0].ID, Resources: []RestoreResource{{ID: here}}}, owner(scope))
	if r.Status.State != StateFailed || !strings.Contains(r.Status.Error, "Site shop runs on web2") {
		t.Errorf("restoring a site on web2 = %+v", r.Status)
	}
	if got := te.read(t, siteDir(slug, "shop")+"/index.php"); got != "left on the panel's own server" {
		t.Errorf("a restore wrote on the panel's own server: %q", got)
	}
	if _, err := te.m.planImport(ctx, te.Services, scope, ImportRequest{Path: accountHome(slug) + "/shop.tar.zst"}); !ErrOtherServer.Is(err) {
		t.Errorf("importing into an account on web2 = %v", err)
	}
}
