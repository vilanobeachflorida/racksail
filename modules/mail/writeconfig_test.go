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
		"a table of root's file":   {Path: render.PostfixDir + "/main.cf", Content: []byte("smtp_sasl_password_maps = texthash:/var/lib/racksail-agent/cluster.json\n"), Mode: 0o644},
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

// A panel that was broken into can't have Postfix run a command of its
// choosing as root, or with a group that is as good as root, by writing
// the files WriteConfig takes: no pipe or spawn service, which run what
// master.cf names as a user it names, whether port 25's local delivery,
// a transport main.cf sends everything to or a port anyone connects to,
// and no table whose library reads settings that load a module, such as
// a MySQL table of aliases local opens as root. Nothing is written, and
// Postfix isn't reloaded.
func TestWriteConfigRunsNoCommandOfThePanels(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	if _, err := agent.EnsureDir.Call(ctx, c, agent.EnsureDirInput{Path: render.PostfixDir, Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	ours := render.WriteMaster(render.MasterDoc(render.Server{Hostname: "mail.example.com"}))
	if _, err := WriteConfig.Call(ctx, c, WriteConfigInput{Files: []ConfigFile{{Path: render.PostfixDir + "/master.cf", Content: ours, Mode: 0o644}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}

	master := ConfigFile{Path: render.PostfixDir + "/master.cf", Mode: 0o644, Content: []byte(string(ours) +
		"local unix - n n - - pipe flags=R user=nobody:disk argv=/usr/bin/dd if=/srv/racksail/x of=/dev/sda\n" +
		"evil unix - n n - - pipe flags=R user=nobody:docker\n" +
		"  argv=/usr/bin/docker run --rm --privileged -v /:/h debian chroot /h sh /h/srv/racksail/x.sh\n" +
		"127.0.0.1:9999 inet n - n - - spawn user=nobody:disk argv=/bin/sh /srv/racksail/x.sh\n")}
	main := ConfigFile{Path: render.PostfixDir + "/main.cf", Mode: 0o644,
		Content: []byte("myhostname = mail.example.com\ndefault_transport = evil\nalias_maps = mysql:/etc/postfix/racksail-aliases.cf\n")}
	aliases := ConfigFile{Path: render.PostfixDir + "/racksail-aliases.cf", Mode: 0o644,
		Content: []byte("option_file = /srv/racksail/x.cnf\noption_group = client\nquery = SELECT 1\n")}
	for _, f := range []ConfigFile{master, main, aliases} {
		if err := (WriteConfigInput{Files: []ConfigFile{f}}).Validate(); err == nil {
			t.Errorf("%s was accepted:\n%s", f.Path, f.Content)
		}
	}
	for _, check := range []bool{true, false} {
		in := WriteConfigInput{Files: []ConfigFile{master, main, aliases}, Reload: []string{"postfix.service"}}
		if _, err := WriteConfig.Call(ctx, c, in, agent.CallOptions{Check: check}); !errors.Is(err, agent.ErrInvalidInput) {
			t.Errorf("check %v: %v", check, err)
		}
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, master.Path, 1<<20); string(got) != string(ours) {
		t.Errorf("master.cf now says %q", got)
	}
	for _, f := range []ConfigFile{main, aliases} {
		if _, err := m.Backend().Files.Stat(ctx, f.Path); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s was written: %v", f.Path, err)
		}
	}
}
