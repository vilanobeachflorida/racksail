package mail

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A mailbox's mail goes by a name an archive's paths can have, whatever
// the characters of its address, and by a name of its own.
func TestArchiveMailNames(t *testing.T) {
	for address, want := range map[string]string{
		"info@cust001.example.com": "cust001.example.com/info",
		"first.last@example.com":   "example.com/first.last",
		"first_last@example.com":   "example.com/first__last",
		"jo+lists@example.com":     "example.com/jo_2Blists",
		"o'brien@example.com":      "example.com/o_27brien",
		"-team@example.com":        "example.com/_2Dteam",
		"a-b@example.com":          "example.com/a-b",
	} {
		got, err := archiveMailName(address)
		if err != nil || got != want {
			t.Errorf("%s goes by %q, %v; want %q", address, got, err, want)
			continue
		}
		if err := capabilities.CleanArchivePath("data/mail/" + got + ".tar"); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	// Addresses a lossier spelling would give the same name.
	seen := map[string]string{}
	for _, address := range []string{
		"a+b@example.com", "a_2bb@example.com", "a_b@example.com", "a__b@example.com", "a.b@example.com",
		"a-b@example.com", "_2d@example.com", "-@example.com", "_@example.com", "a+b@example.org", "a&b@example.com",
	} {
		name, err := archiveMailName(address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		if other, ok := seen[name]; ok {
			t.Errorf("%s and %s both go by %s", other, address, name)
		}
		seen[name] = address
	}
	for _, address := range []string{"", "jo", "jo@", "jo/../x@example.com", "jo@exa mple.com"} {
		if name, err := archiveMailName(address); err == nil {
			t.Errorf("%q, which isn't a mailbox's address, goes by %q", address, name)
		}
	}
}

// An account's archive carries each mailbox's mail under a path the
// archive's schema takes, whatever the mailbox's address, and the account
// that takes the archive gets the mail back from there.
func TestArchiveCarriesMail(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	const address, moved = "first_last+lists@example.com", "first_last+lists@example.net"
	e.MustApply(t, changeset.Request{Title: "Add a mailbox", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: kindMailbox, ID: store.NewID(Mailbox.Info().Prefix), Scope: e.u.scope,
		Spec: modulestest.JSON(t, MailboxSpec{Address: address, Name: "Lists"}), Secrets: map[string]string{"password": "another long password"},
	}}})
	box := e.simBox(t, address)
	const message = "Message-ID: <weekly-1@lists.example.org>\r\nFrom: lists@example.org\r\nSubject: This week\r\n\r\nWhat happened.\r\n"
	box.add("INBOX", simMessage{Flags: []string{`\Seen`}, Date: "02-Nov-2026 09:30:00 +0000", Data: []byte(message)})
	if err := writeJSON(ctx, e.Machine.Backend().Files, simMailboxFile(address), box, cyrusOwner); err != nil {
		t.Fatal(err)
	}

	const dir = "/srv/racksail/archive"
	a := &archive{m: e.mod}
	var items []capabilities.ArchiveItem
	var data []capabilities.ImportData
	var paths []string
	resources := map[store.ID]capabilities.ArchivedResource{}
	for _, kind := range a.Kinds() {
		page, err := e.Store.List(ctx, store.Query{Kind: kind, Scope: &e.u.scope, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Items {
			out, err := a.Export(ctx, e.Store, r, dir)
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, out.Items...)
			resources[r.ID] = capabilities.ArchivedResource{Kind: r.Kind, ID: r.ID, Spec: r.Spec}
			if _, err := agent.Execute(ctx, e.Agent, out.Steps, agent.CallOptions{}, nil); err != nil {
				t.Fatalf("exporting %s: %v", r.ID, err)
			}
			for _, c := range out.Contents {
				// The checksum and size are the archive's to fill in.
				c.SHA256, c.Size = strings.Repeat("0", 64), 1
				if err := c.Validate(); err != nil {
					t.Errorf("the archive can't hold the mail of %s: %v", c.Item, err)
				}
				info, err := agent.StatPath.Call(ctx, e.Agent, agent.PathInput{Path: dir + "/" + c.Path}, agent.CallOptions{})
				if err != nil || !info.Exists {
					t.Errorf("nothing was written at %s: %+v, %v", c.Path, info, err)
				}
				paths = append(paths, c.Path)
				data = append(data, capabilities.ImportData{Item: c.Item, Name: c.Name, Type: c.Type, Format: c.Format, Path: dir + "/" + c.Path})
			}
		}
	}
	slices.Sort(paths)
	if want := []string{"data/mail/example.com/first__last_2Blists.tar", "data/mail/example.com/jo.tar"}; !slices.Equal(paths, want) {
		t.Errorf("the mail is at %v, want %v", paths, want)
	}
	if info, _ := agent.StatPath.Call(ctx, e.Agent, agent.PathInput{Path: dir + "/.mail-export"}, agent.CallOptions{}); info.Exists {
		t.Error("the export left its work behind")
	}

	other := e.Account(t)
	plan, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: other, Items: items, Resources: resources, Data: data, IDs: map[string]store.ID{},
		Domains: map[string]string{"example.com": "example.net"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Skipped) > 0 || len(plan.Steps) == 0 {
		t.Fatalf("the import skips %+v, with the steps %+v", plan.Skipped, plan.Steps)
	}
	e.MustApply(t, changeset.Request{Title: "Import", Changes: plan.Changes})
	if _, err := agent.Execute(ctx, e.Agent, plan.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatalf("importing the mail: %v", err)
	}
	got := e.simBox(t, moved).Folders["INBOX"]
	if got == nil || len(got.Messages) != 1 || string(got.Messages[0].Data) != message || !slices.Contains(got.Messages[0].Flags, `\Seen`) {
		t.Errorf("%s's inbox came over as %+v", moved, got)
	}
}
