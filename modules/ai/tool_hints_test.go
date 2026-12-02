package ai

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// hintingMailManifest is the mail module's, for a stand-in that gives
// hints.
const hintingMailManifest = `id: mail
name: mail
description: Takes the place of the mail module, with its hints, in the assistant's tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: operations
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
capabilities: {provides: []}
`

// hintingMail takes the mail module's place with hints about mailboxes,
// about its own operations, and about a kind no tool is about.
type hintingMail struct{ modules.Base }

func (hintingMail) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: testMailbox.Name(), Description: "Where an address's mail is kept."},
		{Kind: testMailbox.Name(), Action: "empty", Description: "Deletes every message of a mailbox."},
		{Description: "Mail's own operations read the queue and the delivery log."},
		{Kind: "mail.unseen", Description: "A kind no tool is about."},
	}
}

// A model reads the hints that go with the tools it is offered: those
// about their kinds, and a module's hints without a kind with the
// module's own tools. A hint about a kind no tool is about never reaches
// it, and neither do the hints of tools it isn't offered.
func TestHintsGoWithTheToolsOffered(t *testing.T) {
	te := newTestEnvWith(t, modulestest.Options{Kinds: []store.Kind{testMailbox}}, hintingMail{Base: modules.NewBase([]byte(hintingMailManifest))})
	conv := te.conversation("admin", ModeAsk)
	te.chat.script(say("Mailboxes keep mail."))
	te.ask("admin", conv.ID, map[string]any{"text": "What can I do here?", "context": map[string]any{"path": "/mail", "kind": testMailbox.Name()}})
	system := te.chat.seen[0].System
	for _, want := range []string{"- mail.mailbox: Where an address's mail is kept.\n", "- mail.mailbox empty: Deletes every message of a mailbox.\n",
		"- mail: Mail's own operations read the queue and the delivery log.\n"} {
		if !strings.Contains(system, want) {
			t.Errorf("the model wasn't told %q:\n%s", want, system)
		}
	}
	if strings.Contains(system, "mail.unseen") {
		t.Errorf("the model was told about a kind no tool is about:\n%s", system)
	}
	conv = te.conversation("admin", ModeAsk)
	te.chat.script(say("One account."))
	te.ask("admin", conv.ID, map[string]any{"text": "How many accounts do I have?", "context": accountsPage})
	if system := te.chat.seen[1].System; strings.Contains(system, "\n- mail") {
		t.Errorf("the model was told about mail's tools without them:\n%s", system)
	}
}
