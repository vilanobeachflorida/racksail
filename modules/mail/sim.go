package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/mail"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// The simulated server's mail: the programs the module's operations run,
// working on files of the machine the way the real ones work on Postfix's
// queue and Cyrus's mailboxes, and logging what Postfix and Rspamd would,
// so the queue, the quarantine, the trace and imports can be tried in
// development and tests.

func init() {
	for name, info := range map[string]sim.PackageInfo{
		"roundcube-core": {Version: "1.6.11+dfsg-1", DownloadBytes: 3 << 20, InstalledBytes: 14 << 20, Depends: []string{"php8.4-cgi"},
			Dirs: []string{"/etc/roundcube", "/usr/share/roundcube/plugins", "/var/lib/roundcube/public_html"}},
		"roundcube-sqlite3": {Version: "1.6.11+dfsg-1", DownloadBytes: 20 << 10, InstalledBytes: 60 << 10, Depends: []string{"sqlite3"},
			Files: map[string]string{render.RoundcubeSQL: "CREATE TABLE system (name varchar(64) NOT NULL PRIMARY KEY, value text);\n"}},
		"roundcube-plugins": {Version: "1.6.11+dfsg-1", DownloadBytes: 600 << 10, InstalledBytes: 3 << 20},
		"php8.4-cgi":        {Version: "8.4.11-1", DownloadBytes: 2 << 20, InstalledBytes: 7 << 20},
		"sqlite3":           {Version: "3.46.1-7", DownloadBytes: 400 << 10, InstalledBytes: 1 << 20},
	} {
		sim.RegisterPackage(name, info)
	}
	sim.RegisterCommand("mail-tool", simTool)
	sim.RegisterProgram(postqueue, simPostqueue)
	sim.RegisterProgram(postsuper, simPostsuper)
	sim.RegisterProgram(postcat, simPostcat)
	sim.RegisterProgram(sendmail, simSendmail)
	sim.RegisterProgram(rspamc, simRspamc)
	sim.RegisterProgram(rspamadm, simRspamadm)
	sim.RegisterProgram(posttls, simProbe)
	sim.RegisterProgram(sqlite3, simSQLite)
}

// simQueueFile keeps the simulated queue.
const simQueueFile = "/var/spool/postfix/racksail-sim-queue.json"

// The units the simulation logs Postfix and Rspamd under.
const (
	simPostfixUnit = "postfix@-.service"
	simRspamdUnit  = rspamdUnit
)

type simQueued struct {
	ID         string            `json:"id"`
	Queue      string            `json:"queue"`
	Arrival    int64             `json:"arrival"`
	Sender     string            `json:"sender"`
	Recipients []QueuedRecipient `json:"recipients"`
	Data       []byte            `json:"data"`
}

type simFolder struct {
	Messages []simMessage `json:"messages"`
}

type simMessage struct {
	UID   int      `json:"uid"`
	Flags []string `json:"flags,omitempty"`
	Date  string   `json:"date"`
	Data  []byte   `json:"data"`
}

// simMailbox is a mailbox as the simulation keeps it, where Cyrus keeps
// its mail.
type simMailbox struct {
	QuotaKB int64                 `json:"quotaKB"`
	NextUID int                   `json:"nextUID"`
	Folders map[string]*simFolder `json:"folders"`
	Scripts map[string]string     `json:"scripts,omitempty"`
	Active  string                `json:"active,omitempty"`
}

func simMailboxFile(address string) string { return cyrusPaths(address)[0] + "/racksail-sim.json" }

func simFail(format string, args ...any) (system.Output, error) {
	msg := fmt.Sprintf(format, args...)
	return system.Output{ExitCode: 1, Stderr: []byte("Error: " + msg + "\n")}, nil
}

func readJSON[T any](ctx context.Context, files system.Files, file string) (T, bool, error) {
	var v T
	data, err := files.ReadFile(ctx, file, 0)
	if errors.Is(err, system.ErrNotFound) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	return v, true, json.Unmarshal(data, &v)
}

func writeJSON(ctx context.Context, files system.Files, file string, v any, owner system.Owner) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := mkdirAll(ctx, files, path.Dir(file), owner); err != nil {
		return err
	}
	return files.WriteFile(ctx, file, data, 0o600, owner)
}

// mkdirAll makes a directory and its missing parents.
func mkdirAll(ctx context.Context, files system.Files, dir string, owner system.Owner) error {
	if dir == "/" || dir == "." {
		return nil
	}
	if info, err := files.Stat(ctx, dir); err == nil {
		if !info.Mode.IsDir() {
			return fmt.Errorf("%s isn't a directory", dir)
		}
		return nil
	}
	if err := mkdirAll(ctx, files, path.Dir(dir), system.Owner{}); err != nil {
		return err
	}
	if err := files.Mkdir(ctx, dir, 0o750, owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

var cyrusOwner = system.Owner{User: render.CyrusUser, Group: "mail"}

func (b *simMailbox) used() int64 {
	var n int64
	for _, f := range b.Folders {
		for _, msg := range f.Messages {
			n += int64(len(msg.Data))
		}
	}
	return (n + 1023) / 1024
}

func (b *simMailbox) add(folder string, msg simMessage) bool {
	f := b.Folders[folder]
	if f == nil {
		f = &simFolder{}
		b.Folders[folder] = f
	}
	key := simMessageID(msg.Data)
	if key != "" && slices.ContainsFunc(f.Messages, func(m simMessage) bool { return simMessageID(m.Data) == key }) {
		return false
	}
	b.NextUID++
	msg.UID = b.NextUID
	f.Messages = append(f.Messages, msg)
	return true
}

func simMessageID(data []byte) string {
	if msg, err := mail.ReadMessage(bytes.NewReader(data)); err == nil {
		if id := strings.Trim(msg.Header.Get("Message-ID"), "<> "); id != "" {
			return strings.ToLower(id)
		}
	}
	sum := sha256.Sum256(data)
	return "sum:" + hex.EncodeToString(sum[:8])
}

// simTool is the mail tool, with mailboxes kept in files.
func simTool(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) < 2 {
		return simFail("the mail tool needs a verb")
	}
	var req mailauth.ToolRequest
	if err := json.Unmarshal(cmd.Stdin, &req); err != nil {
		return simFail("reading the request: %v", err)
	}
	files := m.Backend().Files
	verb := cmd.Args[1]
	needsAddress := !slices.Contains([]string{mailauth.VerbUsage, mailauth.VerbPing, mailauth.VerbListIMAP}, verb)
	if needsAddress && !mailauth.ValidAddress(req.Address) {
		return simFail("%q isn't a mailbox's address", req.Address)
	}
	if st, err := m.Backend().Units.Status(ctx, "cyrus-imapd.service"); err != nil || !st.Active() {
		if verb != mailauth.VerbListIMAP {
			return simFail("connecting to Cyrus IMAP: dial tcp %s: connect: connection refused", mailauth.LocalIMAP)
		}
	}
	load := func(address string) (*simMailbox, bool, error) {
		b, ok, err := readJSON[*simMailbox](ctx, files, simMailboxFile(address))
		if ok && b.Folders == nil {
			b.Folders = map[string]*simFolder{}
		}
		return b, ok, err
	}
	save := func(address string, b *simMailbox) error {
		return writeJSON(ctx, files, simMailboxFile(address), b, cyrusOwner)
	}
	var out mailauth.ToolResponse
	switch verb {
	case mailauth.VerbPing:
		out.Capabilities = []string{"IMAP4rev1", "LITERAL+", "QUOTA", "SPECIAL-USE"}
	case mailauth.VerbEnsureMailbox:
		b, ok, err := load(req.Address)
		if err != nil {
			return system.Output{}, err
		}
		if !ok {
			b = &simMailbox{Folders: map[string]*simFolder{"INBOX": {}}}
			for _, f := range mailauth.DefaultFolders {
				b.Folders[f.Name] = &simFolder{}
			}
			out.Created = true
		}
		b.QuotaKB = req.QuotaKB
		if b.QuotaKB <= 0 {
			b.QuotaKB = mailauth.UnlimitedKB
		}
		if err := save(req.Address, b); err != nil {
			return system.Output{}, err
		}
	case mailauth.VerbDeleteMailbox:
		for _, p := range cyrusPaths(req.Address) {
			if err := files.RemoveAll(ctx, p); err != nil && !errors.Is(err, system.ErrNotFound) {
				return system.Output{}, err
			}
		}
	case mailauth.VerbRenameMailbox:
		if !mailauth.ValidAddress(req.To) {
			return simFail("%q isn't a mailbox's address", req.To)
		}
		b, ok, err := load(req.Address)
		if err != nil || !ok {
			return simFail("renaming %s: Mailbox does not exist", req.Address)
		}
		if err := save(req.To, b); err != nil {
			return system.Output{}, err
		}
		for _, p := range cyrusPaths(req.Address) {
			_ = files.RemoveAll(ctx, p)
		}
	case mailauth.VerbUsage:
		out.Usage = map[string]mailauth.MailboxUsage{}
		for _, a := range req.Addresses {
			if b, ok, err := load(a); err == nil && ok {
				limit := b.QuotaKB
				if limit >= mailauth.UnlimitedKB {
					limit = 0
				}
				out.Usage[a] = mailauth.MailboxUsage{UsedKB: b.used(), LimitKB: limit}
			}
		}
	case mailauth.VerbSieveSync, mailauth.VerbSieveGet, mailauth.VerbSieveList:
		b, ok, err := load(req.Address)
		if err != nil || !ok {
			return simFail("signing in to ManageSieve as %s: Authentication failed", req.Address)
		}
		if b.Scripts == nil {
			b.Scripts = map[string]string{}
		}
		switch verb {
		case mailauth.VerbSieveGet:
			out.Script = b.Scripts[req.ScriptName]
		case mailauth.VerbSieveList:
			for _, name := range sortedNames(b.Scripts) {
				out.Scripts = append(out.Scripts, mailauth.SieveScript{Name: name, Active: name == b.Active})
			}
		default:
			if req.Sieve == nil {
				return simFail("no scripts to keep")
			}
			s := *req.Sieve
			for _, script := range s.Scripts {
				if cur, ok := b.Scripts[script.Name]; ok && strings.TrimRight(cur, "\n") == strings.TrimRight(script.Content, "\n") {
					continue
				}
				out.Changed = true
				b.Scripts[script.Name] = script.Content
			}
			for _, name := range s.Remove {
				if _, ok := b.Scripts[name]; ok {
					out.Changed = true
					delete(b.Scripts, name)
					if b.Active == name {
						b.Active = ""
					}
				}
			}
			if s.Active != "" && b.Active != s.Active {
				out.Changed = true
				b.Active = s.Active
			}
			if out.Changed && !s.DryRun {
				if err := save(req.Address, b); err != nil {
					return system.Output{}, err
				}
			}
		}
	case mailauth.VerbAppend:
		b, ok, err := load(req.Address)
		if err != nil || !ok {
			return simFail("appending to %s: Mailbox does not exist", req.Address)
		}
		for _, msg := range req.Messages {
			if b.add(msg.Folder, simMessage{Flags: msg.Flags, Date: msg.Date, Data: msg.Data}) {
				out.Appended++
			} else {
				out.Skipped++
			}
		}
		if err := save(req.Address, b); err != nil {
			return system.Output{}, err
		}
	case mailauth.VerbListIMAP, mailauth.VerbCopyIMAP:
		if req.Source == nil {
			return simFail("no server to copy from")
		}
		remote, err := simRemote(*req.Source)
		if err != nil {
			return simFail("%v", err)
		}
		if verb == mailauth.VerbListIMAP {
			for _, name := range sortedNames(remote) {
				out.Folders = append(out.Folders, mailauth.FolderCopy{Name: name, Source: name, Messages: len(remote[name])})
			}
			break
		}
		b, ok, err := load(req.Address)
		if err != nil || !ok {
			return simFail("copying into %s: Mailbox does not exist", req.Address)
		}
		for _, name := range sortedNames(remote) {
			if len(req.Folders) > 0 && !slices.Contains(req.Folders, name) {
				continue
			}
			fc := mailauth.FolderCopy{Name: name, Source: name, Messages: len(remote[name])}
			for _, msg := range remote[name] {
				if b.add(name, msg) {
					fc.Copied++
				} else {
					fc.Skipped++
				}
			}
			out.Appended += fc.Copied
			out.Skipped += fc.Skipped
			out.Folders = append(out.Folders, fc)
		}
		if err := save(req.Address, b); err != nil {
			return system.Output{}, err
		}
	case mailauth.VerbExportMaildir:
		b, ok, err := load(req.Address)
		if err != nil || !ok {
			return simFail("exporting %s: Mailbox does not exist", req.Address)
		}
		owner := system.Owner{User: mailauth.ServiceUser, Group: mailauth.ServiceUser}
		for _, name := range sortedNames(b.Folders) {
			base := req.Dir
			if sub := mailauth.MaildirName(name); sub != "" {
				base += "/" + sub
			}
			for _, d := range []string{"cur", "new", "tmp"} {
				if err := mkdirAll(ctx, files, base+"/"+d, owner); err != nil {
					return system.Output{}, err
				}
			}
			fc := mailauth.FolderCopy{Name: name, Messages: len(b.Folders[name].Messages)}
			for _, msg := range b.Folders[name].Messages {
				when, err := time.Parse(mailauth.IMAPDate, msg.Date)
				if err != nil {
					when = time.Unix(0, 0)
				}
				file := fmt.Sprintf("%s/cur/%d.R%d.racksail:2,%s", base, when.Unix(), msg.UID, simFlags(msg.Flags))
				if err := files.WriteFile(ctx, file, msg.Data, 0o640, owner); err != nil {
					return system.Output{}, err
				}
				fc.Copied++
			}
			out.Appended += fc.Copied
			out.Folders = append(out.Folders, fc)
		}
	default:
		return simFail("the mail tool has no verb %q", verb)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return system.Output{}, err
	}
	return system.Output{Stdout: data}, nil
}

// simFlags writes IMAP flags as a Maildir name's info.
func simFlags(flags []string) string {
	var out []byte
	for _, f := range flags {
		switch strings.ToLower(f) {
		case `\draft`:
			out = append(out, 'D')
		case `\flagged`:
			out = append(out, 'F')
		case `\answered`:
			out = append(out, 'R')
		case `\seen`:
			out = append(out, 'S')
		}
	}
	slices.Sort(out)
	return string(out)
}

// simRemote is the mailbox another server would have: a few messages
// that depend on who signs in, so copying them twice copies nothing new.
// The password "wrong" fails, as a wrong password would.
func simRemote(src mailauth.IMAPSource) (map[string][]simMessage, error) {
	if src.Password == "wrong" || src.Password == "" {
		return nil, fmt.Errorf("signing in to %s as %s: [AUTHENTICATIONFAILED] Authentication failed", src.Host, src.Username)
	}
	at := time.Date(2026, 3, 2, 9, 30, 0, 0, time.UTC)
	msg := func(n int, folder, subject string) simMessage {
		data := fmt.Sprintf("From: Old Server <%s>\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <sim-%s-%d@%s>\r\n\r\n%s, copied from %s.\r\n",
			src.Username, src.Username, subject, at.Add(time.Duration(n)*time.Hour).Format(time.RFC1123Z), strings.ToLower(folder), n, src.Host, subject, src.Host)
		return simMessage{Flags: []string{`\Seen`}, Date: at.Add(time.Duration(n) * time.Hour).Format(mailauth.IMAPDate), Data: []byte(data)}
	}
	return map[string][]simMessage{
		"INBOX": {msg(1, "INBOX", "Welcome"), msg(2, "INBOX", "Your invoice"), msg(3, "INBOX", "Meeting notes")},
		"Sent":  {msg(4, "Sent", "Re: Meeting notes")},
	}, nil
}

func simLoadQueue(ctx context.Context, files system.Files) ([]simQueued, error) {
	q, _, err := readJSON[[]simQueued](ctx, files, simQueueFile)
	return q, err
}

func simSaveQueue(ctx context.Context, files system.Files, q []simQueued) error {
	return writeJSON(ctx, files, simQueueFile, q, system.Owner{User: "postfix", Group: "postfix"})
}

// simPostqueue lists the queue as postqueue -j does, or flushes it.
func simPostqueue(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	files := m.Backend().Files
	q, err := simLoadQueue(ctx, files)
	if err != nil {
		return system.Output{}, err
	}
	switch {
	case slices.Contains(cmd.Args, "-j"):
		var b bytes.Buffer
		for _, msg := range q {
			type rcpt struct {
				Address string `json:"address"`
				Reason  string `json:"delay_reason,omitempty"`
			}
			line := struct {
				Queue      string `json:"queue_name"`
				ID         string `json:"queue_id"`
				Arrival    int64  `json:"arrival_time"`
				Size       int    `json:"message_size"`
				Sender     string `json:"sender"`
				Recipients []rcpt `json:"recipients"`
			}{msg.Queue, msg.ID, msg.Arrival, len(msg.Data), msg.Sender, nil}
			for _, r := range msg.Recipients {
				line.Recipients = append(line.Recipients, rcpt(r))
			}
			raw, _ := json.Marshal(line)
			b.Write(raw)
			b.WriteByte('\n')
		}
		return system.Output{Stdout: b.Bytes()}, nil
	case slices.Contains(cmd.Args, "-f"):
		var keep []simQueued
		for _, msg := range q {
			if msg.Queue == "hold" {
				keep = append(keep, msg)
				continue
			}
			// What still can't go out waits for the next try.
			if left := simDeliver(ctx, m, msg); left != nil {
				keep = append(keep, *left)
			}
		}
		return system.Output{}, simSaveQueue(ctx, files, keep)
	}
	return system.Output{ExitCode: 64, Stderr: []byte("postqueue: fatal: usage: postqueue -f | postqueue -i queueid | postqueue -j | postqueue -p | postqueue -s site\n")}, nil
}

// simPostsuper holds, releases, deletes or requeues the messages named
// on its input.
func simPostsuper(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) < 2 {
		return system.Output{ExitCode: 64, Stderr: []byte("postsuper: fatal: usage\n")}, nil
	}
	files := m.Backend().Files
	q, err := simLoadQueue(ctx, files)
	if err != nil {
		return system.Output{}, err
	}
	var ids []string
	sc := bufio.NewScanner(bytes.NewReader(cmd.Stdin))
	for sc.Scan() {
		if id := strings.TrimSpace(sc.Text()); id != "" {
			ids = append(ids, id)
		}
	}
	named := func(id string) bool { return slices.Contains(ids, "ALL") || slices.Contains(ids, id) }
	n := 0
	var keep []simQueued
	for _, msg := range q {
		if !named(msg.ID) {
			keep = append(keep, msg)
			continue
		}
		switch cmd.Args[0] {
		case "-d":
			n++
			m.Log(simPostfixUnit, 6, msg.ID+": removed")
			continue
		case "-h":
			if msg.Queue != "hold" {
				msg.Queue = "hold"
				n++
				m.Log(simPostfixUnit, 6, msg.ID+": placed on hold")
			}
		case "-H":
			if msg.Queue == "hold" {
				n++
				m.Log(simPostfixUnit, 6, msg.ID+": released from hold")
				if left := simDeliver(ctx, m, msg); left != nil {
					keep = append(keep, *left)
				}
				continue
			}
		case "-r":
			n++
			msg.Queue = "active"
		}
		keep = append(keep, msg)
	}
	if err := simSaveQueue(ctx, files, keep); err != nil {
		return system.Output{}, err
	}
	what := map[string]string{"-d": "Deleted", "-h": "Placed on hold", "-H": "Released from hold", "-r": "Requeued"}[cmd.Args[0]]
	if n == 0 {
		return system.Output{}, nil
	}
	return system.Output{Stderr: []byte(fmt.Sprintf("postsuper: %s: %d message%s\n", what, n, map[bool]string{true: "", false: "s"}[n == 1]))}, nil
}

// simPostcat prints a queued message.
func simPostcat(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	q, err := simLoadQueue(ctx, m.Backend().Files)
	if err != nil {
		return system.Output{}, err
	}
	id := cmd.Args[len(cmd.Args)-1]
	for _, msg := range q {
		if msg.ID == id {
			out := append([]byte("*** HEADER EXTRACTED "+id+" ***\n"), msg.Data...)
			out = append(out, []byte("\n*** MESSAGE FILE END "+id+" ***\n")...)
			return system.Output{Stdout: out}, nil
		}
	}
	return system.Output{ExitCode: 1, Stderr: []byte("postcat: fatal: open queue file " + id + ": No such file or directory\n")}, nil
}

var simCounter atomic.Int64

// simQueueID makes a queue ID of Postfix's long kind.
func simQueueID(at time.Time, seed string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d-%s-%d", at.UnixNano(), seed, simCounter.Add(1))))
	const alphabet = "0123456789BCDFGHJKLMNPQRSTVWXYZbcdfghjkmnpqrstvwxyz"
	var b strings.Builder
	for _, c := range sum[:12] {
		b.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	return b.String()
}

// simSendmail takes a message for delivery, as Postfix's sendmail does,
// filters it as Rspamd would and delivers it.
func simSendmail(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	var from string
	var to []string
	for i := 0; i < len(cmd.Args); i++ {
		switch a := cmd.Args[i]; {
		case a == "-f" && i+1 < len(cmd.Args):
			from = cmd.Args[i+1]
			i++
		case a == "--":
			to = append(to, cmd.Args[i+1:]...)
			i = len(cmd.Args)
		case !strings.HasPrefix(a, "-"):
			to = append(to, a)
		}
	}
	if len(to) == 0 {
		return system.Output{ExitCode: 64, Stderr: []byte("sendmail: fatal: no recipients specified\n")}, nil
	}
	now := time.Now().UTC()
	id := simQueueID(now, from+strings.Join(to, ","))
	mid := simMessageID(cmd.Stdin)
	m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: uid=0 from=<%s>", id, from))
	m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: message-id=<%s>", id, mid))
	m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: from=<%s>, size=%d, nrcpt=%d (queue active)", id, from, len(cmd.Stdin), len(to)))
	msg := simQueued{ID: id, Queue: "active", Arrival: now.Unix(), Sender: from, Data: cmd.Stdin}
	for _, r := range to {
		msg.Recipients = append(msg.Recipients, QueuedRecipient{Address: r})
	}
	score, action := 0.4, "no action"
	if bytes.Contains(bytes.ToUpper(cmd.Stdin), []byte("XJS*C4JDBQADN1.NSBN3*2IDNEN*GTUBE-STANDARD-ANTI-UBE-TEST-EMAIL*C.34X")) {
		score, action = 1000, "reject"
	} else if bytes.Contains(cmd.Stdin, []byte("X-Racksail-Test: quarantine")) {
		score, action = 11.2, "quarantine"
	}
	m.Log(simRspamdUnit, 6, fmt.Sprintf("rspamd_task_write_log: id: <%s>, qid: <%s>, ip: 127.0.0.1, from: <%s>, (default: %s (%s): [%.2f/15.00] [%s]), len: %d, time: 12.3ms",
		mid, id, from, map[bool]string{true: "T", false: "F"}[action == "reject"], action, score, simSymbols(action), len(cmd.Stdin)))
	switch action {
	case "reject":
		m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: milter-reject: END-OF-MESSAGE from localhost[127.0.0.1]: 5.7.1 Gtube pattern; from=<%s>", id, from))
		return system.Output{ExitCode: 75, Stderr: []byte("sendmail: fatal: 5.7.1 Gtube pattern\n")}, nil
	case "quarantine":
		m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: milter-hold: END-OF-MESSAGE from localhost[127.0.0.1]: milter triggers HOLD action; from=<%s>", id, from))
		msg.Queue = "hold"
		files := m.Backend().Files
		q, err := simLoadQueue(ctx, files)
		if err != nil {
			return system.Output{}, err
		}
		return system.Output{}, simSaveQueue(ctx, files, append(q, msg))
	}
	if left := simDeliver(ctx, m, msg); left != nil {
		files := m.Backend().Files
		q, err := simLoadQueue(ctx, files)
		if err != nil {
			return system.Output{}, err
		}
		return system.Output{}, simSaveQueue(ctx, files, append(q, *left))
	}
	return system.Output{}, nil
}

func simSymbols(action string) string {
	switch action {
	case "reject":
		return "GTUBE(0.00){},MIME_GOOD(-0.10){text/plain;}"
	case "quarantine":
		return "BAYES_SPAM(5.10){97.20%;},R_SPF_FAIL(1.00){-all;},MIME_GOOD(-0.10){text/plain;}"
	}
	return "MIME_GOOD(-0.10){text/plain;},ARC_NA(0.00){},FROM_EQ_ENVFROM(0.00){}"
}

// simDeliver delivers a message to its recipients: into mailboxes here,
// or to other servers, which accept everything but addresses at
// example.invalid. It returns what is left to retry.
func simDeliver(ctx context.Context, m *sim.Machine, msg simQueued) *simQueued {
	files := m.Backend().Files
	left := msg
	left.Recipients = nil
	left.Queue = "deferred"
	for _, r := range msg.Recipients {
		_, domain, _ := mailauth.SplitAddress(r.Address)
		_, local, _ := readJSON[json.RawMessage](ctx, files, mailauth.DomainFile(mailauth.DataDir, domain))
		switch {
		case local:
			b, ok, _ := readJSON[*simMailbox](ctx, files, simMailboxFile(r.Address))
			if !ok {
				m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: to=<%s>, relay=none, delay=0.02, delays=0.01/0/0/0.01, dsn=5.1.1, status=bounced (host %s said: 550 5.1.1 <%s>: Recipient address rejected: User unknown)",
					msg.ID, r.Address, render.CyrusLMTP, r.Address))
				continue
			}
			if b.Folders == nil {
				b.Folders = map[string]*simFolder{}
			}
			b.add("INBOX", simMessage{Date: time.Now().UTC().Format(mailauth.IMAPDate), Data: msg.Data})
			_ = writeJSON(ctx, files, simMailboxFile(r.Address), b, cyrusOwner)
			m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: to=<%s>, relay=%s[%s], delay=0.08, delays=0.02/0.01/0.01/0.04, dsn=2.1.5, status=sent (250 2.1.5 Ok SESSIONID=<cyrus-sim>)",
				msg.ID, r.Address, render.CyrusLMTP, render.CyrusLMTP))
		case strings.HasSuffix(domain, ".invalid"):
			m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: to=<%s>, relay=none, delay=30, delays=0.01/0/30/0, dsn=4.4.1, status=deferred (connect to mx.%s[192.0.2.25]:25: Connection timed out)",
				msg.ID, r.Address, domain))
			left.Recipients = append(left.Recipients, QueuedRecipient{Address: r.Address, Reason: "connect to mx." + domain + "[192.0.2.25]:25: Connection timed out"})
		default:
			m.Log(simPostfixUnit, 6, fmt.Sprintf("%s: to=<%s>, relay=mx.%s[198.51.100.25]:25, delay=0.6, delays=0.02/0.01/0.2/0.37, dsn=2.0.0, status=sent (250 2.0.0 OK %s)",
				msg.ID, r.Address, domain, strconv.FormatInt(time.Now().Unix(), 10)))
		}
	}
	if len(left.Recipients) > 0 {
		return &left
	}
	m.Log(simPostfixUnit, 6, msg.ID+": removed")
	return nil
}

// simRspamc learns a message as spam or ham.
func simRspamc(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	verb := cmd.Args[len(cmd.Args)-1]
	if verb != "learn_spam" && verb != "learn_ham" {
		return system.Output{ExitCode: 1, Stderr: []byte("rspamc: unknown command " + verb + "\n")}, nil
	}
	m.Log(simRspamdUnit, 6, fmt.Sprintf("rspamd_controller_learn_fin_task: <%s>: learned message as %s", simMessageID(cmd.Stdin), strings.TrimPrefix(verb, "learn_")))
	return system.Output{Stdout: []byte("Results for file: stdin (0.012 seconds)\nsuccess = true;\n")}, nil
}

// simQuotedTime is a worker's time written as a string.
var simQuotedTime = lazyregexp.New(`(?m)^\s*timeout\s*=\s*"`)

// simRspamadm tests Rspamd's configuration, which Rspamd refuses as a
// whole over a worker's time that is a string.
func simRspamadm(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if !slices.Equal(cmd.Args, []string{"configtest"}) {
		return system.Output{ExitCode: 1, Stderr: []byte("rspamadm: unknown command\n")}, nil
	}
	files := m.Backend().Files
	entries, err := files.ReadDir(ctx, render.RspamdLocal)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return system.Output{}, err
	}
	for _, f := range entries {
		if !strings.HasPrefix(path.Base(f.Path), "worker-") {
			continue
		}
		data, err := files.ReadFile(ctx, f.Path, 1<<20)
		if err != nil {
			return system.Output{}, err
		}
		if simQuotedTime.Match(data) {
			return system.Output{ExitCode: 1, Stdout: []byte("syntax BAD\n"), Stderr: []byte("cannot parse " + path.Base(f.Path) + ": timeout isn't a time\n")}, nil
		}
	}
	return system.Output{Stdout: []byte("syntax OK\n")}, nil
}

// simProbe answers as a mail server reached on port 25 would.
func simProbe(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	host := strings.Trim(strings.TrimSuffix(cmd.Args[len(cmd.Args)-1], ":25"), "[]")
	return system.Output{Stdout: []byte("posttls-finger: Connected to " + host + "[198.51.100.25]:25\nposttls-finger: < 220 " + host + " ESMTP\n")}, nil
}

// simSQLite makes webmail's database file.
func simSQLite(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	files := m.Backend().Files
	db := cmd.Args[len(cmd.Args)-1]
	if _, err := files.Stat(ctx, db); errors.Is(err, fs.ErrNotExist) || errors.Is(err, system.ErrNotFound) {
		if err := files.WriteFile(ctx, db, []byte("SQLite format 3\x00"), 0o640, system.Owner{User: cmd.User, Group: cmd.User}); err != nil {
			return system.Output{}, err
		}
	}
	return system.Output{}, nil
}
