package files

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// onWeb2 is a panel whose test account runs on web2, another server of a
// cluster, whose agent is what wrap makes of web2's own.
func onWeb2(t *testing.T, wrap func(*agent.Local) agent.Client) (*testEnv, *web2, *agent.Local) {
	t.Helper()
	m := sim.New(sim.Options{Hostname: "web2"})
	local := agent.NewLocal(m.Backend(), nil)
	w := &web2{id: store.NewID("srv"), machine: m, agent: wrap(local)}
	e := newEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent
	acct, err := account.Kind.Get(ctx, e.Store, e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(acct.Spec, acct.Status.UID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, local, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, acct.ID)
		if err != nil {
			return err
		}
		r.Server = w.id
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	return e, w, local
}

// slowAgent is the agent of a server that is slow to answer some calls:
// those slow picks are counted, and wait until the test lets them through.
type slowAgent struct {
	*agent.Local
	slow    func(op string, input json.RawMessage) bool
	waiting chan string
	through chan struct{}
	once    sync.Once

	mu    sync.Mutex
	calls int
}

func newSlowAgent(slow func(op string, input json.RawMessage) bool) *slowAgent {
	return &slowAgent{slow: slow, waiting: make(chan string, 16), through: make(chan struct{})}
}

func (a *slowAgent) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if a.slow(op, input) {
		a.mu.Lock()
		a.calls++
		a.mu.Unlock()
		select {
		case a.waiting <- op:
		default:
		}
		select {
		case <-a.through:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return a.Local.Call(ctx, op, input, opts)
}

// letThrough lets the calls waiting, and those after, through.
func (a *slowAgent) letThrough() { a.once.Do(func() { close(a.through) }) }

func (a *slowAgent) slowCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

// measuring picks the calls that add up an account's files.
func measuring(op string, input json.RawMessage) bool {
	var in UploadRoomInput
	return op == UploadRoom.Name() && json.Unmarshal(input, &in) == nil && in.Measure
}

// started is what starting an upload answered.
type started struct {
	up   Upload
	code int
	err  error
}

// startUpload starts an upload in the background, as another browser would.
func startUpload(base, name string, size int64) <-chan started {
	out := make(chan started, 1)
	go func() {
		var s started
		raw, _ := json.Marshal(map[string]any{"path": name, "size": size})
		resp, err := http.Post(base+"/uploads", "application/json", bytes.NewReader(raw))
		if err != nil {
			s.err = err
			out <- s
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		s.code = resp.StatusCode
		if s.code == http.StatusOK {
			s.err = json.Unmarshal(body, &s.up)
		}
		out <- s
	}()
	return out
}

// within waits for an upload to start, failing the test when it doesn't
// in a while.
func within(t *testing.T, what string, ch <-chan started) started {
	t.Helper()
	select {
	case s := <-ch:
		if s.err != nil {
			t.Fatalf("%s: %v", what, s.err)
		}
		return s
	case <-time.After(10 * time.Second):
		t.Fatalf("%s is still waiting", what)
	}
	return started{}
}

// Uploads are checked side by side: one doesn't wait while the server of
// another account's adds up that account's files, and checks that want
// the same files added up share one count, which holds for the uploads
// after it with what was put in place since, until the file manager
// changes the files. An upload refused for being one too many doesn't
// wait for the files to be added up.
func TestUploadChecksRunSideBySide(t *testing.T) {
	slow := newSlowAgent(measuring)
	e, _, local := onWeb2(t, func(l *agent.Local) agent.Client { slow.Local = l; return slow })
	small := capabilities.AccountPlan{ID: store.NewID("plan"), Name: "Small", Limits: map[string]int64{diskMeter: 20 << 20}}
	e.plans.Put(e.scope.ID, small)
	if _, err := Write.Call(ctx, local, WriteInput{PathInput: e.at("kept.bin"), Content: make([]byte, 4<<20)}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	scope, _ := e.account(t)
	e.plans.Put(scope.ID, small)
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "other", Source: auth.SourceUI, SessionID: "s6",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	other := e.apiServer(t, owner).URL + "/api/v1/files/accounts/" + string(scope.ID)
	// Cleaned up before the servers, which wait for the requests they serve.
	t.Cleanup(slow.letThrough)

	first := startUpload(base, "one.bin", 1<<20)
	select {
	case <-slow.waiting:
	case <-time.After(10 * time.Second):
		t.Fatal("web2 was never asked to add up the account's files")
	}
	if s := within(t, "an upload of an account on the panel's own server, while web2 adds up another's files,", startUpload(other, "other.bin", 1<<20)); s.code != http.StatusOK {
		t.Errorf("an upload of another account = %d", s.code)
	}
	f, err := e.mod.begin(auth.WithActor(ctx, e.owner()), e.scope.ID, PermRead)
	if err != nil {
		t.Fatal(err)
	}
	joined := make(chan int64, 1)
	go func() {
		used, err := e.mod.measuredUse(ctx, f)
		if err != nil {
			used = -1
		}
		joined <- used
	}()
	second := startUpload(base, "two.bin", 1<<20)
	slow.letThrough()
	for i, ch := range []<-chan started{first, second} {
		if s := within(t, "an upload whose account's files were being added up", ch); s.code != http.StatusOK {
			t.Errorf("upload %d = %d", i+1, s.code)
		}
	}
	if used := <-joined; used < 4<<20 {
		t.Errorf("a check that asked meanwhile counts %d bytes", used)
	}
	if n := slow.slowCalls(); n != 1 {
		t.Fatalf("checks asking at once had the files added up %d times", n)
	}

	// The count holds for the next upload, with what an upload put in
	// place since brings: 4 MiB kept, 3 put in place and 2 under way leave
	// less than the 12 the next asks for.
	third := within(t, "a third upload", startUpload(base, "three.bin", 3<<20))
	if third.code != http.StatusOK {
		t.Fatalf("a third upload = %d", third.code)
	}
	if code := sendPiece(t, base, third.up.ID, 0, make([]byte, 3<<20)); code != http.StatusOK {
		t.Fatalf("piece = %d", code)
	}
	if code := call(t, http.MethodPost, base+"/uploads/"+third.up.ID+"/finish", nil, nil); code != http.StatusOK {
		t.Fatalf("finish = %d", code)
	}
	if s := within(t, "an upload beyond what the plan leaves", startUpload(base, "four.bin", 12<<20)); s.code != http.StatusInsufficientStorage {
		t.Errorf("an upload beyond what the plan leaves, with what was put in place since the files were added up = %d", s.code)
	}
	if n := slow.slowCalls(); n != 1 {
		t.Errorf("the files were added up %d times, not once, for uploads a moment apart", n)
	}

	// What the file manager saves has them added up again.
	if code := call(t, http.MethodPut, base+"/content", map[string]any{"path": "notes.txt", "content": "notes\n", "create": true}, nil); code != http.StatusOK {
		t.Fatalf("saving = %d", code)
	}
	if s := within(t, "an upload once a file was saved", startUpload(base, "five.bin", 1<<20)); s.code != http.StatusOK {
		t.Errorf("an upload once a file was saved = %d", s.code)
	}
	if n := slow.slowCalls(); n != 2 {
		t.Errorf("once a file was saved, the files were added up %d times in all, not twice", n)
	}
	if s := within(t, "a fourth upload under way", startUpload(base, "six.bin", 1<<20)); s.code != http.StatusOK {
		t.Fatalf("a fourth upload under way = %d", s.code)
	}
	if code := call(t, http.MethodPut, base+"/content", map[string]any{"path": "notes.txt", "content": "more notes\n"}, nil); code != http.StatusOK {
		t.Fatalf("saving = %d", code)
	}
	if s := within(t, "a fifth upload under way", startUpload(base, "seven.bin", 1<<20)); s.code != http.StatusConflict {
		t.Errorf("a fifth upload under way = %d", s.code)
	}
	if n := slow.slowCalls(); n != 2 {
		t.Errorf("an upload one too many had the files added up: %d times in all", n)
	}
}

// Letting go of the uploads nobody carries on with doesn't hold up the
// uploads starting meanwhile, however long a server takes to remove them.
func TestLettingGoOfUploadsHoldsNoUploadUp(t *testing.T) {
	slow := newSlowAgent(func(op string, _ json.RawMessage) bool { return op == agent.RemovePath.Name() })
	e, w, local := onWeb2(t, func(l *agent.Local) agent.Client { slow.Local = l; return slow })
	gone := strings.Repeat("3a", 16)
	raw, err := json.Marshal(uploadManifest{ID: gone, Account: e.scope.ID, Path: "gone.bin", Size: 4, Actor: "user:test", CreatedAt: time.Now().Add(-2 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, local, []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: UploadDir(gone), Mode: 0o700, Parents: true}),
		WriteUploadManifest.Step(WriteUploadManifestInput{Upload: gone, Manifest: raw}),
	}, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	scope, _ := e.account(t)
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "other", Source: auth.SourceUI, SessionID: "s7",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	other := e.apiServer(t, owner).URL + "/api/v1/files/accounts/" + string(scope.ID)
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	t.Cleanup(slow.letThrough)
	done := make(chan struct{})
	go func() {
		e.mod.forgetUploads(ctx)
		close(done)
	}()
	select {
	case <-slow.waiting:
	case <-time.After(10 * time.Second):
		t.Fatal("the upload let go was never removed")
	}
	if s := within(t, "an upload on the panel's own server while web2 removes one let go", startUpload(other, "here.bin", 4)); s.code != http.StatusOK {
		t.Errorf("an upload on the panel's own server = %d", s.code)
	}
	if s := within(t, "an upload on web2 while it removes one let go", startUpload(base, "there.bin", 4)); s.code != http.StatusOK {
		t.Errorf("an upload on web2 = %d", s.code)
	}
	if code := call(t, http.MethodPost, base+"/uploads/"+gone+"/finish", nil, nil); code != http.StatusNotFound {
		t.Errorf("finishing the upload being removed = %d", code)
	}
	slow.letThrough()
	<-done
	if _, err := w.machine.Backend().Files.Stat(ctx, UploadDir(gone)); err == nil {
		t.Error("the upload let go is still on web2")
	}
}

// olderAgent is the agent of a server that runs a release before the
// panel's, of an earlier minor version of the agent protocol, which
// doesn't know the operations named.
type olderAgent struct {
	*agent.Local
	unknown []string
}

func (a olderAgent) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if slices.Contains(a.unknown, op) {
		return nil, agent.ErrUnknownOperation.New("op", op)
	}
	return a.Local.Call(ctx, op, input, opts)
}

// Uploads into an account on a server whose agent speaks an earlier minor
// version of the agent protocol, as part way through an upgrade, work as
// before: the panel reads the uploads under way and the room for them with
// the operations that agent has, holds the account to four at a time and
// the server to its room, and writes each upload's manifest as the
// releases before did.
func TestUploadsToAnAgentOfAnEarlierProtocol(t *testing.T) {
	e, w, local := onWeb2(t, func(l *agent.Local) agent.Client {
		return olderAgent{Local: l, unknown: []string{UploadRoom.Name(), WriteUploadManifest.Name()}}
	})
	b := w.machine.Backend()
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	var up Upload
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "notes.txt", "size": 6}, &up); code != http.StatusOK {
		t.Fatalf("start = %d", code)
	}
	if _, err := b.Files.Stat(ctx, uploadManifestPath(up.ID)); err != nil {
		t.Fatalf("the upload's manifest isn't on web2: %v", err)
	}
	if code := sendPiece(t, base, up.ID, 0, []byte("hello\n")); code != http.StatusOK {
		t.Fatalf("piece = %d", code)
	}
	if code := call(t, http.MethodPost, base+"/uploads/"+up.ID+"/finish", nil, nil); code != http.StatusOK {
		t.Fatalf("finish = %d", code)
	}
	if got, err := b.Files.ReadFile(ctx, system.AccountDir(e.slug)+"/notes.txt", 1<<10); err != nil || string(got) != "hello\n" {
		t.Fatalf("the file on web2 is %q, %v", got, err)
	}

	var ids []string
	for i := range maxAccountUploads {
		var up Upload
		if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "f" + strconv.Itoa(i) + ".txt", "size": 4}, &up); code != http.StatusOK {
			t.Fatalf("upload %d = %d", i, code)
		}
		ids = append(ids, up.ID)
	}
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "fifth.txt", "size": 4}, nil); code != http.StatusConflict {
		t.Errorf("a fifth upload under way = %d", code)
	}
	var list Uploads
	if code := call(t, http.MethodGet, base+"/uploads", nil, &list); code != http.StatusOK || len(list.Items) != maxAccountUploads {
		t.Errorf("the uploads under way = %d %+v", code, list)
	}
	for _, id := range ids {
		if code := call(t, http.MethodDelete, base+"/uploads/"+id, nil, nil); code != http.StatusOK {
			t.Fatalf("cancel = %d", code)
		}
	}

	// Big uploads hold twice their size until web2 has no room for another.
	room, err := UploadRoom.Call(ctx, local, UploadRoomInput{accountInput: accountInput{Account: e.slug}}, agent.CallOptions{})
	if err != nil || !room.RoomKnown {
		t.Fatalf("room = %+v, %v", room, err)
	}
	big, held := int64(maxUpload), int64(0)
	for i := 0; 2*big <= room.RoomBytes-held; i++ {
		if i == maxAccountUploads-1 {
			t.Fatalf("web2 has room for %d uploads of %d bytes; the test needs fewer", maxAccountUploads, big)
		}
		if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "big" + strconv.Itoa(i) + ".iso", "size": big}, nil); code != http.StatusOK {
			t.Fatalf("big upload %d = %d", i, code)
		}
		held += 2 * big
	}
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "more.iso", "size": big}, nil); code != http.StatusInsufficientStorage {
		t.Errorf("an upload beyond web2's room = %d", code)
	}
}
