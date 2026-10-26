package mailauth

import (
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Maildir and Maildir++, as Dovecot, Courier and most control panels keep
// mail: a folder is a directory with cur, new and tmp, the inbox at the top
// and every other folder beside them as .Name, with dots between levels.
// A message's file name says when it arrived and, after ":2,", its flags.

// IMAPDate is how IMAP writes a message's internal date.
const IMAPDate = "02-Jan-2006 15:04:05 -0700"

// MaildirFolder returns the IMAP folder a Maildir++ directory holds, with
// / between levels, relative to the Maildir's top: "" is the inbox. ok is
// false for directories that aren't folders.
func MaildirFolder(rel string) (string, bool) {
	rel = strings.Trim(path.Clean("/"+rel), "/")
	if rel == "" {
		return "INBOX", true
	}
	if strings.Contains(rel, "/") || !strings.HasPrefix(rel, ".") || rel == "." || rel == ".." {
		return "", false
	}
	name := strings.TrimPrefix(rel, ".")
	// Some servers keep folders under the inbox: .INBOX.Sent.
	if strings.HasPrefix(strings.ToUpper(name), "INBOX.") {
		name = name[len("INBOX."):]
	}
	parts := strings.Split(name, ".")
	if slices.Contains(parts, "") {
		return "", false
	}
	return strings.Join(parts, "/"), true
}

// MaildirFlags returns the IMAP flags of a message by its file name, and
// whether it was deleted, which an import leaves out.
func MaildirFlags(name string) (flags []string, deleted bool) {
	_, info, ok := strings.Cut(name, ":2,")
	if !ok {
		return nil, false
	}
	for _, c := range info {
		switch c {
		case 'D':
			flags = append(flags, `\Draft`)
		case 'F':
			flags = append(flags, `\Flagged`)
		case 'P':
			flags = append(flags, "$Forwarded")
		case 'R':
			flags = append(flags, `\Answered`)
		case 'S':
			flags = append(flags, `\Seen`)
		case 'T':
			deleted = true
		}
	}
	return flags, deleted
}

// MaildirDate returns when a message arrived: the time its file name
// starts with, or modified when the name doesn't say.
func MaildirDate(name string, modified time.Time) time.Time {
	head, _, _ := strings.Cut(name, ".")
	if secs, err := strconv.ParseInt(head, 10, 64); err == nil && secs > 0 && secs < 1<<40 {
		return time.Unix(secs, 0).UTC()
	}
	return modified.UTC()
}
