package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestThePanelAnswersTheConsole(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	id := store.NewID(identity.PrefixUser)
	spec, _ := json.Marshal(identity.UserSpec{Username: "ada", Name: "Ada", Email: "ada@example.com"})
	if err := d.core.services.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: identity.UserKind.Name(), Scope: store.ServerScope()}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestReset, By: "sam", Username: "ada"})
	if resp.Error != "" || resp.Link == "" || resp.ExpiresAt.IsZero() {
		t.Fatalf("reset = %+v", resp)
	}
	if resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestReset, By: "sam", Username: "nobody"}); !strings.Contains(resp.Error, "no user nobody") {
		t.Errorf("unknown user = %+v", resp)
	}
	if resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: installer.RequestAudit, By: "sam", What: "console.shell", Summary: "Opened a shell from the console", Outcome: "success"}); resp.Error != "" {
		t.Errorf("audit = %+v", resp)
	}
	if resp := d.core.answerConsole(ctx, installer.ConsoleRequest{Action: "format-disks", By: "sam"}); resp.Error == "" {
		t.Error("an unknown request was answered")
	}
	if a := consoleActor("sam"); a.Name != "console:sam" {
		t.Errorf("actor = %+v", a)
	}
}
