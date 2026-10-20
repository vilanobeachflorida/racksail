package mail

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// queued lists the simulated queue's messages by ID.
func (e *mailEnv) queued(t *testing.T) map[string]QueuedMessage {
	t.Helper()
	q, err := ListQueue.Call(context.Background(), e.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]QueuedMessage{}
	for _, m := range q.Messages {
		out[m.ID] = m
	}
	return out
}

func (e *mailEnv) quarantine(t *testing.T, subject string) string {
	t.Helper()
	ctx := context.Background()
	msg := "From: <spammer@example.net>\r\nTo: <jo@example.com>\r\nSubject: " + subject + "\r\nX-Racksail-Test: quarantine\r\n\r\nWin big.\r\n"
	if _, err := e.Machine.Backend().Exec.Run(ctx, system.Command{Path: sendmail, Args: []string{"-i", "-f", "spammer@example.net", "--", "jo@example.com"}, Stdin: []byte(msg)}); err != nil {
		t.Fatal(err)
	}
	held, err := e.mod.quarantined(ctx, "jo@example.com")
	if err != nil || len(held) == 0 {
		t.Fatalf("nothing held: %v", err)
	}
	return held[len(held)-1].ID
}

func readMailbox(t *testing.T, e *mailEnv, address string) mailauth.Mailbox {
	t.Helper()
	var mb mailauth.Mailbox
	if err := json.Unmarshal(readFile(t, e.Env, mailauth.MailboxFile(mailauth.DataDir, address)), &mb); err != nil {
		t.Fatal(err)
	}
	return mb
}

func TestQueueActions(t *testing.T) {
	e := newMailEnv(t)
	srv := e.server(t)
	// Mail to a server that doesn't answer waits in the queue.
	e.action(t, kindServer, srv.ID, "send_test", SendTestInput{To: "jo@nowhere.invalid"})
	var id string
	for k, m := range e.queued(t) {
		if m.Queue == "deferred" {
			id = k
		}
	}
	if id == "" {
		t.Fatalf("nothing waits: %+v", e.queued(t))
	}
	e.action(t, kindServer, srv.ID, "hold_messages", QueueInput{IDs: []string{id}})
	if q := e.queued(t)[id]; q.Queue != "hold" {
		t.Fatalf("after holding: %+v", q)
	}
	e.action(t, kindServer, srv.ID, "release_messages", QueueInput{IDs: []string{id}})
	if q, ok := e.queued(t)[id]; !ok || q.Queue == "hold" {
		t.Fatalf("after releasing: %+v, still queued %v", q, ok)
	}
	e.action(t, kindServer, srv.ID, "flush_queue", nil)
	if _, ok := e.queued(t)[id]; !ok {
		t.Fatal("retrying lost the message, which still can't go out")
	}
	e.action(t, kindServer, srv.ID, "delete_messages", QueueInput{IDs: []string{id}})
	if _, ok := e.queued(t)[id]; ok {
		t.Error("the deleted message is still queued")
	}
}

func TestDomainAndMailboxActions(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()

	t.Run("retire dkim", func(t *testing.T) {
		e.action(t, kindDomain, e.u.domain, "rotate_dkim", nil)
		e.action(t, kindDomain, e.u.domain, "rotate_dkim", nil)
		d, _ := Domain.Get(ctx, e.Store, e.u.domain)
		old := d.Spec.DKIM.Previous
		if old == "" {
			t.Fatalf("nothing to retire: %+v", d.Spec.DKIM)
		}
		e.action(t, kindDomain, e.u.domain, "retire_dkim", nil)
		d, _ = Domain.Get(ctx, e.Store, e.u.domain)
		if d.Spec.DKIM.Previous != "" || slices.ContainsFunc(d.Status.DKIM, func(k DKIMKey) bool { return k.Selector == old }) {
			t.Errorf("the old key is still published: %+v, %+v", d.Spec.DKIM, d.Status.DKIM)
		}
		if _, err := e.Machine.Backend().Files.Stat(ctx, render.DKIMKeyPath("example.com", old)); err == nil {
			t.Error("the old key's file stayed")
		}
		if _, err := e.Machine.Backend().Files.Stat(ctx, render.DKIMKeyPath("example.com", d.Spec.DKIM.Selector)); err != nil {
			t.Errorf("the signing key's file is gone: %v", err)
		}
	})

	t.Run("suspend", func(t *testing.T) {
		domainFile := func() mailauth.Domain {
			var d mailauth.Domain
			if err := json.Unmarshal(readFile(t, e.Env, mailauth.DomainFile(mailauth.DataDir, "example.com")), &d); err != nil {
				t.Fatal(err)
			}
			return d
		}
		e.action(t, kindDomain, e.u.domain, "suspend", nil)
		if d, _ := Domain.Get(ctx, e.Store, e.u.domain); !d.Spec.Suspended || !domainFile().Suspended {
			t.Error("the domain isn't suspended")
		}
		e.action(t, kindDomain, e.u.domain, "unsuspend", nil)
		if d, _ := Domain.Get(ctx, e.Store, e.u.domain); d.Spec.Suspended || domainFile().Suspended {
			t.Error("the domain is still suspended")
		}
		e.action(t, kindMailbox, e.u.mailbox, "suspend", nil)
		if !readMailbox(t, e, "jo@example.com").Suspended {
			t.Error("the mailbox isn't suspended")
		}
		e.action(t, kindMailbox, e.u.mailbox, "unsuspend", nil)
		if readMailbox(t, e, "jo@example.com").Suspended {
			t.Error("the mailbox is still suspended")
		}
	})

	t.Run("quarantine", func(t *testing.T) {
		gone := e.quarantine(t, "Delete me")
		e.action(t, kindMailbox, e.u.mailbox, "delete_quarantined", QuarantineInput{IDs: []string{gone}})
		held, _ := e.mod.quarantined(ctx, "jo@example.com")
		if slices.ContainsFunc(held, func(m QueuedMessage) bool { return m.ID == gone }) {
			t.Error("the deleted message is still held")
		}
		inbox := len(e.simBox(t, "jo@example.com").Folders["INBOX"].Messages)
		ham := e.quarantine(t, "Not spam")
		e.action(t, kindMailbox, e.u.mailbox, "learn", LearnInput{IDs: []string{ham}, As: "ham"})
		if held, _ := e.mod.quarantined(ctx, "jo@example.com"); slices.ContainsFunc(held, func(m QueuedMessage) bool { return m.ID == ham }) {
			t.Error("mail learned as ham is still held")
		}
		if n := len(e.simBox(t, "jo@example.com").Folders["INBOX"].Messages); n != inbox+1 {
			t.Errorf("the inbox has %d messages, not %d", n, inbox+1)
		}
		learned := false
		for _, c := range e.Machine.Calls() {
			learned = learned || c.Op == "run" && c.Target == rspamc
		}
		if !learned {
			t.Error("Rspamd wasn't taught")
		}
	})
}
