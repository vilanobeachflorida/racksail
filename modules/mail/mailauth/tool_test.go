package mailauth

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeIMAP is an IMAP server with just enough of Cyrus to test the tool
// against: folders by user, quotas, SASL PLAIN with an administrator who
// may act for anyone, APPEND with LITERAL+ and UID FETCH.
type fakeIMAP struct {
	mu       sync.Mutex
	admin    string
	password map[string]string
	folders  map[string]map[string][]fakeMessage
	quota    map[string]int64
	l        net.Listener
}

type fakeMessage struct {
	flags string
	date  string
	data  []byte
}

func newFakeIMAP(t *testing.T) *fakeIMAP {
	t.Helper()
	return newFakeIMAPAt(t, "127.0.0.1:0")
}

func newFakeIMAPAt(t *testing.T, addr string) *fakeIMAP {
	t.Helper()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIMAP{admin: AdminUser, password: map[string]string{AdminUser: "secret"}, folders: map[string]map[string][]fakeMessage{}, quota: map[string]int64{}, l: l}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeIMAP) addr() string { return f.l.Addr().String() }

// args splits a command's arguments, reading quoted strings and literals.
func (f *fakeIMAP) args(r *bufio.Reader, rest string) []string {
	var out []string
	for {
		rest = strings.TrimLeft(rest, " ")
		if rest == "" {
			return out
		}
		switch {
		case rest[0] == '"':
			end := strings.Index(rest[1:], `"`)
			out, rest = append(out, rest[1:end+1]), rest[end+2:]
		case rest[0] == '{':
			end := strings.IndexByte(rest, '}')
			n, _ := strconv.Atoi(strings.TrimSuffix(rest[1:end], "+"))
			buf := make([]byte, n)
			io.ReadFull(r, buf)
			out = append(out, string(buf))
			line, _ := r.ReadString('\n')
			rest = strings.TrimRight(line, "\r\n")
		case rest[0] == '(':
			end := strings.LastIndexByte(rest, ')')
			out, rest = append(out, rest[:end+1]), rest[end+1:]
		default:
			word, after, _ := strings.Cut(rest, " ")
			out, rest = append(out, word), after
		}
	}
}

// userOf turns an administrator's name for a folder, user/jo/Sent@x, into
// the user and the folder.
func userOf(name string) (string, string) {
	rest, ok := strings.CutPrefix(name, "user/")
	if !ok {
		return "", name
	}
	at := strings.LastIndexByte(rest, '@')
	local, domain := rest[:at], rest[at+1:]
	user, folder, _ := strings.Cut(local, "/")
	if folder == "" {
		folder = "INBOX"
	}
	return user + "@" + domain, folder
}

func (f *fakeIMAP) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	w := func(format string, a ...any) { fmt.Fprintf(c, format+"\r\n", a...) }
	w("* OK fake Cyrus ready")
	var user, selected string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, rest, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		verb, rest, _ := strings.Cut(rest, " ")
		if strings.EqualFold(verb, "UID") {
			verb, rest, _ = strings.Cut(rest, " ")
			verb = "UID " + verb
		}
		args := f.args(r, rest)
		f.mu.Lock()
		reply := "OK done"
		switch strings.ToUpper(verb) {
		case "CAPABILITY":
			w("* CAPABILITY IMAP4rev1 LITERAL+ SASL-IR CREATE-SPECIAL-USE AUTH=PLAIN")
		case "AUTHENTICATE":
			raw, _ := base64.StdEncoding.DecodeString(args[1])
			parts := strings.Split(string(raw), "\x00")
			switch {
			case f.password[parts[1]] != parts[2]:
				reply = "NO [AUTHENTICATIONFAILED] wrong"
			case parts[0] != "" && parts[1] != f.admin:
				reply = "NO not a proxy"
			case parts[0] != "":
				user = parts[0]
			default:
				user = parts[1]
			}
		case "CREATE":
			owner, folder := userOf(args[0])
			if owner == "" {
				owner = user
			}
			if f.folders[owner] == nil && folder != "INBOX" {
				reply = "NO [NONEXISTENT] no INBOX"
				break
			}
			if f.folders[owner] == nil {
				f.folders[owner] = map[string][]fakeMessage{}
			}
			if _, ok := f.folders[owner][folder]; ok {
				reply = "NO [ALREADYEXISTS] Mailbox already exists"
				break
			}
			f.folders[owner][folder] = nil
		case "SETQUOTA":
			owner, _ := userOf(args[0])
			n, _ := strconv.ParseInt(strings.Trim(strings.Fields(args[1])[1], "()"), 10, 64)
			f.quota[owner] = n
		case "GETQUOTAROOT":
			owner, _ := userOf(args[0])
			used := 0
			for _, msgs := range f.folders[owner] {
				for _, m := range msgs {
					used += len(m.data)
				}
			}
			w("* QUOTAROOT %s %s", args[0], args[0])
			w("* QUOTA %s (STORAGE %d %d)", args[0], (used+1023)/1024, f.quota[owner])
		case "DELETE":
			owner, _ := userOf(args[0])
			if f.folders[owner] == nil {
				reply = "NO [NONEXISTENT] Mailbox does not exist"
			}
			delete(f.folders, owner)
		case "RENAME":
			from, _ := userOf(args[0])
			to, _ := userOf(args[1])
			f.folders[to], f.quota[to] = f.folders[from], f.quota[from]
			delete(f.folders, from)
		case "LIST":
			names := slices.Sorted(func(yield func(string) bool) {
				for k := range f.folders[user] {
					if !yield(k) {
						return
					}
				}
			})
			for _, n := range names {
				w(`* LIST (\HasNoChildren) "/" "%s"`, n)
			}
		case "SUBSCRIBE", "LOGOUT":
		case "SELECT", "EXAMINE":
			msgs, ok := f.folders[user][args[0]]
			if !ok {
				reply = "NO [NONEXISTENT] no folder"
				break
			}
			selected = args[0]
			w("* %d EXISTS", len(msgs))
		case "STATUS":
			w(`* STATUS "%s" (MESSAGES %d)`, args[0], len(f.folders[user][args[0]]))
		case "APPEND":
			folder := args[0]
			if _, ok := f.folders[user][folder]; !ok {
				reply = "NO [TRYCREATE] no folder"
				break
			}
			m := fakeMessage{flags: args[1], data: []byte(args[len(args)-1])}
			if len(args) == 4 {
				m.date = args[2]
			}
			f.folders[user][folder] = append(f.folders[user][folder], m)
		case "UID FETCH":
			msgs := f.folders[user][selected]
			wanted := map[int]bool{}
			if args[0] != "1:*" {
				for _, s := range strings.Split(args[0], ",") {
					n, _ := strconv.Atoi(s)
					wanted[n] = true
				}
			}
			for i, m := range msgs {
				uid := i + 1
				if len(wanted) > 0 && !wanted[uid] {
					continue
				}
				if strings.Contains(args[1], "BODY.PEEK[]") {
					fmt.Fprintf(c, "* %d FETCH (UID %d BODY[] {%d}\r\n%s)\r\n", uid, uid, len(m.data), m.data)
					continue
				}
				head := headerOf(m.data, "Message-ID")
				field := ""
				if head != "" {
					field = "Message-ID: " + head + "\r\n"
				}
				field += "\r\n"
				fmt.Fprintf(c, "* %d FETCH (UID %d FLAGS %s INTERNALDATE \"%s\" RFC822.SIZE %d BODY[HEADER.FIELDS (MESSAGE-ID)] {%d}\r\n%s)\r\n",
					uid, uid, m.flags, m.date, len(m.data), len(field), field)
			}
		default:
			reply = "BAD unknown " + verb
		}
		f.mu.Unlock()
		w("%s %s", tag, reply)
	}
}

func TestToolKeepsMailboxes(t *testing.T) {
	ctx := context.Background()
	cyrus := newFakeIMAP(t)
	tool := &Tool{IMAP: cyrus.addr(), Password: "secret"}
	resp, err := tool.Run(ctx, VerbEnsureMailbox, ToolRequest{Address: "jo@example.com", QuotaKB: 1024})
	if err != nil || !resp.Created {
		t.Fatalf("%+v %v", resp, err)
	}
	// Ensuring again changes nothing and fails nothing.
	if resp, err := tool.Run(ctx, VerbEnsureMailbox, ToolRequest{Address: "jo@example.com", QuotaKB: 2048}); err != nil || resp.Created {
		t.Fatalf("%+v %v", resp, err)
	}
	folders := cyrus.folders["jo@example.com"]
	for _, f := range append([]string{"INBOX"}, "Drafts", "Sent", "Junk", "Trash", "Archive") {
		if _, ok := folders[f]; !ok {
			t.Errorf("no %s folder: %v", f, folders)
		}
	}
	if cyrus.quota["jo@example.com"] != 2048 {
		t.Errorf("quota %d", cyrus.quota["jo@example.com"])
	}
	msg := []byte("Message-ID: <one@example.com>\r\nSubject: hi\r\n\r\nhello\r\n")
	resp, err = tool.Run(ctx, VerbAppend, ToolRequest{Address: "jo@example.com", Messages: []AppendMessage{
		{Folder: "INBOX", Flags: []string{`\Seen`}, Date: "17-Jul-2024 02:44:25 +0000", Data: msg},
		{Folder: "Projects/2026", Data: []byte("Subject: no id\r\n\r\nbody\r\n")},
		{Folder: "INBOX", Data: msg},
	}})
	if err != nil || resp.Appended != 2 || resp.Skipped != 1 {
		t.Fatalf("append: %+v %v", resp, err)
	}
	usage, err := tool.Run(ctx, VerbUsage, ToolRequest{Addresses: []string{"jo@example.com"}})
	if err != nil || usage.Usage["jo@example.com"].UsedKB != 1 || usage.Usage["jo@example.com"].LimitKB != 2048 {
		t.Fatalf("usage: %+v %v", usage, err)
	}
	if _, err := tool.Run(ctx, VerbRenameMailbox, ToolRequest{Address: "jo@example.com", To: "joanna@example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Run(ctx, VerbDeleteMailbox, ToolRequest{Address: "joanna@example.com"}); err != nil {
		t.Fatal(err)
	}
	// Deleting what isn't there is done already.
	if _, err := tool.Run(ctx, VerbDeleteMailbox, ToolRequest{Address: "joanna@example.com"}); err != nil {
		t.Fatal(err)
	}
	if len(cyrus.folders) != 0 {
		t.Errorf("left %v", cyrus.folders)
	}
}

// Cyrus listens only once it has recovered its databases, a while after
// systemd says that it runs. The tool waits for that when it is told to.
func TestToolWaitsForCyrus(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	tool := &Tool{IMAP: addr, Sieve: addr, Password: "secret"}
	mailbox := ToolRequest{Address: "jo@example.com"}
	for _, verb := range []string{VerbEnsureMailbox, VerbSieveList} {
		if _, err := tool.Run(t.Context(), verb, mailbox); !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("%s with nothing listening: %v", verb, err)
		}
	}
	mailbox.WaitSeconds = 60
	done, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	if _, err := tool.Run(done, VerbSieveList, mailbox); err == nil || t.Context().Err() != nil {
		t.Errorf("a wait that is given up: %v", err)
	}
	refused := make(chan error, 1)
	var resp ToolResponse
	go func() {
		var err error
		resp, err = tool.Run(t.Context(), VerbEnsureMailbox, mailbox)
		refused <- err
	}()
	select {
	case err := <-refused:
		t.Fatalf("the tool didn't wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	newFakeIMAPAt(t, addr)
	if err := <-refused; err != nil || !resp.Created {
		t.Errorf("once Cyrus listens: %+v, %v", resp, err)
	}
}

func TestToolCopiesFromAnotherServer(t *testing.T) {
	ctx := context.Background()
	old := newFakeIMAP(t)
	old.password["jo"] = "old pass"
	old.folders["jo"] = map[string][]fakeMessage{
		"INBOX": {{flags: `(\Seen)`, date: "01-Jan-2024 10:00:00 +0000", data: []byte("Message-ID: <a@x>\r\n\r\none\r\n")}},
		"Sent":  {{flags: `()`, date: "02-Jan-2024 10:00:00 +0000", data: []byte("Message-ID: <b@x>\r\n\r\ntwo\r\n")}},
	}
	cyrus := newFakeIMAP(t)
	tool := &Tool{IMAP: cyrus.addr(), Password: "secret"}
	if _, err := tool.Run(ctx, VerbEnsureMailbox, ToolRequest{Address: "jo@example.com"}); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(old.addr())
	p, _ := strconv.Atoi(port)
	src := &IMAPSource{Host: "imap.old-host.example", Port: p, Security: SecurityNone, Username: "jo", Password: "old pass"}
	// The copy connects to what the name resolved to and was checked,
	// here the fake server on loopback, which a real copy refuses.
	if _, err := tool.Run(ctx, VerbListIMAP, ToolRequest{Source: &IMAPSource{Host: "127.0.0.1", Port: p, Security: SecurityNone, Username: "jo", Password: "old pass"}}); err == nil {
		t.Fatal("a copy connected to loopback")
	}
	tool.Source = func(_ context.Context, host string, private bool) (netip.Addr, error) {
		if host != src.Host || private {
			t.Errorf("checked %s, private %v", host, private)
		}
		return netip.MustParseAddr("127.0.0.1"), nil
	}
	list, err := tool.Run(ctx, VerbListIMAP, ToolRequest{Source: src})
	if err != nil || len(list.Folders) != 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	resp, err := tool.Run(ctx, VerbCopyIMAP, ToolRequest{Address: "jo@example.com", Source: src})
	if err != nil || resp.Appended != 2 {
		t.Fatalf("copy: %+v %v", resp, err)
	}
	// A second run, as for catching up before cutover, copies nothing twice.
	resp, err = tool.Run(ctx, VerbCopyIMAP, ToolRequest{Address: "jo@example.com", Source: src})
	if err != nil || resp.Appended != 0 || resp.Skipped != 2 {
		t.Fatalf("second copy: %+v %v", resp, err)
	}
	if got := cyrus.folders["jo@example.com"]["Sent"]; len(got) != 1 || got[0].date != "02-Jan-2024 10:00:00 +0000" {
		t.Errorf("Sent: %+v", got)
	}
	src.Password = "wrong"
	if _, err := tool.Run(ctx, VerbCopyIMAP, ToolRequest{Address: "jo@example.com", Source: src}); err == nil {
		t.Error("a wrong password copied")
	}
}

func TestSourceAddress(t *testing.T) {
	ctx := context.Background()
	own := []netip.Addr{netip.MustParseAddr("203.0.113.10")}
	resolver := func(addrs ...string) Resolver {
		return func(context.Context, string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range addrs {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, nil
		}
	}
	for _, tc := range []struct {
		host    string
		private bool
		lookup  Resolver
		want    string
	}{
		{"imap.old-host.example", false, resolver("198.51.100.7"), "198.51.100.7"},
		{"imap.old-host.example", false, resolver("::ffff:198.51.100.7"), "198.51.100.7"},
		{"198.51.100.7", false, nil, "198.51.100.7"},
		{"inside.example", false, resolver("127.0.0.1"), ""},
		{"inside.example", false, resolver("169.254.169.254"), ""},
		{"inside.example", false, resolver("203.0.113.10"), ""},
		{"inside.example", false, resolver("198.51.100.7", "10.0.0.5"), ""},
		{"inside.example", false, resolver("100.64.1.1"), ""},
		{"lan.example", false, resolver("192.168.1.20"), ""},
		{"lan.example", true, resolver("192.168.1.20"), "192.168.1.20"},
		{"lan.example", true, resolver("127.0.0.1"), ""},
		{"::1", true, nil, ""},
	} {
		got, err := SourceAddress(ctx, tc.host, tc.private, own, tc.lookup)
		if tc.want == "" && err == nil || tc.want != "" && (err != nil || got.String() != tc.want) {
			t.Errorf("SourceAddress(%s, %v) = %v, %v; want %q", tc.host, tc.private, got, err, tc.want)
		}
	}
}
