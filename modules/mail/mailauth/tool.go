package mailauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The mail tool's verbs: what the mail module's agent operations ask of
// Cyrus IMAP through it.
const (
	VerbEnsureMailbox = "ensure-mailbox"
	VerbDeleteMailbox = "delete-mailbox"
	VerbRenameMailbox = "rename-mailbox"
	VerbUsage         = "usage"
	VerbSieveSync     = "sieve-sync"
	VerbSieveGet      = "sieve-get"
	VerbSieveList     = "sieve-list"
	VerbAppend        = "append"
	VerbCopyIMAP      = "copy-imap"
	VerbListIMAP      = "list-imap"
	VerbExportMaildir = "export-maildir"
	VerbPing          = "ping"
)

// Verbs lists the tool's verbs.
var Verbs = []string{VerbEnsureMailbox, VerbDeleteMailbox, VerbRenameMailbox, VerbUsage, VerbSieveSync,
	VerbSieveGet, VerbSieveList, VerbAppend, VerbCopyIMAP, VerbListIMAP, VerbExportMaildir, VerbPing}

// ToolRequest is what an operation asks the tool, as JSON on its stdin.
type ToolRequest struct {
	Address string `json:"address,omitempty"`
	// To is the new address of a mailbox being renamed.
	To string `json:"to,omitempty"`
	// QuotaKB caps the mailbox; zero means no cap.
	QuotaKB   int64      `json:"quotaKB,omitempty"`
	Addresses []string   `json:"addresses,omitempty"`
	Sieve     *SieveSync `json:"sieve,omitempty"`
	// ScriptName names the script to get.
	ScriptName string          `json:"scriptName,omitempty"`
	Messages   []AppendMessage `json:"messages,omitempty"`
	Source     *IMAPSource     `json:"source,omitempty"`
	// Folders limits a copy to some of the source's folders.
	Folders []string `json:"folders,omitempty"`
	// Dir is the directory a Maildir export writes into.
	Dir string `json:"dir,omitempty"`
	// WaitSeconds is how long to wait for Cyrus while nothing listens where
	// it does; zero means not to.
	WaitSeconds int `json:"waitSeconds,omitempty"`
}

// SieveSync makes a mailbox's scripts what the panel keeps: Scripts put
// where they differ, Active the active one, and Remove gone. DryRun only
// says whether anything would change.
type SieveSync struct {
	Scripts []ScriptRequest `json:"scripts,omitempty"`
	Active  string          `json:"active,omitempty"`
	Remove  []string        `json:"remove,omitempty"`
	DryRun  bool            `json:"dryRun,omitempty"`
}

// ScriptRequest is a Sieve script to keep.
type ScriptRequest struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// AppendMessage is a message to put in a folder.
type AppendMessage struct {
	Folder string   `json:"folder"`
	Flags  []string `json:"flags,omitempty"`
	// Date is the internal date, as IMAPDate writes it.
	Date string `json:"date,omitempty"`
	Data []byte `json:"data"`
}

// IMAPSource is another server's mailbox to copy from.
type IMAPSource struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"`
	Username string `json:"username"`
	Password string `json:"password"`
	// Insecure accepts a certificate nobody signed, as many old servers
	// have.
	Insecure bool `json:"insecure,omitempty"`
	// Private lets the server be on a private network, as the server's
	// admins allow.
	Private bool `json:"private,omitempty"`
}

// ToolResponse is what the tool answers, as JSON on its stdout.
type ToolResponse struct {
	Created bool `json:"created,omitempty"`
	// Changed says a sync changed something, or would in a dry run.
	Changed      bool                    `json:"changed,omitempty"`
	Usage        map[string]MailboxUsage `json:"usage,omitempty"`
	Scripts      []SieveScript           `json:"scripts,omitempty"`
	Script       string                  `json:"script,omitempty"`
	Appended     int                     `json:"appended,omitempty"`
	Skipped      int                     `json:"skipped,omitempty"`
	Folders      []FolderCopy            `json:"folders,omitempty"`
	Capabilities []string                `json:"capabilities,omitempty"`
}

// MailboxUsage is how much of its quota a mailbox uses.
type MailboxUsage struct {
	UsedKB  int64 `json:"usedKB"`
	LimitKB int64 `json:"limitKB,omitempty"`
}

// FolderCopy is what copying one folder did.
type FolderCopy struct {
	Name     string `json:"name"`
	Source   string `json:"source,omitempty"`
	Messages int    `json:"messages"`
	Copied   int    `json:"copied,omitempty"`
	Skipped  int    `json:"skipped,omitempty"`
	Error    string `json:"error,omitempty"`
}

// UnlimitedKB is the quota a mailbox without a cap gets, so Cyrus still
// counts what it uses.
const UnlimitedKB = 1<<31 - 1

// DefaultFolders are the folders every mailbox gets, with their special
// uses.
var DefaultFolders = []struct{ Name, Use string }{
	{"Drafts", `\Drafts`}, {"Sent", `\Sent`}, {"Junk", `\Junk`}, {"Trash", `\Trash`}, {"Archive", `\Archive`},
}

// CyrusName is how Cyrus names a mailbox's folder for its administrator:
// user/jo@example.com for the inbox, user/jo/Sent@example.com for another.
func CyrusName(address, folder string) string {
	local, domain, _ := SplitAddress(address)
	if folder == "" || strings.EqualFold(folder, "INBOX") {
		return "user/" + local + "@" + domain
	}
	return "user/" + local + "/" + folder + "@" + domain
}

// Tool runs the verbs against Cyrus on this server.
type Tool struct {
	// IMAP and Sieve are where Cyrus listens on loopback; LocalIMAP and
	// LocalSieve when empty.
	IMAP, Sieve string
	// Password is the administrator's; read from AdminSecretFile when
	// empty.
	Password string
	// Source finds the address a server mail is copied from is reached
	// at, checked; SourceAddress against the server's own addresses when
	// nil.
	Source func(ctx context.Context, host string, private bool) (netip.Addr, error)

	// wait is how long to wait for Cyrus, as the request says.
	wait time.Duration
}

func (t *Tool) source(ctx context.Context, host string, private bool) (netip.Addr, error) {
	if t.Source != nil {
		return t.Source(ctx, host, private)
	}
	own, err := OwnAddresses()
	if err != nil {
		return netip.Addr{}, err
	}
	return SourceAddress(ctx, host, private, own, nil)
}

func (t *Tool) password() (string, error) {
	if t.Password != "" {
		return t.Password, nil
	}
	data, err := os.ReadFile(AdminSecretFile)
	if err != nil {
		return "", fmt.Errorf("reading the administrator's password: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// reach connects to one of Cyrus's services with dial, which is tried again
// for as long as wait says while nothing listens there.
func reach[Client any](ctx context.Context, wait time.Duration, dial func() (Client, error)) (Client, error) {
	until := time.Now().Add(wait)
	for {
		c, err := dial()
		if !errors.Is(err, syscall.ECONNREFUSED) || time.Now().After(until) {
			return c, err
		}
		select {
		case <-ctx.Done():
			return c, err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// imap signs in to Cyrus as the administrator, acting as authzid when set.
func (t *Tool) imap(ctx context.Context, authzid string) (*IMAPClient, error) {
	addr := t.IMAP
	if addr == "" {
		addr = LocalIMAP
	}
	pw, err := t.password()
	if err != nil {
		return nil, err
	}
	c, err := reach(ctx, t.wait, func() (*IMAPClient, error) { return DialIMAP(ctx, addr, SecurityNone, "", true) })
	if err != nil {
		return nil, fmt.Errorf("connecting to Cyrus IMAP: %w", err)
	}
	if err := c.Login(authzid, AdminUser, pw); err != nil {
		c.Close()
		return nil, fmt.Errorf("signing in to Cyrus IMAP: %w", err)
	}
	return c, nil
}

func (t *Tool) sieve(ctx context.Context, address string) (*SieveClient, error) {
	addr := t.Sieve
	if addr == "" {
		addr = LocalSieve
	}
	pw, err := t.password()
	if err != nil {
		return nil, err
	}
	c, err := reach(ctx, t.wait, func() (*SieveClient, error) { return DialSieve(ctx, addr) })
	if err != nil {
		return nil, fmt.Errorf("connecting to ManageSieve: %w", err)
	}
	if err := c.Login(address, AdminUser, pw); err != nil {
		c.Close()
		return nil, fmt.Errorf("signing in to ManageSieve: %w", err)
	}
	return c, nil
}

// Run carries out a verb.
func (t *Tool) Run(ctx context.Context, verb string, req ToolRequest) (ToolResponse, error) {
	needsAddress := !slices.Contains([]string{VerbUsage, VerbPing, VerbListIMAP}, verb)
	if needsAddress && !ValidAddress(req.Address) {
		return ToolResponse{}, fmt.Errorf("%q isn't a mailbox's address", req.Address)
	}
	if req.WaitSeconds > 0 {
		waiting := *t
		waiting.wait = time.Duration(req.WaitSeconds) * time.Second
		t = &waiting
	}
	switch verb {
	case VerbEnsureMailbox:
		return t.ensureMailbox(ctx, req)
	case VerbDeleteMailbox:
		return t.deleteMailbox(ctx, req)
	case VerbRenameMailbox:
		return t.renameMailbox(ctx, req)
	case VerbUsage:
		return t.usage(ctx, req)
	case VerbSieveSync, VerbSieveGet, VerbSieveList:
		return t.sieveVerb(ctx, verb, req)
	case VerbAppend:
		return t.appendMessages(ctx, req)
	case VerbCopyIMAP:
		return t.copyIMAP(ctx, req)
	case VerbListIMAP:
		return t.listIMAP(ctx, req)
	case VerbExportMaildir:
		return t.exportMaildir(ctx, req)
	case VerbPing:
		c, err := t.imap(ctx, "")
		if err != nil {
			return ToolResponse{}, err
		}
		defer c.Close()
		var caps []string
		for k := range c.caps {
			caps = append(caps, k)
		}
		slices.Sort(caps)
		return ToolResponse{Capabilities: caps}, nil
	}
	return ToolResponse{}, fmt.Errorf("the mail tool has no verb %q", verb)
}

// exists reports whether an error says something is there already, or
// isn't there, as Cyrus's response codes say.
func hasCode(err error, codes ...string) bool {
	var ie *IMAPError
	if !errors.As(err, &ie) {
		return false
	}
	text := strings.ToUpper(ie.Text)
	for _, c := range codes {
		if strings.Contains(text, c) {
			return true
		}
	}
	return false
}

func (t *Tool) ensureMailbox(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	var out ToolResponse
	admin, err := t.imap(ctx, "")
	if err != nil {
		return out, err
	}
	defer admin.Close()
	inbox := CyrusName(req.Address, "")
	if _, err := admin.Do("CREATE", Quote(inbox)); err == nil {
		out.Created = true
	} else if !hasCode(err, "ALREADYEXISTS", "MAILBOX ALREADY EXISTS") {
		return out, fmt.Errorf("making %s: %w", req.Address, err)
	}
	quota := req.QuotaKB
	if quota <= 0 {
		quota = UnlimitedKB
	}
	if _, err := admin.Do("SETQUOTA", Quote(inbox), "(STORAGE "+strconv.FormatInt(quota, 10)+")"); err != nil {
		return out, fmt.Errorf("setting the quota of %s: %w", req.Address, err)
	}
	user, err := t.imap(ctx, req.Address)
	if err != nil {
		return out, err
	}
	defer user.Close()
	have, err := user.List()
	if err != nil {
		return out, err
	}
	for _, f := range DefaultFolders {
		if slices.ContainsFunc(have, func(h Folder) bool { return strings.EqualFold(h.Name, f.Name) }) {
			continue
		}
		var err error
		if user.Has("CREATE-SPECIAL-USE") {
			_, err = user.Do("CREATE", Quote(f.Name), "(USE ("+f.Use+"))")
		} else {
			_, err = user.Do("CREATE", Quote(f.Name))
		}
		if err != nil && !hasCode(err, "ALREADYEXISTS") {
			return out, fmt.Errorf("making the folder %s of %s: %w", f.Name, req.Address, err)
		}
		_, _ = user.Do("SUBSCRIBE", Quote(f.Name))
	}
	return out, nil
}

func (t *Tool) deleteMailbox(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	admin, err := t.imap(ctx, "")
	if err != nil {
		return ToolResponse{}, err
	}
	defer admin.Close()
	if _, err := admin.Do("DELETE", Quote(CyrusName(req.Address, ""))); err != nil && !hasCode(err, "NONEXISTENT", "MAILBOX DOES NOT EXIST") {
		return ToolResponse{}, fmt.Errorf("removing %s: %w", req.Address, err)
	}
	return ToolResponse{}, nil
}

func (t *Tool) renameMailbox(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	if !ValidAddress(req.To) {
		return ToolResponse{}, fmt.Errorf("%q isn't a mailbox's address", req.To)
	}
	admin, err := t.imap(ctx, "")
	if err != nil {
		return ToolResponse{}, err
	}
	defer admin.Close()
	if _, err := admin.Do("RENAME", Quote(CyrusName(req.Address, "")), Quote(CyrusName(req.To, ""))); err != nil {
		return ToolResponse{}, fmt.Errorf("renaming %s to %s: %w", req.Address, req.To, err)
	}
	return ToolResponse{}, nil
}

func (t *Tool) usage(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	out := ToolResponse{Usage: map[string]MailboxUsage{}}
	admin, err := t.imap(ctx, "")
	if err != nil {
		return out, err
	}
	defer admin.Close()
	for _, addr := range req.Addresses {
		if !ValidAddress(addr) {
			continue
		}
		lines, err := admin.Do("GETQUOTAROOT", Quote(CyrusName(addr, "")))
		if err != nil {
			continue
		}
		for _, l := range lines {
			if len(l) < 4 || !strings.EqualFold(atom(l[1]), "QUOTA") {
				continue
			}
			res, _ := l[3].([]any)
			for i := 0; i+2 < len(res); i += 3 {
				if strings.EqualFold(atom(res[i]), "STORAGE") {
					used, _ := strconv.ParseInt(atom(res[i+1]), 10, 64)
					limit, _ := strconv.ParseInt(atom(res[i+2]), 10, 64)
					if limit >= UnlimitedKB {
						limit = 0
					}
					out.Usage[addr] = MailboxUsage{UsedKB: used, LimitKB: limit}
				}
			}
		}
	}
	return out, nil
}

func (t *Tool) sieveVerb(ctx context.Context, verb string, req ToolRequest) (ToolResponse, error) {
	var out ToolResponse
	c, err := t.sieve(ctx, req.Address)
	if err != nil {
		return out, err
	}
	defer c.Close()
	switch verb {
	case VerbSieveSync:
		if req.Sieve == nil {
			return out, errors.New("no scripts to keep")
		}
		out.Changed, err = syncSieve(c, *req.Sieve)
	case VerbSieveGet:
		s, err := c.Get(req.ScriptName)
		if err != nil {
			var se *SieveError
			if errors.As(err, &se) {
				return out, nil
			}
			return out, err
		}
		out.Script = s
	case VerbSieveList:
		out.Scripts, err = c.List()
	}
	return out, err
}

// syncSieve makes a mailbox's scripts what s says, reporting whether
// anything changed; a dry run changes nothing.
func syncSieve(c *SieveClient, s SieveSync) (bool, error) {
	have, err := c.List()
	if err != nil {
		return false, err
	}
	changed := false
	active := ""
	for _, h := range have {
		if h.Active {
			active = h.Name
		}
	}
	for _, script := range s.Scripts {
		current := ""
		if slices.ContainsFunc(have, func(h SieveScript) bool { return h.Name == script.Name }) {
			if current, err = c.Get(script.Name); err != nil {
				return false, err
			}
		}
		if normalizeScript(current) == normalizeScript(script.Content) && current != "" {
			continue
		}
		changed = true
		if !s.DryRun {
			if err := c.Put(script.Name, script.Content); err != nil {
				return false, err
			}
		}
	}
	for _, name := range s.Remove {
		if !slices.ContainsFunc(have, func(h SieveScript) bool { return h.Name == name }) {
			continue
		}
		changed = true
		if s.DryRun {
			continue
		}
		if name == active {
			if err := c.Activate(""); err != nil {
				return false, err
			}
			active = ""
		}
		if err := c.Delete(name); err != nil {
			return false, err
		}
	}
	if s.Active != "" && active != s.Active {
		changed = true
		if !s.DryRun {
			if err := c.Activate(s.Active); err != nil {
				return false, err
			}
		}
	}
	return changed, nil
}

// normalizeScript ignores the line endings a server may change.
func normalizeScript(s string) string {
	return strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

// messageKey identifies a message for not copying it twice: its
// Message-ID, or its size and the hash of its start without one.
func messageKey(id string, size int, data []byte) string {
	if id = strings.Trim(strings.TrimSpace(id), "<>"); id != "" {
		return "id:" + strings.ToLower(id)
	}
	if data == nil {
		return ""
	}
	sum := sha256.Sum256(data[:min(len(data), 64<<10)])
	return "size:" + strconv.Itoa(size) + ":" + hex.EncodeToString(sum[:8])
}

// existing reads the keys of a folder's messages, making the folder when
// it isn't there.
func existing(c *IMAPClient, folder string, folders map[string]bool) (map[string]bool, error) {
	if !folders[strings.ToUpper(folder)] && !strings.EqualFold(folder, "INBOX") {
		if _, err := c.Do("CREATE", Quote(folder)); err != nil && !hasCode(err, "ALREADYEXISTS") {
			return nil, err
		}
		_, _ = c.Do("SUBSCRIBE", Quote(folder))
		folders[strings.ToUpper(folder)] = true
	}
	n, err := c.Select(folder, true)
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	if n == 0 {
		return keys, nil
	}
	msgs, err := c.UIDFetch("1:*", "(UID RFC822.SIZE BODY.PEEK[HEADER.FIELDS (MESSAGE-ID)])")
	if err != nil {
		return nil, err
	}
	for _, m := range msgs {
		if k := messageKey(m.MessageID, m.Size, nil); k != "" {
			keys[k] = true
		}
	}
	return keys, nil
}

func (t *Tool) appendMessages(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	var out ToolResponse
	c, err := t.imap(ctx, req.Address)
	if err != nil {
		return out, err
	}
	defer c.Close()
	have, err := c.List()
	if err != nil {
		return out, err
	}
	folders := map[string]bool{}
	for _, f := range have {
		folders[strings.ToUpper(f.Name)] = true
	}
	known := map[string]map[string]bool{}
	for _, m := range req.Messages {
		folder := m.Folder
		if folder == "" {
			folder = "INBOX"
		}
		keys, ok := known[folder]
		if !ok {
			if keys, err = existing(c, folder, folders); err != nil {
				return out, fmt.Errorf("opening %s: %w", folder, err)
			}
			known[folder] = keys
		}
		key := messageKey(headerOf(m.Data, "Message-ID"), len(m.Data), m.Data)
		if key != "" && keys[key] {
			out.Skipped++
			continue
		}
		if err := c.Append(folder, m.Flags, m.Date, m.Data); err != nil {
			return out, fmt.Errorf("adding a message to %s: %w", folder, err)
		}
		if key != "" {
			keys[key] = true
		}
		out.Appended++
	}
	return out, nil
}

// headerOf finds a header of a message.
func headerOf(msg []byte, name string) string {
	head := string(msg[:min(len(msg), 64<<10)])
	if end := strings.Index(head, "\r\n\r\n"); end >= 0 {
		head = head[:end]
	} else if end := strings.Index(head, "\n\n"); end >= 0 {
		head = head[:end]
	}
	return headerValue(head, name)
}

// remoteFolder turns a folder of another server into this server's name:
// / between levels, and the inbox's subfolders at the top, as Cyrus keeps
// them.
func remoteFolder(name, delim string) string {
	if strings.EqualFold(name, "INBOX") {
		return "INBOX"
	}
	if delim != "" && delim != "/" {
		if prefix := "INBOX" + delim; len(name) > len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			name = name[len(prefix):]
		}
		name = strings.ReplaceAll(name, delim, "/")
	}
	return name
}

func (t *Tool) remote(ctx context.Context, src *IMAPSource) (*IMAPClient, error) {
	if src == nil || src.Host == "" || src.Port <= 0 || src.Port > 65535 {
		return nil, errors.New("no server to copy from")
	}
	security := src.Security
	if security == "" {
		security = SecurityTLS
	}
	addr, err := t.source(ctx, src.Host, src.Private)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", src.Host, err)
	}
	c, err := DialIMAP(ctx, net.JoinHostPort(addr.String(), strconv.Itoa(src.Port)), security, src.Host, src.Insecure)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", src.Host, err)
	}
	if err := c.Login("", src.Username, src.Password); err != nil {
		c.Close()
		return nil, fmt.Errorf("signing in to %s as %s: %w", src.Host, src.Username, err)
	}
	return c, nil
}

func (t *Tool) listIMAP(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	var out ToolResponse
	src, err := t.remote(ctx, req.Source)
	if err != nil {
		return out, err
	}
	defer src.Close()
	folders, err := src.List()
	if err != nil {
		return out, err
	}
	for _, f := range folders {
		if slices.ContainsFunc(f.Flags, func(fl string) bool { return strings.EqualFold(fl, `\Noselect`) }) {
			continue
		}
		n := 0
		if lines, err := src.Do("STATUS", Quote(f.Name), "(MESSAGES)"); err == nil {
			for _, l := range lines {
				if len(l) >= 4 && strings.EqualFold(atom(l[1]), "STATUS") {
					if items, ok := l[3].([]any); ok && len(items) >= 2 {
						n, _ = strconv.Atoi(atom(items[1]))
					}
				}
			}
		}
		out.Folders = append(out.Folders, FolderCopy{Name: remoteFolder(f.Name, f.Delimiter), Source: f.Name, Messages: n})
	}
	return out, nil
}

func (t *Tool) copyIMAP(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	var out ToolResponse
	src, err := t.remote(ctx, req.Source)
	if err != nil {
		return out, err
	}
	defer src.Close()
	dst, err := t.imap(ctx, req.Address)
	if err != nil {
		return out, err
	}
	defer dst.Close()
	remoteFolders, err := src.List()
	if err != nil {
		return out, err
	}
	have, err := dst.List()
	if err != nil {
		return out, err
	}
	folders := map[string]bool{}
	for _, f := range have {
		folders[strings.ToUpper(f.Name)] = true
	}
	for _, f := range remoteFolders {
		if slices.ContainsFunc(f.Flags, func(fl string) bool { return strings.EqualFold(fl, `\Noselect`) }) {
			continue
		}
		local := remoteFolder(f.Name, f.Delimiter)
		if len(req.Folders) > 0 && !slices.Contains(req.Folders, local) && !slices.Contains(req.Folders, f.Name) {
			continue
		}
		fc := FolderCopy{Name: local, Source: f.Name}
		if err := copyFolder(src, dst, f.Name, local, folders, &fc); err != nil {
			fc.Error = clip(err.Error())
		}
		out.Copied(fc)
		out.Folders = append(out.Folders, fc)
	}
	return out, nil
}

// Copied adds what a folder's copy did to the totals.
func (r *ToolResponse) Copied(fc FolderCopy) {
	r.Appended += fc.Copied
	r.Skipped += fc.Skipped
}

// copyFolder copies what a folder of the source has that the local one
// doesn't, twenty messages at a time.
func copyFolder(src, dst *IMAPClient, remote, local string, folders map[string]bool, fc *FolderCopy) error {
	n, err := src.Select(remote, true)
	if err != nil {
		return err
	}
	fc.Messages = n
	keys, err := existing(dst, local, folders)
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	msgs, err := src.UIDFetch("1:*", "(UID FLAGS INTERNALDATE RFC822.SIZE BODY.PEEK[HEADER.FIELDS (MESSAGE-ID)])")
	if err != nil {
		return err
	}
	var todo []FetchedMessage
	for _, m := range msgs {
		if k := messageKey(m.MessageID, m.Size, nil); k != "" && keys[k] {
			fc.Skipped++
			continue
		}
		todo = append(todo, m)
	}
	for start := 0; start < len(todo); start += 20 {
		batch := todo[start:min(start+20, len(todo))]
		uids := make([]string, len(batch))
		for i, m := range batch {
			uids[i] = strconv.Itoa(m.UID)
		}
		bodies, err := src.UIDFetch(strings.Join(uids, ","), "(UID BODY.PEEK[])")
		if err != nil {
			return err
		}
		byUID := map[int][]byte{}
		for _, b := range bodies {
			byUID[b.UID] = b.Body
		}
		for _, m := range batch {
			body, ok := byUID[m.UID]
			if !ok {
				continue
			}
			key := messageKey(m.MessageID, len(body), body)
			if key != "" && keys[key] {
				fc.Skipped++
				continue
			}
			if err := dst.Append(local, m.Flags, m.Date, body); err != nil {
				return err
			}
			keys[key] = true
			fc.Copied++
		}
	}
	return nil
}
