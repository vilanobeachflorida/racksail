package mailauth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Exporting a mailbox writes it as a Maildir++, the format every importer
// reads: the inbox at the top, other folders beside it as .Name with dots
// between levels, each message a file whose name carries its date and
// flags. Backups and the portable account archive keep mailboxes so.

// MaildirName names a folder's directory in a Maildir++.
func MaildirName(folder string) string {
	if strings.EqualFold(folder, "INBOX") {
		return ""
	}
	return "." + strings.ReplaceAll(folder, "/", ".")
}

// maildirFlags writes IMAP flags as a Maildir file name's info.
func maildirFlags(flags []string) string {
	var out []byte
	for _, f := range flags {
		switch strings.ToLower(f) {
		case `\draft`:
			out = append(out, 'D')
		case `\flagged`:
			out = append(out, 'F')
		case "$forwarded":
			out = append(out, 'P')
		case `\answered`:
			out = append(out, 'R')
		case `\seen`:
			out = append(out, 'S')
		case `\deleted`:
			out = append(out, 'T')
		}
	}
	slices.Sort(out)
	return string(slices.Compact(out))
}

func (t *Tool) exportMaildir(ctx context.Context, req ToolRequest) (ToolResponse, error) {
	var out ToolResponse
	if !filepath.IsAbs(req.Dir) || filepath.Clean(req.Dir) != req.Dir {
		return out, errors.New("export into an absolute, clean directory")
	}
	if info, err := os.Lstat(req.Dir); err != nil || !info.IsDir() {
		return out, fmt.Errorf("the directory to export into isn't there: %w", err)
	}
	c, err := t.imap(ctx, req.Address)
	if err != nil {
		return out, err
	}
	defer c.Close()
	folders, err := c.List()
	if err != nil {
		return out, err
	}
	for _, f := range folders {
		if slices.ContainsFunc(f.Flags, func(fl string) bool { return strings.EqualFold(fl, `\Noselect`) }) {
			continue
		}
		fc := FolderCopy{Name: f.Name}
		if err := exportFolder(c, req.Dir, f.Name, &fc); err != nil {
			return out, fmt.Errorf("exporting %s: %w", f.Name, err)
		}
		out.Appended += fc.Copied
		out.Folders = append(out.Folders, fc)
	}
	return out, nil
}

// exportFolder writes one folder's messages, twenty at a time.
func exportFolder(c *IMAPClient, dir, folder string, fc *FolderCopy) error {
	base := filepath.Join(dir, MaildirName(folder))
	for _, sub := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(base, sub), 0o750); err != nil {
			return err
		}
	}
	n, err := c.Select(folder, true)
	if err != nil {
		return err
	}
	fc.Messages = n
	if n == 0 {
		return nil
	}
	list, err := c.UIDFetch("1:*", "(UID FLAGS INTERNALDATE)")
	if err != nil {
		return err
	}
	for start := 0; start < len(list); start += 20 {
		batch := list[start:min(start+20, len(list))]
		uids := make([]string, len(batch))
		meta := map[int]FetchedMessage{}
		for i, m := range batch {
			uids[i] = strconv.Itoa(m.UID)
			meta[m.UID] = m
		}
		bodies, err := c.UIDFetch(strings.Join(uids, ","), "(UID BODY.PEEK[])")
		if err != nil {
			return err
		}
		for _, b := range bodies {
			m := meta[b.UID]
			when := time.Now()
			if d, err := time.Parse(IMAPDate, m.Date); err == nil {
				when = d
			}
			name := fmt.Sprintf("%d.R%d.racksail:2,%s", when.Unix(), b.UID, maildirFlags(m.Flags))
			tmp := filepath.Join(base, "tmp", name)
			if err := os.WriteFile(tmp, b.Body, 0o640); err != nil {
				return err
			}
			if err := os.Rename(tmp, filepath.Join(base, "cur", name)); err != nil {
				return err
			}
			_ = os.Chtimes(filepath.Join(base, "cur", name), when, when)
			fc.Copied++
		}
	}
	return nil
}
