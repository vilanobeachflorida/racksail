package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An account's people work with its files through the API: those who may
// change them save, move and delete, and those who may only read them get
// refused; an upload comes in pieces; a file is compared with its snapshot.
func TestFileManagerAPI(t *testing.T) {
	e := newEnv(t)
	e.mkdir(t, "site")
	owner := e.apiServer(t, e.owner())
	base := owner.URL + "/api/v1/files/accounts/" + string(e.scope.ID)

	var saved Entry
	if code := call(t, http.MethodPut, base+"/content", map[string]any{"path": "site/index.html", "content": "<h1>Hi</h1>\n", "create": true}, &saved); code != http.StatusOK || saved.Size != 12 {
		t.Fatalf("save = %d %+v", code, saved)
	}
	var text FileText
	if code := call(t, http.MethodGet, base+"/content?path=site/index.html", nil, &text); code != http.StatusOK || text.Content != "<h1>Hi</h1>\n" || !text.Writable {
		t.Fatalf("read = %d %+v", code, text)
	}
	// A save from what someone else changed since is refused.
	if code := call(t, http.MethodPut, base+"/content", map[string]any{"path": "site/index.html", "content": "x", "expect": strings.Repeat("0", 64)}, nil); code != http.StatusConflict {
		t.Errorf("a stale save = %d", code)
	}
	// A dry run changes nothing.
	if code := call(t, http.MethodPost, base+"/folders?dryRun=true", map[string]any{"path": "site/new"}, nil); code != http.StatusOK || e.exists("/srv/racksail/accounts/"+e.slug+"/site/new") {
		t.Errorf("a dry run made the folder: %d", code)
	}
	var listing Listing
	if code := call(t, http.MethodGet, base+"/entries?path=site", nil, &listing); code != http.StatusOK || len(listing.Entries) != 1 {
		t.Fatalf("list = %d %+v", code, listing)
	}
	var renamed Entry
	if code := call(t, http.MethodPost, base+"/rename", map[string]any{"path": "site/index.html", "name": "home.html"}, &renamed); code != http.StatusOK || renamed.Path != "site/home.html" {
		t.Errorf("rename = %d %+v", code, renamed)
	}
	var copied Moved
	if code := call(t, http.MethodPost, base+"/copy", map[string]any{"paths": []string{"site/home.html"}, "to": "site"}, &copied); code != http.StatusOK || copied.Entries[0].Path != "site/home (2).html" {
		t.Errorf("copy = %d %+v", code, copied)
	}
	var trashed Trashed
	if code := call(t, http.MethodPost, base+"/trash", map[string]any{"paths": []string{"site/home (2).html"}}, &trashed); code != http.StatusOK || len(trashed.Items) != 1 || trashed.Items[0].DeletedBy != "owner" {
		t.Errorf("trash = %d %+v", code, trashed)
	}
	var emptied TrashEmptied
	if code := call(t, http.MethodDelete, base+"/trash", nil, &emptied); code != http.StatusOK || emptied.Items != 1 {
		t.Errorf("empty = %d %+v", code, emptied)
	}

	// An upload in two pieces, the first sent twice.
	piece := bytes.Repeat([]byte("a"), uploadPieceBytes)
	var up Upload
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "site/big.bin", "size": uploadPieceBytes + 3}, &up); code != http.StatusOK || up.Pieces != 2 {
		t.Fatalf("start = %d %+v", code, up)
	}
	for i, data := range [][]byte{piece, piece, []byte("end")} {
		index := min(i, 1)
		if i == 1 {
			index = 0
		}
		req, _ := http.NewRequest(http.MethodPut, base+"/uploads/"+up.ID+"/pieces/"+[]string{"0", "1"}[index], bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("piece %d = %v %v", i, resp, err)
		}
		resp.Body.Close()
	}
	var done Entry
	if code := call(t, http.MethodPost, base+"/uploads/"+up.ID+"/finish", nil, &done); code != http.StatusOK || done.Size != uploadPieceBytes+3 {
		t.Fatalf("finish = %d %+v", code, done)
	}
	resp, err := http.Get(base + "/download?path=site/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(got) != uploadPieceBytes+3 || !strings.HasSuffix(string(got), "aend") || resp.Header.Get("Content-Disposition") == "" {
		t.Errorf("download = %d, %d bytes", resp.StatusCode, len(got))
	}

	// Someone who may only read is refused changes.
	reader := e.apiServer(t, e.reader())
	rbase := reader.URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	if code := call(t, http.MethodGet, rbase+"/entries?path=site", nil, &listing); code != http.StatusOK {
		t.Errorf("a reader's list = %d", code)
	}
	if code := call(t, http.MethodPut, rbase+"/content", map[string]any{"path": "site/x.txt", "content": "x"}, nil); code != http.StatusForbidden {
		t.Errorf("a reader's save = %d", code)
	}
	// Someone of another account doesn't see it at all.
	other, _ := e.account(t)
	stranger := e.owner()
	stranger.Grants[0].Scope = other
	if code := call(t, http.MethodGet, e.apiServer(t, stranger).URL+"/api/v1/files/accounts/"+string(e.scope.ID)+"/entries", nil, nil); code != http.StatusNotFound {
		t.Errorf("another account's owner = %d", code)
	}
}

// A file is compared with the snapshots the listing offers, and read and
// downloaded from them, but from no other directory, whatever it is called.
func TestVersionsAPI(t *testing.T) {
	e := newEnv(t)
	snap := e.snapshot(t, "chg_before", "notes.txt", "one\ntwo\n")
	e.put(t, "notes.txt", "one\nthree\n")
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)

	var versions VersionList
	if code := call(t, http.MethodGet, base+"/versions?path=notes.txt", nil, &versions); code != http.StatusOK || len(versions.Versions) != 1 || versions.Versions[0].ID != snap {
		t.Fatalf("versions = %d %+v", code, versions)
	}
	var diff Diff
	if code := call(t, http.MethodGet, base+"/diff?path=notes.txt", nil, &diff); code != http.StatusOK || diff.Version != snap || diff.Added != 1 || diff.Removed != 1 {
		t.Errorf("diff = %d %+v", code, diff)
	}
	var text FileText
	if code := call(t, http.MethodGet, base+"/content?path=notes.txt&version="+url.QueryEscape(snap), nil, &text); code != http.StatusOK || text.Content != "one\ntwo\n" || text.Writable {
		t.Errorf("the snapshot's text = %d %+v", code, text)
	}
	resp, err := http.Get(base + "/download?path=notes.txt&version=" + url.QueryEscape(snap))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(got) != "one\ntwo\n" {
		t.Errorf("the snapshot's download = %d %q", resp.StatusCode, got)
	}

	// The account makes a folder named like a snapshot in its own files;
	// one the listing doesn't offer is never read, nor compared with.
	planted := path.Join(".snapshots/racksail/chg_before", agent.SnapshotOf(system.AccountDir(e.slug)))
	e.mkdir(t, planted)
	e.put(t, planted+"/notes.txt", "planted\n")
	unlisted := path.Join(system.AccountDir(e.slug), planted)
	for _, u := range []string{"/content", "/download", "/diff"} {
		resp, err := http.Get(base + u + "?path=notes.txt&version=" + url.QueryEscape(unlisted))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || strings.Contains(string(got), "planted") {
			t.Errorf("%s from a folder that isn't listed = %d %s", u, resp.StatusCode, got)
		}
	}
}

// The panel's terminal opens with a ticket only the session that asked for
// it uses, once; a shell's terminal needs shell access; the log says who
// opened what, and keeps what root terminals showed.
func TestTerminalAPI(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	srv := e.apiServer(t, owner)
	ws := "ws" + strings.TrimPrefix(srv.URL, "http")
	var tk TerminalTicket
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/files/terminals", map[string]any{"account": e.scope.ID}, &tk); code != http.StatusConflict {
		t.Errorf("a terminal without shell access = %d", code)
	}
	e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/files/terminals", map[string]any{"account": e.scope.ID, "cols": 90, "rows": 20}, &tk); code != http.StatusOK || tk.Kind != "account" {
		t.Fatalf("ticket = %d %+v", code, tk)
	}
	conn, _, err := websocket.DefaultDialer.Dial(ws+tk.URL, http.Header{"Origin": {srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"input","data":"pwd\r"}`)); err != nil {
		t.Fatal(err)
	}
	if out := readWS(t, conn, "/srv/racksail/accounts/"+e.slug+"\r\n"); !strings.Contains(out, e.slug+"@") {
		t.Errorf("the shell showed %q", out)
	}
	_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"input","data":"exit\r"}`))
	waitClosed(t, conn)
	// The ticket was used.
	if _, resp, err := websocket.DefaultDialer.Dial(ws+tk.URL, nil); err == nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("a used ticket = %v", resp)
	}

	// The root terminal is the server's sign-in prompt, and what it shows
	// is kept.
	admin := e.admin()
	asrv := e.apiServer(t, admin)
	aws := "ws" + strings.TrimPrefix(asrv.URL, "http")
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/files/terminals/root", map[string]any{}, nil); code != http.StatusForbidden {
		t.Errorf("an account's owner's root terminal = %d", code)
	}
	if code := call(t, http.MethodPost, asrv.URL+"/api/v1/files/terminals/root", map[string]any{}, &tk); code != http.StatusOK || tk.Kind != "root" {
		t.Fatalf("root ticket = %d %+v", code, tk)
	}
	// Another session can't use it.
	if code := call(t, http.MethodGet, srv.URL+tk.URL, nil, nil); code != http.StatusNotFound {
		t.Errorf("someone else's ticket = %d", code)
	}
	if code := call(t, http.MethodPost, asrv.URL+"/api/v1/files/terminals/root", map[string]any{}, &tk); code != http.StatusOK {
		t.Fatal(code)
	}
	conn, _, err = websocket.DefaultDialer.Dial(aws+tk.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	readWS(t, conn, "login: ")
	for _, typed := range []string{"root\r", "secret\r", "whoami\r", "exit\r"} {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"input","data":"`+strings.TrimSuffix(typed, "\r")+`\r"}`))
	}
	waitClosed(t, conn)

	var log SessionList
	deadline := time.Now().Add(5 * time.Second)
	for {
		if code := call(t, http.MethodGet, asrv.URL+"/api/v1/files/terminal-sessions", nil, &log); code != http.StatusOK {
			t.Fatal(code)
		}
		if len(log.Sessions) == 2 && !log.Sessions[0].Ended.IsZero() || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(log.Sessions) != 2 || log.Sessions[0].Kind != "root" || !log.Sessions[0].Logged || log.Sessions[1].Account != e.scope.ID || log.Sessions[1].Reason != "exited" {
		t.Fatalf("log = %+v", log.Sessions)
	}
	var tr Transcript
	if code := call(t, http.MethodGet, asrv.URL+"/api/v1/files/terminal-sessions/"+log.Sessions[0].ID+"/transcript", nil, &tr); code != http.StatusOK {
		t.Fatal(code)
	}
	if s := string(tr.Data); !strings.Contains(s, "login: ") || !strings.Contains(s, "root\r\n") || strings.Contains(s, "secret") {
		t.Errorf("transcript = %q", s)
	}
	// The account's owner sees the account's shells, not root terminals.
	var mine SessionList
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/files/terminal-sessions?account="+string(e.scope.ID), nil, &mine); code != http.StatusOK || len(mine.Sessions) != 1 {
		t.Errorf("the owner's log = %d %+v", code, mine)
	}
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/files/terminal-sessions/"+log.Sessions[0].ID+"/transcript", nil, nil); code != http.StatusForbidden {
		t.Errorf("the owner reading a root transcript = %d", code)
	}
}

// readWS reads a terminal's WebSocket until it shows want.
func readWS(t *testing.T, conn *websocket.Conn, want string) string {
	t.Helper()
	var out strings.Builder
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for !strings.Contains(out.String(), want) {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read %q: %v", out.String(), err)
		}
		out.Write(data)
	}
	return out.String()
}

// waitClosed reads until the terminal closes.
func waitClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			if !websocket.IsCloseError(err, websocket.CloseNormalClosure) && strings.Contains(err.Error(), "timeout") {
				t.Fatalf("the terminal didn't close: %v", err)
			}
			conn.Close()
			return
		}
	}
}

// SSH keys that reach an account are listed with who they belong to.
func TestKeysAPI(t *testing.T) {
	e := newEnv(t)
	ada := e.person(t, "ada", "owner", testKey)
	e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{SSH: true, People: []store.ID{ada}})})
	e.sftpUser(t, SFTPUserSpec{Name: "designer", SSHKeys: []SSHKey{{Name: "desk", PublicKey: otherKey}}}, "")
	srv := e.apiServer(t, e.owner())
	var keys AccountKeys
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/files/accounts/"+string(e.scope.ID)+"/ssh-keys", nil, &keys); code != http.StatusOK {
		t.Fatal(code)
	}
	if len(keys.Keys) != 2 || keys.Keys[0].Source != "person" || keys.Keys[0].OwnerName != "ada" || !keys.Keys[0].Active ||
		keys.Keys[1].Source != "sftp" || keys.Keys[1].Login != e.slug+"-designer" || !strings.HasPrefix(keys.Keys[1].Fingerprint, "SHA256:") {
		t.Errorf("keys = %+v", keys.Keys)
	}
}

// The audit log names a restore from the trash by where the item went
// back to, and one that failed, or a deletion for good that failed, by
// what was asked, since nothing came of it.
func TestTrashAuditSummaries(t *testing.T) {
	e := newEnv(t)
	e.put(t, "notes.txt", "one")
	owner := e.apiServer(t, e.owner())
	base := owner.URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	var trashed Trashed
	if code := call(t, http.MethodPost, base+"/trash", map[string]any{"paths": []string{"notes.txt"}}, &trashed); code != http.StatusOK || len(trashed.Items) != 1 {
		t.Fatalf("trash = %d %+v", code, trashed)
	}
	item := trashed.Items[0].ID
	audited := func(t *testing.T) events.AuditRecord {
		t.Helper()
		recs, _, err := e.Events.QueryAudit(ctx, events.Query{Subject: e.scope.ID, Types: []string{"files.file.write"}, Limit: 1})
		if err != nil || len(recs) != 1 {
			t.Fatalf("audit = %+v, %v", recs, err)
		}
		return recs[0]
	}
	// Something else is where it was now, so it can't go back there.
	e.put(t, "notes.txt", "two")
	if code := call(t, http.MethodPost, base+"/trash/"+item+"/restore", map[string]any{}, nil); code < 400 {
		t.Fatalf("restoring over another file = %d", code)
	}
	if r := audited(t); r.Outcome != events.OutcomeFailed || r.Summary != "Restored the trash's item "+item {
		t.Errorf("a failed restore is audited as %q, %s", r.Summary, r.Outcome)
	}
	if code := call(t, http.MethodPost, base+"/trash/"+item+"/restore", map[string]any{"to": "notes.txt"}, nil); code < 400 {
		t.Fatalf("restoring over another file = %d", code)
	}
	if r := audited(t); r.Summary != "Restored the trash's item "+item+" to notes.txt" {
		t.Errorf("a failed restore elsewhere is audited as %q", r.Summary)
	}
	var back Entry
	if code := call(t, http.MethodPost, base+"/trash/"+item+"/restore", map[string]any{"to": "notes-old.txt"}, &back); code != http.StatusOK || back.Path != "notes-old.txt" {
		t.Fatalf("restore = %d %+v", code, back)
	}
	if r := audited(t); r.Outcome != events.OutcomeSuccess || r.Summary != "Restored notes-old.txt from the trash" {
		t.Errorf("a restore is audited as %q, %s", r.Summary, r.Outcome)
	}

	// Deleting for good that fails names the item asked for.
	if code := call(t, http.MethodPost, base+"/trash", map[string]any{"paths": []string{"notes.txt"}}, &trashed); code != http.StatusOK {
		t.Fatalf("trash = %d", code)
	}
	item = trashed.Items[0].ID
	e.Machine.FailNext("files.remove_all", path.Join(system.AccountDir(e.slug), ".trash", item), errors.New("disk on fire"))
	if code := call(t, http.MethodDelete, base+"/trash/"+item, nil, nil); code < 400 {
		t.Fatalf("a failed deletion = %d", code)
	}
	if r := audited(t); r.Outcome != events.OutcomeFailed || r.Summary != "Deleted the trash's item "+item+" for good" {
		t.Errorf("a failed deletion is audited as %q, %s", r.Summary, r.Outcome)
	}
	var emptied TrashEmptied
	if code := call(t, http.MethodDelete, base+"/trash", nil, &emptied); code != http.StatusOK || emptied.Items != 1 {
		t.Fatalf("empty = %d %+v", code, emptied)
	}
	if r := audited(t); r.Summary != "Deleted 1 items of the trash for good" {
		t.Errorf("emptying the trash is audited as %q", r.Summary)
	}

	// An item holding what the account's user may not delete stays, and
	// deleting it alone for good is refused.
	e.mkdir(t, "box")
	if code := call(t, http.MethodPost, base+"/trash", map[string]any{"paths": []string{"box"}}, &trashed); code != http.StatusOK {
		t.Fatalf("trash = %d", code)
	}
	item = trashed.Items[0].ID
	sealed := path.Join(system.AccountDir(e.slug), ".trash", item, "item", "sealed")
	if err := e.Machine.Backend().Files.Mkdir(ctx, sealed, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Machine.Backend().Files.WriteFile(ctx, sealed+"/root.txt", []byte("root's"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if code := call(t, http.MethodDelete, base+"/trash/"+item, nil, nil); code != http.StatusForbidden {
		t.Errorf("deleting an item the user can't delete = %d", code)
	}
	if r := audited(t); r.Outcome != events.OutcomeFailed || r.Summary != "Deleted the trash's item "+item+" for good" {
		t.Errorf("a refused deletion is audited as %q, %s", r.Summary, r.Outcome)
	}
	if code := call(t, http.MethodDelete, base+"/trash", nil, &emptied); code != http.StatusOK || emptied.Items != 0 || emptied.Kept != 1 {
		t.Fatalf("empty = %d %+v", code, emptied)
	}
	if r := audited(t); r.Summary != "Deleted 0 items of the trash for good, leaving 1 that hold what the account's user may not delete" {
		t.Errorf("emptying the trash, leaving an item, is audited as %q", r.Summary)
	}
	if !e.exists(sealed + "/root.txt") {
		t.Error("what the user can't delete was deleted")
	}
}

// A folder that can't be made is audited as tried.
func TestFailedFolderIsAudited(t *testing.T) {
	e := newEnv(t)
	e.put(t, "taken", "a file")
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	if code := call(t, http.MethodPost, base+"/folders", map[string]any{"path": "taken/inner"}, nil); code < 400 {
		t.Fatalf("making a folder in a file = %d", code)
	}
	recs, _, err := e.Events.QueryAudit(ctx, events.Query{Subject: e.scope.ID, Types: []string{"files.file.write"}, Limit: 1})
	if err != nil || len(recs) != 1 || recs[0].Outcome != events.OutcomeFailed || recs[0].Summary != "Made the folder taken/inner" {
		t.Errorf("audit = %+v, %v", recs, err)
	}
}

// What the audit log says of a deletion for good that failed.
func TestEmptiedSummary(t *testing.T) {
	failed := errors.New("failed")
	for _, c := range []struct {
		items []string
		err   error
		want  string
	}{
		{nil, nil, "Deleted 3 items of the trash for good"},
		{nil, failed, "Emptied the trash"},
		{[]string{"20261109221500-0a1b2c3d"}, failed, "Deleted the trash's item 20261109221500-0a1b2c3d for good"},
		{[]string{"20261109221500-0a1b2c3d", "20261109221501-0a1b2c3e"}, failed, "Deleted 2 items of the trash for good"},
	} {
		if got := emptiedSummary(TrashEmptied{Items: 3}, c.items, c.err); got != c.want {
			t.Errorf("%v %v = %q, want %q", c.items, c.err, got, c.want)
		}
	}
}

// Each way the file manager puts files in place says so, with where they
// went, so scans of new files read them as they read uploads; a dry run
// says nothing.
func TestFileManagerSaysWhatItWrote(t *testing.T) {
	e := newEnv(t)
	e.mkdir(t, "site")
	sub := e.Events.Subscribe(events.Filter{Types: []string{EventWritten}}, 64)
	defer sub.Close()
	srv := e.apiServer(t, e.owner())
	base := srv.URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	wrote := func(what string, want ...string) {
		t.Helper()
		select {
		case ev := <-sub.C:
			var data FileEvent
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatal(err)
			}
			if data.Account != e.scope.ID || !slices.Equal(data.Paths, want) || ev.Scope != e.scope {
				t.Errorf("%s said it wrote %+v in %v", what, data, ev.Scope)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s didn't say what it wrote", what)
		}
	}
	do := func(method, p string, body map[string]any) {
		t.Helper()
		if code := call(t, method, base+p, body, nil); code != http.StatusOK {
			t.Fatalf("%s %s = %d", method, p, code)
		}
	}

	do(http.MethodPut, "/content?dryRun=true", map[string]any{"path": "site/index.php", "content": "<?php echo 1;", "create": true})
	do(http.MethodPut, "/content", map[string]any{"path": "site/index.php", "content": "<?php echo 1;", "create": true})
	wrote("saving", "site/index.php")
	do(http.MethodPost, "/copy", map[string]any{"paths": []string{"site/index.php"}, "to": "site"})
	wrote("copying", "site/index (2).php")
	do(http.MethodPost, "/rename", map[string]any{"path": "site/index (2).php", "name": "shell.php"})
	wrote("renaming", "site/shell.php")
	e.mkdir(t, "public")
	do(http.MethodPost, "/move", map[string]any{"paths": []string{"site/shell.php"}, "to": "public"})
	wrote("moving", "public/shell.php")
	do(http.MethodPost, "/compress", map[string]any{"dir": "public", "names": []string{"shell.php"}, "dest": "site/shell.zip"})
	wrote("compressing", "site/shell.zip")
	do(http.MethodPost, "/extract?dryRun=true", map[string]any{"archive": "site/shell.zip", "dest": "unpacked"})
	do(http.MethodPost, "/extract", map[string]any{"archive": "site/shell.zip", "dest": "unpacked"})
	wrote("extracting", "unpacked")
	select {
	case ev := <-sub.C:
		t.Errorf("more was said: %s %s", ev.Message, ev.Data)
	case <-time.After(50 * time.Millisecond):
	}
}
