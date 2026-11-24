package files

import (
	"fmt"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration/directadmin"
)

// FTP users of other panels come over as SFTP users under the names a
// migration's importers foretell when they say what each signs in as.
func TestImportedSFTPNames(t *testing.T) {
	e := newEnv(t)
	req := capabilities.ArchiveImport{Scope: e.scope, Source: capabilities.ArchiveSource{Product: "directadmin"}}
	for i, c := range fixtures.SFTPNames {
		req.Items = append(req.Items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: fmt.Sprintf("sftp_user:ftp%d", i), Title: c.Login,
			SFTPUser: &capabilities.SFTPUserItem{Username: c.Login, Home: "uploads"}})
	}
	plan, err := (&archive{m: e.mod}).Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != len(fixtures.SFTPNames) {
		t.Fatalf("the import's changes = %+v, skipped %+v", plan.Changes, plan.Skipped)
	}
	for i, ch := range plan.Changes {
		var spec SFTPUserSpec
		decode(t, ch.Spec, &spec)
		if want := fixtures.SFTPNames[i]; spec.Name != want.Name {
			t.Errorf("%s comes over as %s, want %s", want.Login, spec.Name, want.Name)
		}
	}
}
