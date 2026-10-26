package shares

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
)

func send(t *testing.T, h http.Handler, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, out
}

// The panel's API serves what the screens and the racksail command do with
// shares: the pools to choose from, a share user made with a preview first,
// a share, its snapshot, and the share users' list.
func TestSharesThroughTheAPI(t *testing.T) {
	te := newEnv(t)
	h := api.New(api.Options{Dev: true, Modules: te.Registry, Services: te.Services, Log: slog.New(slog.DiscardHandler)}).Handler()

	code, body := send(t, h, http.MethodGet, "/api/v1/shares/pools", nil)
	var pools struct {
		Pools     []Pool `json:"pools"`
		Available bool   `json:"available"`
	}
	if err := json.Unmarshal(body, &pools); code != http.StatusOK || err != nil || !pools.Available || len(pools.Pools) != 1 || !pools.Pools[0].Default || !pools.Pools[0].Snapshots {
		t.Fatalf("pools = %d %s", code, body)
	}

	user := map[string]any{"spec": UserSpec{Name: "ann", FullName: "Ann"}, "secrets": map[string]string{"password": "correct horse"}}
	code, body = send(t, h, http.MethodPost, "/api/v1/shares/users?dryRun=true", user)
	var preview changeset.ChangeSet
	if err := json.Unmarshal(body, &preview); code != http.StatusOK || err != nil || preview.State != changeset.StatePlanned {
		t.Fatalf("the preview = %d %s", code, body)
	}
	if strings.Contains(string(body), "correct horse") {
		t.Error("the preview shows the password")
	}
	code, body = send(t, h, http.MethodPost, "/api/v1/shares/users", user)
	var cs changeset.ChangeSet
	if err := json.Unmarshal(body, &cs); code != http.StatusAccepted || err != nil {
		t.Fatalf("making the user = %d %s", code, body)
	}
	te.Settle(t)
	ann := cs.Changes[0].ID

	share := map[string]any{"spec": ShareSpec{Name: "Docs", Access: []Grant{{User: ann, Access: AccessWrite}}, Snapshots: Snapshots{Enabled: true}}}
	code, body = send(t, h, http.MethodPost, "/api/v1/shares/shares", share)
	if err := json.Unmarshal(body, &cs); code != http.StatusAccepted || err != nil {
		t.Fatalf("making the share = %d %s", code, body)
	}
	te.Settle(t)
	docs := cs.Changes[0].ID
	te.makeVolumes(t, docs)

	code, body = send(t, h, http.MethodPost, "/api/v1/shares/shares/"+string(docs)+"/actions/snapshot", nil)
	if code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("the snapshot = %d %s", code, body)
	}
	te.Settle(t)
	if s := te.share(t, docs); len(s.Status.Snapshots) != 1 {
		t.Errorf("the share's snapshots after the action: %+v", s.Status.Snapshots)
	}

	code, body = send(t, h, http.MethodGet, "/api/v1/shares/shares/"+string(docs), nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"smb":"\\\\`) {
		t.Errorf("the share = %d %s", code, body)
	}
	code, body = send(t, h, http.MethodGet, "/api/v1/shares/users?name=ann", nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"unixUser":"racksail-share-ann"`) || strings.Contains(string(body), "correct horse") {
		t.Errorf("the users = %d %s", code, body)
	}

	// A share for an account goes in its pools as anyone who may make
	// shares for it sees them, and its NFS is refused with a field error.
	acct := te.Account(t)
	code, body = send(t, h, http.MethodGet, "/api/v1/shares/pools?account="+string(acct.ID), nil)
	if code != http.StatusOK {
		t.Errorf("an account's pools = %d %s", code, body)
	}
	nfsShare := map[string]any{"scope": acct, "spec": ShareSpec{Name: "Shop", Protocols: Protocols{NFS: true}, NFS: NFSSettings{Clients: []NFSClient{{Network: "10.0.0.0/8"}}}}}
	code, body = send(t, h, http.MethodPost, "/api/v1/shares/shares?dryRun=true", nfsShare)
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), string(ErrNFSAccount.Code)) {
		t.Errorf("an account's share over NFS = %d %s", code, body)
	}
}
