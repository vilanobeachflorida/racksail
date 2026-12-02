package storage

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
)

// Making a pool formats its disks, whatever they hold, so it goes ahead only
// with the pool's name typed again, its preview too, and a preview applied
// later formats them with the name it carried. Undoing the pool's removal
// makes it again on disks that still hold its filesystem, which formats
// nothing, so it needs no name.
func TestMakingAPoolTakesItsNameTyped(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	for _, typed := range []string{"", "tnak"} {
		for _, dry := range []bool{true, false} {
			c := pool
			c.Confirm = typed
			_, err := e.Submit(t, changeset.Request{Title: "Create tank", DryRun: dry, Changes: []changeset.Change{c}})
			if !changeset.ErrConfirmCreate.Is(err) || !strings.Contains(err.Error(), "Type tank") {
				t.Errorf("making tank with %q typed, as a preview %v = %v", typed, dry, err)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	preview, err := e.Submit(t, changeset.Request{Title: "Create tank", DryRun: true, Changes: []changeset.Change{pool}})
	if err != nil {
		t.Fatal(err)
	}
	applied, err := e.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: e.Admin, ChangeSet: preview.ID})
	if err != nil {
		t.Fatalf("applying the preview that carried the name: %v", err)
	}
	if _, err := e.Queue.Wait(ctx, applied.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if p := getPool(t, e, pool.ID); p.Status.FSUUID == "" {
		t.Fatalf("the pool wasn't made: %+v", p.Status)
	}

	removed := e.MustApply(t, changeset.Request{Title: "Remove tank", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: pool.ID}}})
	undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: removed.ID})
	if err != nil {
		t.Fatalf("undoing the removal: %v", err)
	}
	for _, eff := range undo.Effects {
		if eff.Destructive {
			t.Errorf("undoing the removal destroys %+v", eff)
		}
	}
	if _, err := e.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/tank"); !ok {
		t.Error("the pool isn't back")
	}
}

// The API says making a pool removes data for good and asks for its name
// again in confirm, so the racksail command and the assistant's clients ask
// before they make one, and it takes confirm from no other kind.
func TestTheAPIAsksForAPoolsName(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	srv := api.New(api.Options{Dev: true, Modules: e.Registry, Services: e.Services, Log: slog.New(slog.DiscardHandler)})
	raw, err := srv.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]map[string]any
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any
			}
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	create := doc.Paths["/api/v1/storage/pools"]["post"]
	if create[api.ExtDestructive] != true || create[api.ExtReversible] != nil || create[api.ExtConfirm] != "spec.name" {
		t.Errorf("making a pool is described as %v, %v, %v", create[api.ExtDestructive], create[api.ExtReversible], create[api.ExtConfirm])
	}
	if doc.Components.Schemas["StoragePoolCreateRequest"].Properties["confirm"] == nil {
		t.Error("making a pool takes no confirm")
	}
	volumes := doc.Paths["/api/v1/storage/volumes"]["post"]
	if volumes[api.ExtDestructive] != nil || volumes[api.ExtReversible] != true || doc.Components.Schemas["StorageVolumeCreateRequest"].Properties["confirm"] != nil {
		t.Errorf("making a volume is described as %v", volumes)
	}

	h := srv.Handler()
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	tank := `"spec": {"name": "tank", "type": "btrfs", "disks": [{"serial": "H0001"}, {"serial": "H0002"}]}`
	if rec := post("/api/v1/storage/pools?dryRun=true", "{"+tank+"}"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "changeset.confirm_create") {
		t.Errorf("previewing tank without its name = %d %s", rec.Code, rec.Body)
	}
	if rec := post("/api/v1/storage/pools?dryRun=true", "{"+tank+`, "confirm": "tank"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"destructive":true`) {
		t.Errorf("previewing tank with its name = %d %s", rec.Code, rec.Body)
	}
	if rec := post("/api/v1/storage/volumes?dryRun=true", `{"spec": {"pool": "pool_01", "name": "photos"}, "confirm": "photos"}`); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "body.confirm") {
		t.Errorf("a volume with confirm = %d %s", rec.Code, rec.Body)
	}
}
