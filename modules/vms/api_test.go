package vms

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// apiServer serves the module's operations to an actor, as the panel
// would once it signed them in.
func (te *testEnv) apiServer(t *testing.T, actor *auth.Actor) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	a := humago.New(mux, httpapi.Config("test", "1.0.0"))
	te.mod.RegisterAPI(a, te.Services)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithActor(r.Context(), actor)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func call(t *testing.T, method, url string, body io.Reader, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, url, err, data)
		}
	}
	if resp.StatusCode >= 300 && out != nil {
		t.Logf("%s %s = %d %s", method, url, resp.StatusCode, data)
	}
	return resp.StatusCode
}

func nobody() *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "nobody", Source: auth.SourceUI}
}

// The server's hardware lists its devices by IOMMU group and what it can
// do; only admins see it.
func TestHostAPI(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	gpu := debian("gpu")
	gpu.PCI = []PCIDevice{{Address: "0000:01:00.0", GPU: true}, {Address: "0000:01:00.1"}}
	obj := te.create(t, gpu)
	srv := te.apiServer(t, te.Admin)
	var host HostOutput
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/vms/host", nil, &host.Body); code != http.StatusOK {
		t.Fatalf("host = %d", code)
	}
	if !host.Body.KVM || !host.Body.IOMMU || host.Body.Incus == "" || len(host.Body.Checks) < 3 {
		t.Errorf("host = %+v", host.Body)
	}
	found := false
	for _, g := range host.Body.Groups {
		for _, d := range g.Devices {
			if d.Address == "0000:01:00.0" {
				found = true
				if !d.Passable || d.UsedBy != obj.ID || d.ClassName != "VGA compatible controller" || !strings.Contains(strings.Join(d.Together, ","), "0000:01:00.1") {
					t.Errorf("the graphics card = %+v", d)
				}
			}
			if d.BootVGA && d.Passable {
				t.Errorf("the console's card is passable: %+v", d)
			}
			// The USB controller shares its group with the chipset's
			// memory controller, which the server can't give up.
			if d.Address == "0000:00:14.0" && (d.Passable || !strings.Contains(d.Reason, "0000:00:14.2")) {
				t.Errorf("a device whose group can't go through = %+v", d)
			}
		}
	}
	if !found {
		t.Error("the graphics card isn't listed")
	}
	if code := call(t, http.MethodGet, te.apiServer(t, nobody()).URL+"/api/v1/vms/host", nil, nil); code != http.StatusForbidden {
		t.Errorf("host without a grant = %d", code)
	}
}

func TestCatalogAPI(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	var out CatalogOutput
	if code := call(t, http.MethodGet, te.apiServer(t, te.Admin).URL+"/api/v1/vms/catalog", nil, &out.Body); code != http.StatusOK {
		t.Fatalf("catalog = %d", code)
	}
	if len(out.Body.Templates) == 0 || !out.Body.Templates[0].Popular || out.Body.ImageServer != imageServer || out.Body.Drivers.URL != VirtioDriversURL {
		t.Errorf("catalog = %+v", out.Body)
	}
	win := 0
	for _, tpl := range out.Body.Templates {
		if tpl.ID == "windows-11" {
			win++
			if !tpl.Template.Firmware.TPM || !tpl.Template.Firmware.SecureBoot || len(tpl.Needs) != 2 {
				t.Errorf("Windows 11 = %+v", tpl)
			}
		}
	}
	if win != 1 {
		t.Error("there is no Windows 11 template")
	}
}

// An upload goes in pieces, says which it has, and makes an image once
// every piece is there.
func TestUploadAPI(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	srv := te.apiServer(t, te.Admin)
	content := bytes.Repeat([]byte{0xab}, uploadChunkBytes+12345)
	sum := sha256.Sum256(content)
	var u Upload
	body := `{"name": "tools.iso", "sizeBytes": ` + jsonNumber(len(content)) + `, "sha256": "` + hex.EncodeToString(sum[:]) + `"}`
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads", strings.NewReader(body), &u); code != http.StatusOK {
		t.Fatalf("start = %d", code)
	}
	if u.Chunks != 2 || u.Complete || len(u.Received) != 0 {
		t.Fatalf("upload = %+v", u)
	}
	put := func(i int, data []byte) int {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/v1/vms/uploads/"+u.ID+"/chunks/"+jsonNumber(i), bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			data, _ := io.ReadAll(resp.Body)
			t.Logf("piece %d = %d %s", i, resp.StatusCode, data)
		}
		return resp.StatusCode
	}
	if code := put(1, content[:10]); code != http.StatusUnprocessableEntity {
		t.Errorf("a piece of the wrong size = %d", code)
	}
	if code := put(1, content[uploadChunkBytes:]); code != http.StatusOK {
		t.Fatalf("the last piece = %d", code)
	}
	call(t, http.MethodGet, srv.URL+"/api/v1/vms/uploads/"+u.ID, nil, &u)
	if len(u.Received) != 1 || u.Received[0] != 1 || u.Complete {
		t.Errorf("after the last piece = %+v", u)
	}
	if code := put(0, content[:uploadChunkBytes]); code != http.StatusOK {
		t.Fatalf("the first piece = %d", code)
	}
	call(t, http.MethodGet, srv.URL+"/api/v1/vms/uploads/"+u.ID, nil, &u)
	if !u.Complete || u.Bytes != int64(len(content)) {
		t.Errorf("after every piece = %+v", u)
	}
	// Another account's upload is nobody else's.
	other := store.AccountScope(store.NewID("acct"))
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/vms/uploads/"+u.ID+"?owner="+string(other.Level)+":"+string(other.ID), nil, nil); code != http.StatusNotFound {
		t.Errorf("an upload asked about as another's = %d", code)
	}
	iso := te.iso(t, ISOSpec{Name: "tools.iso", OS: "other", Source: ISOSource{Type: "upload", Upload: u.ID, SizeBytes: u.SizeBytes, SHA256: u.SHA256}})
	if iso.Status.SHA256 != u.SHA256 {
		t.Errorf("image = %+v", iso.Status)
	}
	// A given-up upload goes.
	var gone Upload
	call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads", strings.NewReader(`{"name": "later.iso", "sizeBytes": 10}`), &gone)
	if code := call(t, http.MethodDelete, srv.URL+"/api/v1/vms/uploads/"+gone.ID, nil, nil); code != http.StatusNoContent && code != http.StatusOK {
		t.Errorf("cancel = %d", code)
	}
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/vms/uploads/"+gone.ID, nil, nil); code != http.StatusNotFound {
		t.Errorf("a given-up upload = %d", code)
	}
	// Uploads nobody finished are removed after a day.
	var old Upload
	call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads", strings.NewReader(`{"name": "old.iso", "sizeBytes": 10}`), &old)
	cleanUploads(ctx, te.Services, time.Now().Add(25*time.Hour))
	if _, err := te.Machine.Backend().Files.Stat(ctx, "/srv/racksail/vms/uploads/"+old.ID); err == nil {
		t.Error("an upload older than a day stayed")
	}
}

func jsonNumber(n int) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}

// A disk image or backup uploaded for import is kept in its owner's
// imports directory, where machines are made from it; an account's goes to
// its own directory.
func TestKeepUpload(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	owner := "?owner=account:" + string(acct.ID)
	srv := te.apiServer(t, te.Admin)
	content := []byte("a disk image")
	var u Upload
	body := `{"name": "disk1.qcow2", "sizeBytes": ` + jsonNumber(len(content)) + `, "for": "import"}`
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads"+owner, strings.NewReader(body), &u); code != http.StatusOK || u.For != "import" {
		t.Fatalf("start = %d %+v", code, u)
	}
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads/"+u.ID+"/keep"+owner, nil, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("keeping an unfinished upload = %d", code)
	}
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/v1/vms/uploads/"+u.ID+"/chunks/0"+owner, bytes.NewReader(content))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the piece = %v %v", resp, err)
	}
	resp.Body.Close()
	var kept KeepOutput
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads/"+u.ID+"/keep"+owner, nil, &kept.Body); code != http.StatusOK {
		t.Fatalf("keep = %d", code)
	}
	want := importsDir + "/" + string(acct.ID) + "/disk1.qcow2"
	if kept.Body.Path != want || len(kept.Body.SHA256) != 64 {
		t.Errorf("kept = %+v", kept.Body)
	}
	if data, err := te.Machine.Backend().Files.ReadFile(ctx, want, 0); err != nil || !bytes.Equal(data, content) {
		t.Errorf("the file = %q, %v", data, err)
	}
	if !importAllowed(kept.Body.Path, acct) {
		t.Error("an account can't make a machine from the file it uploaded")
	}
	var again Upload
	call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads"+owner, strings.NewReader(body), &again)
	req, _ = http.NewRequest(http.MethodPut, srv.URL+"/api/v1/vms/uploads/"+again.ID+"/chunks/0"+owner, bytes.NewReader(content))
	req.Header.Set("Content-Type", "application/octet-stream")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads/"+again.ID+"/keep"+owner, nil, nil); code != http.StatusConflict {
		t.Errorf("keeping a file over one that is there = %d", code)
	}
	var iso Upload
	call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads"+owner, strings.NewReader(`{"name": "tools.iso", "sizeBytes": 3}`), &iso)
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads/"+iso.ID+"/keep"+owner, nil, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("keeping an ISO image's upload = %d", code)
	}
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/uploads"+owner, strings.NewReader(`{"name": "../../etc/passwd.img", "sizeBytes": 3, "for": "import"}`), nil); code != http.StatusUnprocessableEntity {
		t.Errorf("an upload named to climb out = %d", code)
	}
}
