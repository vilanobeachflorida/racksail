package backups

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A resource whose settings an archive can't hold, or whose module can't say
// them, costs an account's backup and its download those settings and no
// more. What only makes sense on this server is left out of both without the
// backup having failed at anything. People aren't shown the details of an
// error nobody expected, so the server log has them.
func TestSettingsGoWithoutWhatAnArchiveCantHold(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	for _, name := range []string{"blog", "odd", "broken", "local"} {
		id := te.site(t, scope, name, map[string]string{"index.html": "hello"})
		switch name {
		case "odd":
			te.archive.Exported(id, capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
				Type: capabilities.ItemSite, Key: "site:odd", Title: "odd", Resource: id, Site: &capabilities.SiteItem{Domain: "not a domain", Runtime: "static"},
			}}})
		case "broken":
			te.archive.Refused(id, errors.New("database disk image is malformed"))
		case "local":
			te.archive.Refused(id, capabilities.StaysBehindError{Reason: "it watches this server"})
		}
	}
	dest := te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	rec := te.run(t, pol)
	if rec.Outcome != OutcomePartial || len(rec.Destinations) != 1 || rec.Destinations[0].Snapshots != 1 {
		t.Fatalf("the backup = %+v", rec)
	}
	problems := rec.Destinations[0].Problems
	for _, name := range []string{"odd", "broken"} {
		if want := slug + ": without the settings of Site " + name + ": "; !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("the backup doesn't say %q: %q", want, problems)
		}
	}
	if len(problems) != 2 {
		t.Errorf("the backup's problems = %q", problems)
	}
	if log := te.Logged(); !strings.Contains(log, "database disk image is malformed") {
		t.Error("the server log doesn't say why the settings couldn't be read")
	}
	// Every site's files are in it, and the settings of the others.
	points := te.points(t, PointFilter{Source: SourceBackup, Scopes: []store.Scope{scope}})
	if len(points) != 1 || !points[0].Manifest {
		t.Fatalf("the account's backups are %+v", points)
	}
	if got := titles(points[0]); !slices.Equal(got, []string{"blog", "broken", "local", "odd"}) {
		t.Errorf("the backup holds %v", got)
	}

	id := store.NewID(Archive.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Archive the account", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Archive.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{Secrets: SecretsOmit}),
	}}})
	st := statusOf(t, te, Archive, id, "the archive in its status", func(st ArchiveStatus) bool { return st.State == StateDone || st.State == StateFailed })
	if st.State != StateDone || st.Items != 1 || len(st.Skipped) != 3 {
		t.Fatalf("the archive = %+v", st)
	}
	for _, want := range []string{"Site odd: ", "Site broken: ", "Site local: it watches this server"} {
		if !slices.ContainsFunc(st.Skipped, func(s string) bool { return strings.HasPrefix(s, want) }) {
			t.Errorf("the archive doesn't say %q: %q", want, st.Skipped)
		}
	}
}
