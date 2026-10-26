package render

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A mailbox's Sieve script, kept through ManageSieve as racksail, the
// active one: senders the mailbox and its domain block are dropped, spam
// over the mailbox's score goes to Junk unless the sender is allowed, the
// automatic reply answers, the filters set in the panel sort, and the
// rules the owner keeps in webmail, as the script roundcube, run last.

// Script names on the server.
const (
	SieveMain    = "racksail"
	SieveWebmail = "roundcube"
)

// SieveFilterScript names the script of a filter written as Sieve.
func SieveFilterScript(id string) string { return "racksail-" + id }

// SieveRule is a rule of a filter.
type SieveRule struct {
	Field, Header, Match, Value, Action, Target string
	Stop                                        bool
}

// SieveFilter is a filter of the mailbox, in the order they run.
type SieveFilter struct {
	ID    string
	Name  string
	Rules []SieveRule
	// Script is a filter written as Sieve, kept as a script of its own and
	// included where the filter runs.
	Script string
}

// Vacation is the mailbox's automatic reply.
type Vacation struct {
	Subject, Body string
	Starts, Ends  time.Time
	Days          int
	// Addresses are the mailbox's own, which the reply answers mail to.
	Addresses []string
}

// SieveInput is what a mailbox's script depends on.
type SieveInput struct {
	Address string
	// Spam sorts mail with at least JunkStars stars in X-Spam-Level into
	// Junk.
	Spam      bool
	JunkStars int
	Allow     []string
	Block     []string
	Filters   []SieveFilter
	Vacation  *Vacation
}

// sieveQuote writes a Sieve string.
func sieveQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", " ").Replace(s) + `"`
}

func sieveList(list []string) string {
	q := make([]string, len(list))
	for i, s := range list {
		q[i] = sieveQuote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// sieveText writes a multi-line string, dot-stuffed.
func sieveText(s string) string {
	var b strings.Builder
	b.WriteString("text:\n")
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, ".") {
			line = "." + line
		}
		b.WriteString(line + "\n")
	}
	b.WriteString(".\n")
	return b.String()
}

// splitSenders separates addresses from @domains.
func splitSenders(list []string) (addrs, domains []string) {
	for _, s := range list {
		if d, ok := strings.CutPrefix(s, "@"); ok {
			domains = append(domains, d)
		} else {
			addrs = append(addrs, s)
		}
	}
	return addrs, domains
}

func senderTest(list []string) string {
	addrs, domains := splitSenders(list)
	var tests []string
	if len(addrs) > 0 {
		tests = append(tests, `address :is "from" `+sieveList(addrs))
	}
	if len(domains) > 0 {
		tests = append(tests, `address :domain :is "from" `+sieveList(domains))
	}
	if len(tests) == 1 {
		return tests[0]
	}
	return "anyof(" + strings.Join(tests, ", ") + ")"
}

func ruleTest(r SieveRule) string {
	match := map[string]string{"contains": ":contains", "is": ":is", "matches": ":matches"}[r.Match]
	if match == "" {
		match = ":contains"
	}
	switch r.Field {
	case "from":
		return "address " + match + ` "from" ` + sieveQuote(r.Value)
	case "to":
		return "address " + match + ` ["to", "cc"] ` + sieveQuote(r.Value)
	case "subject":
		return "header " + match + ` "subject" ` + sieveQuote(r.Value)
	case "header":
		return "header " + match + " " + sieveQuote(r.Header) + " " + sieveQuote(r.Value)
	case "size":
		dir := ":over"
		if r.Match == "under" {
			dir = ":under"
		}
		// A size that isn't a number would break the whole script, so
		// it matches nothing instead.
		n, err := strconv.ParseUint(strings.TrimSpace(r.Value), 10, 32)
		if err != nil {
			return "false"
		}
		return fmt.Sprintf("size %s %dK", dir, n)
	}
	return "true"
}

func ruleAction(r SieveRule) string {
	var a string
	switch r.Action {
	case "move":
		a = "fileinto :create " + sieveQuote(r.Target) + ";"
	case "copy":
		a = "fileinto :copy :create " + sieveQuote(r.Target) + ";"
	case "redirect":
		a = "redirect " + sieveQuote(r.Target) + ";"
	case "discard":
		a = "discard;"
	case "flag":
		a = `addflag "\\Flagged";`
	case "read":
		a = `addflag "\\Seen";`
	case "reject":
		// Refused in LMTP, so Postfix bounces it as for any address: a
		// rejection of Cyrus's own would come from the server's postmaster.
		a = "ereject " + sieveQuote(r.Target) + ";"
	}
	if r.Stop {
		a += " stop;"
	}
	return a
}

// SieveScript renders the mailbox's active script.
func SieveScript(in SieveInput) string {
	var b strings.Builder
	b.WriteString(header("#"))
	b.WriteString(`require ["fileinto", "mailbox", "imap4flags", "envelope", "variables", "relational", "date", "vacation", "include", "ereject", "copy"];` + "\n\n")
	if len(in.Block) > 0 {
		b.WriteString("# Senders the mailbox or its domain block: their mail is dropped unseen.\n")
		fmt.Fprintf(&b, "if %s {\n  discard;\n  stop;\n}\n\n", senderTest(in.Block))
	}
	if len(in.Allow) > 0 {
		b.WriteString("# Senders the mailbox or its domain allow are never spam.\n")
		fmt.Fprintf(&b, "if %s {\n  set \"allowed\" \"yes\";\n}\n\n", senderTest(in.Allow))
	}
	if in.Spam && in.JunkStars > 0 {
		b.WriteString("# Spam goes to Junk.\n")
		fmt.Fprintf(&b, "if allof(not string :is \"${allowed}\" \"yes\", header :contains \"X-Spam-Level\" %s) {\n  fileinto :create \"Junk\";\n  stop;\n}\n\n",
			sieveQuote(strings.Repeat("*", in.JunkStars)))
	}
	if v := in.Vacation; v != nil {
		b.WriteString("# The automatic reply.\n")
		var tests []string
		if !v.Starts.IsZero() {
			tests = append(tests, `currentdate :value "ge" "iso8601" `+sieveQuote(v.Starts.UTC().Format(time.RFC3339)))
		}
		if !v.Ends.IsZero() {
			tests = append(tests, `currentdate :value "lt" "iso8601" `+sieveQuote(v.Ends.UTC().Format(time.RFC3339)))
		}
		days := max(v.Days, 1)
		// The text ends with a line of its own dot, and the command after it.
		reply := fmt.Sprintf("vacation :days %d :subject %s :addresses %s %s;\n", days, sieveQuote(v.Subject), sieveList(v.Addresses), sieveText(v.Body))
		if len(tests) > 0 {
			fmt.Fprintf(&b, "if allof(%s) {\n  %s}\n\n", strings.Join(tests, ", "), reply)
		} else {
			b.WriteString(reply + "\n")
		}
	}
	for _, f := range in.Filters {
		fmt.Fprintf(&b, "# Filter: %s\n", oneLine(f.Name))
		if strings.TrimSpace(f.Script) != "" {
			fmt.Fprintf(&b, "include :personal %s;\n\n", sieveQuote(SieveFilterScript(f.ID)))
			continue
		}
		for _, r := range f.Rules {
			fmt.Fprintf(&b, "if %s {\n  %s\n}\n", ruleTest(r), ruleAction(r))
		}
		b.WriteString("\n")
	}
	b.WriteString("# The rules kept in webmail.\n")
	fmt.Fprintf(&b, "include :personal :optional %s;\n", sieveQuote(SieveWebmail))
	return b.String()
}
