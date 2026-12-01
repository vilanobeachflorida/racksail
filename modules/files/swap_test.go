package files

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// swap is an account renaming what the file manager checked before the
// agent reads it: it comes once, before the read it is set for.
type swap struct {
	mu     sync.Mutex
	before string
	rename func()
}

func (s *swap) set(before string, rename func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before, s.rename = before, rename
}

func (s *swap) at(read string) {
	s.mu.Lock()
	rename := s.rename
	if read == s.before {
		s.rename = nil
	} else {
		rename = nil
	}
	s.mu.Unlock()
	if rename != nil {
		rename()
	}
}

// swapping is the machine's files, with a swap coming before the reads
// through views reading as an account's user.
type swapping struct {
	system.Files
	s *swap
}

func (f *swapping) Beneath(root string) system.Files {
	return &swapping{Files: f.Files.Beneath(root), s: f.s}
}

func (f *swapping) ReadingAs(uid, gid int) system.Files {
	return &swappedReads{Files: f.Files.(system.ReadsAs).ReadingAs(uid, gid), s: f.s}
}

type swappedReads struct {
	system.Files
	s *swap
}

func (f *swappedReads) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	f.s.at("Open")
	return f.Files.Open(ctx, p)
}

func (f *swappedReads) OpenRandom(ctx context.Context, p string) (system.RandomReader, error) {
	f.s.at("OpenRandom")
	return f.Files.OpenRandom(ctx, p)
}

func (f *swappedReads) ReadDir(ctx context.Context, p string) ([]system.FileInfo, error) {
	f.s.at("ReadDir")
	return f.Files.ReadDir(ctx, p)
}

func (f *swappedReads) OpenTree(ctx context.Context, p string) (system.Tree, error) {
	f.s.at("OpenTree")
	return f.Files.OpenTree(ctx, p)
}

// swapMachine is a machine with acme's files on it, as the swaps need
// them. Paths are within acme's folder, and everything belongs to someone
// other than acme's user, whom only the bits for everyone apply to.
type swapMachine struct {
	agent  *agent.Local
	swap   *swap
	put    func(rel, content string, mode fs.FileMode)
	mkdir  func(rel string, mode fs.FileMode)
	rename func(from, to string)
	exists func(rel string) bool
	// owns says whether the agent can give what it makes to acme's user,
	// which takes root on a server.
	owns bool
}

// linuxSwapMachine is the Linux adapters, as linuxAgent runs on, over a
// machine root in a temporary directory.
func linuxSwapMachine(t *testing.T) *swapMachine {
	b, root := linuxMachine(t)
	s := &swap{}
	b.Files = &swapping{Files: b.Files, s: s}
	host := func(rel string) string {
		return filepath.Join(root, "srv/racksail/accounts/acme", filepath.FromSlash(rel))
	}
	return &swapMachine{
		agent: agent.NewLocal(b, nil),
		swap:  s,
		put: func(rel, content string, mode fs.FileMode) {
			if err := os.WriteFile(host(rel), []byte(content), mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(host(rel), mode); err != nil {
				t.Fatal(err)
			}
		},
		mkdir: func(rel string, mode fs.FileMode) {
			if err := os.MkdirAll(host(rel), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(host(rel), mode); err != nil {
				t.Fatal(err)
			}
		},
		rename: func(from, to string) {
			if err := os.Rename(host(from), host(to)); err != nil {
				t.Error(err)
			}
		},
		exists: func(rel string) bool {
			_, err := os.Lstat(host(rel))
			return err == nil
		},
		owns: os.Getuid() == 0,
	}
}

// simSwapMachine is the simulated server, where everything is root's.
func simSwapMachine(t *testing.T) *swapMachine {
	b := sim.New(sim.Options{}).Backend()
	files := b.Files
	s := &swap{}
	b.Files = &swapping{Files: files, s: s}
	abs := func(rel string) string { return path.Join(system.AccountDir("acme"), rel) }
	if err := b.Users.CreateUser(ctx, system.User{Name: "acme", UID: system.AccountUIDMin + 1, Home: system.AccountDir("acme"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	mkdir := func(rel string, mode fs.FileMode) {
		if err := files.Mkdir(ctx, abs(rel), mode, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
		if err := files.Chmod(ctx, abs(rel), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"/srv", "/srv/racksail", system.AccountsDir} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	mkdir("", 0o755)
	return &swapMachine{
		agent: agent.NewLocal(b, nil),
		swap:  s,
		put: func(rel, content string, mode fs.FileMode) {
			if err := files.WriteFile(ctx, abs(rel), []byte(content), mode, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		},
		mkdir: mkdir,
		rename: func(from, to string) {
			if err := files.Rename(ctx, abs(from), abs(to)); err != nil {
				t.Error(err)
			}
		},
		exists: func(rel string) bool {
			_, err := files.Stat(ctx, abs(rel))
			return err == nil
		},
		owns: true,
	}
}

// What the file manager checks by name, the account can rename before the
// agent, as root, opens it. What it reads for the account it reads as the
// account's user, going by what it opened, so the account gets nothing its
// user couldn't read: not a file swapped in under a name that was checked,
// nor one in a folder swapped in.
func TestReadsGoByWhatTheyOpen(t *testing.T) {
	for name, machine := range map[string]func(*testing.T) *swapMachine{"linux": linuxSwapMachine, "sim": simSwapMachine} {
		t.Run(name, func(t *testing.T) { readsGoByWhatTheyOpen(t, machine(t)) })
	}
}

func readsGoByWhatTheyOpen(t *testing.T, m *swapMachine) {
	c, s := m.agent, m.swap
	// In each folder, which acme's user may write, a file it may read and
	// one only its owner may, and a folder it may enter and one it may
	// not.
	fresh := func(dir string) {
		t.Helper()
		m.mkdir(dir, 0o777)
		m.put(dir+"/notes.txt", "mine: hello\n", 0o644)
		m.put(dir+"/secret.txt", "kept: hello\n", 0o600)
		m.mkdir(dir+"/open", 0o755)
		m.put(dir+"/open/index.html", "mine: hello\n", 0o644)
		m.mkdir(dir+"/private", 0o755)
		m.put(dir+"/private/index.html", "kept: hello\n", 0o644)
		m.mkdir(dir+"/private", 0o700)
	}
	swapFile := func(dir string) func() {
		return func() {
			m.rename(dir+"/notes.txt", dir+"/notes.old")
			m.rename(dir+"/secret.txt", dir+"/notes.txt")
		}
	}
	swapFolder := func(dir string) func() {
		return func() {
			m.rename(dir+"/open", dir+"/open.old")
			m.rename(dir+"/private", dir+"/open")
		}
	}
	denied := func(what string, err error) {
		t.Helper()
		if !ErrFileDenied.Is(err) {
			t.Errorf("%s: %v", what, err)
		}
	}
	gone := func(rel string) {
		t.Helper()
		if m.exists(rel) {
			t.Errorf("%s was made", rel)
		}
	}
	files := accountInput{Account: "acme"}

	fresh("read")
	s.set("OpenRandom", swapFile("read"))
	_, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("read/notes.txt")}, agent.CallOptions{})
	denied("reading a file swapped in", err)
	s.set("OpenRandom", swapFolder("read"))
	_, err = Read.Call(ctx, c, ReadInput{PathInput: acmeAt("read/open/index.html")}, agent.CallOptions{})
	denied("reading through a folder swapped in", err)
	if got, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("read/open.old/index.html")}, agent.CallOptions{}); err != nil || string(got.Content) != "mine: hello\n" {
		t.Errorf("reading what acme's user may = %q, %v", got.Content, err)
	}

	fresh("list")
	s.set("ReadDir", swapFolder("list"))
	_, err = List.Call(ctx, c, acmeAt("list/open"), agent.CallOptions{})
	denied("listing a folder swapped in", err)

	fresh("copy")
	s.set("Open", swapFile("copy"))
	_, err = Copy.Call(ctx, c, CopyInput{accountInput: files, From: "copy/notes.txt", To: "copy/notes.copy"}, agent.CallOptions{})
	denied("copying a file swapped in", err)
	gone("copy/notes.copy")
	// Copying a folder makes the copy before it lists the folder.
	if m.owns {
		s.set("ReadDir", swapFolder("copy"))
		_, err = Copy.Call(ctx, c, CopyInput{accountInput: files, From: "copy/open", To: "copy/open.copy"}, agent.CallOptions{})
		denied("copying a folder swapped in", err)
		gone("copy/open.copy/index.html")
	}

	fresh("search")
	s.set("Open", swapFile("search"))
	found, err := Search.Call(ctx, c, SearchInput{PathInput: acmeAt("search"), Text: "hello"}, agent.CallOptions{})
	if err != nil || len(found.Matches) != 1 || found.Matches[0].Entry.Path != "search/open/index.html" {
		t.Errorf("searching = %+v, %v", found, err)
	}

	fresh("pack")
	s.set("OpenTree", swapFolder("pack"))
	_, err = Pack.Call(ctx, c, PackInput{accountInput: files, Dir: "pack", Names: []string{"open"}, Dest: "pack/open.zip", Format: system.FormatZip}, agent.CallOptions{})
	denied("packing a folder swapped in", err)
	gone("pack/open.zip")

	// The folder unpacked into is there already, as making it takes giving
	// it to acme's user.
	fresh("unpack")
	m.mkdir("unpack/site", 0o777)
	m.put("unpack/site.zip", zipOf(t, "index.html", "mine\n"), 0o644)
	m.put("unpack/backup.zip", zipOf(t, "secret.txt", "kept\n"), 0o600)
	s.set("OpenTree", func() {
		m.rename("unpack/site.zip", "unpack/site.old")
		m.rename("unpack/backup.zip", "unpack/site.zip")
	})
	_, err = Unpack.Call(ctx, c, UnpackInput{accountInput: files, Archive: "unpack/site.zip", Dest: "unpack/site"}, agent.CallOptions{})
	denied("unpacking an archive swapped in", err)
	gone("unpack/site/secret.txt")
}

// zipOf returns a zip archive holding one file.
func zipOf(t *testing.T, name, content string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err == nil {
		_, err = io.WriteString(w, content)
	}
	if err == nil {
		err = zw.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.String()
}
