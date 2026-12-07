package mail

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The message trace follows messages through the server's logs: Postfix
// logs each step of a message under its queue ID, and Rspamd names the
// queue ID with its verdict, so grouping the lines by queue ID tells a
// message's whole story.

// TraceMessage is one message's way through the server.
type TraceMessage struct {
	QueueID    string           `json:"queueId" doc:"The ID Postfix gave the message while the server had it; empty for mail refused before it was taken"`
	MessageID  string           `json:"messageId,omitempty" doc:"The message's Message-ID header"`
	From       string           `json:"from,omitempty" doc:"Its envelope sender"`
	Size       int64            `json:"size,omitempty" doc:"Its size in bytes"`
	Client     string           `json:"client,omitempty" doc:"The server or program it came from"`
	SASLUser   string           `json:"saslUser,omitempty" doc:"The mailbox or app password that signed in to send it"`
	Received   time.Time        `json:"received" doc:"When it arrived"`
	Status     string           `json:"status" enum:"delivered,deferred,bounced,held,rejected,discarded,queued" doc:"How it ended, or how it stands"`
	Recipients []TraceRecipient `json:"recipients" doc:"What happened for each recipient"`
	Spam       *TraceSpam       `json:"spam,omitempty" doc:"What the spam filter made of it"`
	Events     []TraceEvent     `json:"events" doc:"The log lines about it, oldest first"`
}

// TraceRecipient is what happened for one recipient.
type TraceRecipient struct {
	Address string    `json:"address" doc:"The recipient"`
	Status  string    `json:"status" enum:"sent,deferred,bounced,expired,rejected,held" doc:"How the last try ended, or held while the message is in quarantine"`
	Relay   string    `json:"relay,omitempty" doc:"Where it went: the other server, or the mailbox store"`
	DSN     string    `json:"dsn,omitempty" doc:"The delivery status code, such as 2.0.0 or 5.1.1"`
	Detail  string    `json:"detail,omitempty" doc:"What the other end said"`
	Time    time.Time `json:"time" doc:"When the last try was"`
	// origTo is the address mail was sent to before an alias led it on.
	origTo string
}

// TraceSpam is the spam filter's verdict.
type TraceSpam struct {
	Action   string   `json:"action" doc:"What it did: no action, add header, rewrite subject, greylist, quarantine or reject"`
	Score    float64  `json:"score" doc:"The message's score"`
	Required float64  `json:"required" doc:"The score at which mail is rejected"`
	Symbols  []string `json:"symbols,omitempty" doc:"The rules that matched"`
}

// TraceEvent is one log line about a message.
type TraceEvent struct {
	Time    time.Time `json:"time" doc:"When it was logged"`
	Program string    `json:"program" doc:"What logged it, such as postfix/smtpd or rspamd"`
	Text    string    `json:"text" doc:"The line"`
}

// traceUnits are the units whose logs the trace reads. Debian runs
// Postfix as postfix@-.service.
var traceUnits = []string{"postfix@-.service", "postfix.service", "rspamd.service", "cyrus-imapd.service"}

var (
	queueLine   = lazyregexp.New(`^([0-9A-Za-z]{6,20}): (.+)$`)
	rspamdQueue = lazyregexp.New(`qid: <([0-9A-Za-z]{6,20})>`)
	rspamdMID   = lazyregexp.New(`id: <([^>]{1,500})>`)
	rspamdScore = lazyregexp.New(`\(default: [TF] \(([^)]+)\): \[(-?[0-9.]+)/(-?[0-9.]+)\] \[([^\]]*)\]`)
	logField    = lazyregexp.New(`([a-z_]+)=(<[^>]*>|[^,\s]+)`)
	statusLine  = lazyregexp.New(`status=([a-z]+)(?: \((.*)\))?$`)
	noQueue     = lazyregexp.New(`^NOQUEUE: reject: \S+ from (\S+): (.*?); from=<([^>]*)> to=<([^>]*)>`)
	toField     = lazyregexp.New(`\bto=<([^>]*)>`)
	rspamdRcpts = lazyregexp.New(`\b(mime_rcpts|rcpts): <[^>]*>`)
)

// ParseTrace groups log lines into messages, newest first.
func ParseTrace(entries []system.JournalEntry) []TraceMessage {
	byID := map[string]*TraceMessage{}
	var order []string
	get := func(id string, at time.Time) *TraceMessage {
		m := byID[id]
		if m == nil {
			m = &TraceMessage{QueueID: id, Received: at}
			byID[id] = m
			order = append(order, id)
		}
		if at.Before(m.Received) {
			m.Received = at
		}
		return m
	}
	var rejected []TraceMessage
	sorted := slices.Clone(entries)
	slices.SortStableFunc(sorted, func(a, b system.JournalEntry) int { return a.Time.Compare(b.Time) })
	for _, e := range sorted {
		program := e.Identifier
		if program == "" {
			program = strings.TrimSuffix(e.Unit, ".service")
		}
		text := strings.TrimSpace(e.Message)
		if strings.HasPrefix(program, "rspamd") || strings.Contains(text, "rspamd_task_write_log") {
			sm := rspamdQueue.FindStringSubmatch(text)
			if sm == nil {
				continue
			}
			m := get(sm[1], e.Time)
			m.Events = append(m.Events, TraceEvent{Time: e.Time, Program: "rspamd", Text: text})
			if mid := rspamdMID.FindStringSubmatch(text); mid != nil && m.MessageID == "" {
				m.MessageID = mid[1]
			}
			if sc := rspamdScore.FindStringSubmatch(text); sc != nil {
				score, _ := strconv.ParseFloat(sc[2], 64)
				required, _ := strconv.ParseFloat(sc[3], 64)
				m.Spam = &TraceSpam{Action: sc[1], Score: score, Required: required, Symbols: symbolsOf(sc[4])}
			}
			continue
		}
		if !strings.HasPrefix(program, "postfix") {
			continue
		}
		if nq := noQueue.FindStringSubmatch(text); nq != nil {
			code, detail, _ := strings.Cut(nq[2], " ")
			rejected = append(rejected, TraceMessage{
				Received: e.Time, Client: nq[1], From: srsOriginal(nq[3]), Status: "rejected",
				Recipients: []TraceRecipient{{Address: nq[4], Status: "rejected", DSN: dsnOf(code, detail), Detail: nq[2], Time: e.Time}},
				Events:     []TraceEvent{{Time: e.Time, Program: program, Text: text}},
			})
			continue
		}
		sm := queueLine.FindStringSubmatch(text)
		if sm == nil {
			continue
		}
		m := get(sm[1], e.Time)
		rest := sm[2]
		m.Events = append(m.Events, TraceEvent{Time: e.Time, Program: program, Text: text})
		fields := map[string]string{}
		for _, f := range logField.FindAllStringSubmatch(rest, -1) {
			if _, ok := fields[f[1]]; !ok {
				fields[f[1]] = strings.Trim(f[2], "<>")
			}
		}
		switch {
		case strings.HasPrefix(rest, "client="):
			m.Client = fields["client"]
			if u := fields["sasl_username"]; u != "" {
				m.SASLUser = u
			}
		case strings.HasPrefix(rest, "message-id="):
			m.MessageID = fields["message-id"]
		case strings.HasPrefix(rest, "from="):
			m.From = srsOriginal(fields["from"])
			m.Size, _ = strconv.ParseInt(fields["size"], 10, 64)
		case strings.HasPrefix(rest, "to="):
			r := TraceRecipient{Address: fields["to"], Relay: fields["relay"], DSN: fields["dsn"], Time: e.Time, origTo: fields["orig_to"]}
			if st := statusLine.FindStringSubmatch(rest); st != nil {
				r.Status, r.Detail = st[1], st[2]
			}
			if r.Status == "" {
				continue
			}
			if i := slices.IndexFunc(m.Recipients, func(x TraceRecipient) bool { return x.Address == r.Address }); i >= 0 {
				m.Recipients[i] = r
			} else {
				m.Recipients = append(m.Recipients, r)
			}
		case strings.HasPrefix(rest, "milter-hold:") || strings.HasPrefix(rest, "hold:"):
			m.Status = "held"
			if to := fields["to"]; to != "" && !slices.ContainsFunc(m.Recipients, func(x TraceRecipient) bool { return x.Address == to }) {
				m.Recipients = append(m.Recipients, TraceRecipient{Address: to, Status: "held", Time: e.Time})
			}
		case strings.HasPrefix(rest, "milter-discard:") || strings.HasPrefix(rest, "discard:"):
			m.Status = "discarded"
		case strings.HasPrefix(rest, "milter-reject:") || strings.HasPrefix(rest, "reject:"):
			m.Status = "rejected"
		}
	}
	out := make([]TraceMessage, 0, len(order)+len(rejected))
	for _, id := range order {
		m := byID[id]
		m.Status = statusOf(m)
		if m.Recipients == nil {
			m.Recipients = []TraceRecipient{}
		}
		out = append(out, *m)
	}
	out = append(out, rejected...)
	slices.SortStableFunc(out, func(a, b TraceMessage) int { return b.Received.Compare(a.Received) })
	return out
}

// statusOf sums up a message from its recipients.
func statusOf(m *TraceMessage) string {
	if m.Status == "discarded" || m.Status == "rejected" {
		return m.Status
	}
	sent, failed, waiting, held := 0, 0, 0, 0
	for _, r := range m.Recipients {
		switch r.Status {
		case "sent":
			sent++
		case "deferred":
			waiting++
		case "held":
			held++
		default:
			failed++
		}
	}
	switch {
	// A held message that was released goes on to its recipients.
	case m.Status == "held" && sent+failed+waiting == 0:
		return "held"
	case waiting > 0:
		return "deferred"
	case failed > 0:
		return "bounced"
	case sent > 0:
		return "delivered"
	}
	return "queued"
}

// symbolsOf reads Rspamd's list of symbols, each with its score and
// options in brackets.
func symbolsOf(list string) []string {
	var out []string
	depth := 0
	start := 0
	for i, c := range list {
		switch c {
		case '(', '{':
			depth++
		case ')', '}':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, symbolName(list[start:i]))
				start = i + 1
			}
		}
	}
	if strings.TrimSpace(list[start:]) != "" {
		out = append(out, symbolName(list[start:]))
	}
	return out
}

func symbolName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "({"); i > 0 {
		return s[:i]
	}
	return s
}

// dsnOf finds the enhanced status code a refusal gives after its reply
// code.
func dsnOf(code, detail string) string {
	if d, _, ok := strings.Cut(detail, " "); ok && strings.Count(d, ".") == 2 {
		return d
	}
	return code
}

// matches reports whether a message is what someone looks for: its queue
// ID, its Message-ID, or an address it is from or to, or a domain of one.
func (t TraceMessage) matches(q string) bool {
	if q == "" {
		return true
	}
	q = strings.ToLower(strings.Trim(strings.TrimSpace(q), "<>"))
	if strings.EqualFold(t.QueueID, q) || strings.Contains(strings.ToLower(t.MessageID), q) {
		return true
	}
	addrs := []string{t.From, t.SASLUser}
	for _, r := range t.Recipients {
		addrs = append(addrs, r.Address)
	}
	for _, a := range addrs {
		a = strings.ToLower(a)
		if a == q || strings.HasPrefix(q, "@") && strings.HasSuffix(a, q) || !strings.Contains(q, "@") && strings.HasSuffix(a, "@"+q) {
			return true
		}
	}
	return false
}

// about reports whether a message is from or to an address at a domain.
func (t TraceMessage) about(domain string) bool {
	return t.matches("@"+domain) || slices.ContainsFunc(t.Recipients, func(r TraceRecipient) bool { return atDomain(r.origTo, domain) })
}

func atDomain(address, domain string) bool {
	return strings.HasSuffix(strings.ToLower(address), "@"+domain)
}

// within is what a message shows the people of one of its domains: all of
// it when the domain sent it, and otherwise the domain's own recipients
// and the log lines about them alone, since the rest, Bcc among them, are
// other people's.
func (t TraceMessage) within(domain string) TraceMessage {
	if atDomain(t.From, domain) || atDomain(t.SASLUser, domain) {
		return t
	}
	out := t
	keep := map[string]bool{}
	out.Recipients = []TraceRecipient{}
	for _, r := range t.Recipients {
		if atDomain(r.Address, domain) || atDomain(r.origTo, domain) {
			out.Recipients = append(out.Recipients, r)
			keep[strings.ToLower(r.Address)] = true
		}
	}
	out.Events = []TraceEvent{}
	for _, e := range t.Events {
		if to := toField.FindStringSubmatch(e.Text); to != nil && !keep[strings.ToLower(to[1])] {
			continue
		}
		e.Text = rspamdRcpts.ReplaceAllString(e.Text, "$1: <...>")
		out.Events = append(out.Events, e)
	}
	return out
}

// srsOriginal is the sender an SRS address stands for, as forwarded mail
// leaves with, or the address itself: SRS0=hash=time=example.org=ann@...
// is ann@example.org. The trace shows senders as they wrote themselves.
func srsOriginal(address string) string {
	local, _, ok := strings.Cut(address, "@")
	if !ok || len(local) < 5 || !strings.EqualFold(local[:5], "SRS0=") {
		return address
	}
	parts := strings.SplitN(local[5:], "=", 4)
	if len(parts) != 4 || parts[2] == "" || parts[3] == "" {
		return address
	}
	return parts[3] + "@" + parts[2]
}
