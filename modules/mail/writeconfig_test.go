package mail

import (
	"context"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// WriteConfig writes Postfix's directory, which root's Postfix runs and
// loads what it says from, only with what keeps root's settings as
// Postfix has them, and only as root's files; the generic WriteFile can't
// write there at all.
func TestWriteConfigHoldsPostfixToRootsSettings(t *testing.T) {
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	main := render.WriteMain(render.MainDoc(render.Server{Hostname: "mail.example.com"}))
	refused := map[string]ConfigFile{
		"another daemon directory": {Path: render.PostfixDir + "/main.cf", Content: []byte("daemon_directory = /srv/racksail/x\n"), Mode: 0o644},
		"a preloaded library":      {Path: render.PostfixDir + "/master.cf", Content: []byte("smtp inet n - n - - smtpd -o import_environment=LD_PRELOAD=/x.so\n"), Mode: 0o644},
		"Postfix's map libraries":  {Path: render.PostfixDir + "/dynamicmaps.cf", Content: []byte("x /srv/racksail/x.so dict_x_open\n"), Mode: 0o644},
		"the panel's main.cf":      {Path: render.PostfixDir + "/main.cf", Content: main, Mode: 0o644, Owner: system.Owner{User: "racksail"}},
		"a main.cf anyone changes": {Path: render.PostfixDir + "/main.cf", Content: main, Mode: 0o666},
	}
	for name, f := range refused {
		if err := (WriteConfigInput{Files: []ConfigFile{f}}).Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	for _, d := range []string{render.PostfixDir} {
		if _, err := agent.EnsureDir.Call(ctx, c, agent.EnsureDirInput{Path: d, Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	good := ConfigFile{Path: render.PostfixDir + "/main.cf", Content: main, Mode: 0o644}
	if res, err := WriteConfig.Call(ctx, c, WriteConfigInput{Files: []ConfigFile{good}}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("Racksail's main.cf = %+v, %v", res, err)
	}
	if _, err := agent.WriteFile.Call(ctx, c, agent.WriteFileInput{Path: good.Path, Content: []byte("daemon_directory = /srv/racksail/x\n"), Mode: 0o644}, agent.CallOptions{}); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("the generic WriteFile on main.cf: %v", err)
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, good.Path, 1<<20); string(got) != string(main) {
		t.Errorf("main.cf now says %q", got)
	}
}
