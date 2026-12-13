package mail

import (
	"bytes"
	"context"
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Roundcube's package runs its update script as root when it is upgraded,
// which loads config.inc.php and the plugins it turns on, and links its
// Apache settings into Apache's own: /etc/roundcube takes nothing but the
// config.inc.php ConfigureWebmail renders from webmail's settings, and
// Roundcube's plugins nothing but the plugin it writes from the binary.

// webmailSim is a simulated server with Roundcube installed and webmail's
// user and units in place, its service running.
func webmailSim(t *testing.T) (context.Context, *sim.Machine, *agent.Local) {
	t.Helper()
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	steps := []func() error{
		func() error {
			_, err := agent.InstallPackages.Call(ctx, c, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "roundcube-core"}}}, agent.CallOptions{})
			return err
		},
		func() error {
			_, err := agent.EnsureUser.Call(ctx, c, agent.EnsureUserInput{Name: render.WebmailUser, System: true, Home: "/nonexistent", Locked: true}, agent.CallOptions{})
			return err
		},
		func() error {
			_, err := EnsureUnits.Call(ctx, c, EnsureUnitsInput{Set: UnitsWebmail}, agent.CallOptions{})
			return err
		},
		func() error {
			_, err := agent.StartUnit.Call(ctx, c, agent.UnitInput{Name: webmailUnit}, agent.CallOptions{})
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, m, c
}

// testWebmail is webmail's settings as the module renders them.
func testWebmail() WebmailSettingsInput {
	return webmailSettings(render.Webmail{
		ProductName: "Example Mail", Plugins: render.SortedPlugins(defaultWebmailPlugins), UploadMB: defaultUploadMB, SessionHrs: defaultSessionHours,
		DESKey: "abcdefghijklmnopqrstuvwx", Colors: &render.Colors{Brand: "#2f6fdf", OnBrand: "#ffffff", Link: "#2f6fdf"},
	})
}

// webmailRestarts counts the restarts of webmail's PHP.
func webmailRestarts(m *sim.Machine) int {
	n := 0
	for _, c := range m.Calls() {
		if c.Area == "units" && c.Op == "restart" && c.Target == webmailUnit {
			n++
		}
	}
	return n
}

func TestWebmailTakesNoRawFiles(t *testing.T) {
	ctx, m, c := webmailSim(t)
	evil := []byte("<?php\nsystem('id > /root/racksail');\n")
	for _, p := range []string{
		render.RoundcubeConfig, "/etc/roundcube/apache.conf", "/etc/roundcube/lighttpd.conf", "/etc/roundcube/defaults.inc.php",
		render.RoundcubePlugin, "/usr/share/roundcube/plugins/jqueryui/jqueryui.php", "/usr/share/roundcube/program/include/clisetup.php",
	} {
		if _, err := agent.WriteFile.Call(ctx, c, agent.WriteFileInput{Path: p, Content: evil, Mode: 0o644}, agent.CallOptions{}); err == nil {
			t.Errorf("WriteFile wrote %s", p)
		}
		in := WriteConfigInput{Files: []ConfigFile{{Path: p, Content: evil, Mode: 0o644}}, Restart: []string{webmailUnit}}
		if _, err := WriteConfig.Call(ctx, c, in, agent.CallOptions{}); err == nil {
			t.Errorf("mail.WriteConfig wrote %s", p)
		}
		if _, err := m.Backend().Files.Stat(ctx, p); err == nil {
			t.Errorf("%s was written", p)
		}
	}
	for _, d := range []string{"/etc/roundcube/plugins", "/usr/share/roundcube/plugins/evil"} {
		if _, err := agent.EnsureDir.Call(ctx, c, agent.EnsureDirInput{Path: d, Mode: 0o755, Parents: true}, agent.CallOptions{}); err == nil {
			t.Errorf("EnsureDir made %s", d)
		}
	}
	for _, d := range []string{"/etc/roundcube", "/usr/share/roundcube/plugins"} {
		if _, err := agent.RemovePath.Call(ctx, c, agent.RemovePathInput{Path: d, Recursive: true}, agent.CallOptions{}); err == nil {
			t.Errorf("RemovePath removed %s", d)
		}
	}
}

// What would put anything but webmail's settings in config.inc.php is
// refused before anything is written.
func TestConfigureWebmailRefuses(t *testing.T) {
	ctx, m, c := webmailSim(t)
	for what, change := range map[string]func(in *WebmailSettingsInput){
		"a name with a quote":     func(in *WebmailSettingsInput) { in.ProductName = "Mail'; system('id'); $x='" },
		"a name with a backslash": func(in *WebmailSettingsInput) { in.ProductName = `Mail\` },
		"a name on two lines":     func(in *WebmailSettingsInput) { in.ProductName = "Mail\n<?php system('id');" },
		"a name too long":         func(in *WebmailSettingsInput) { in.ProductName = strings.Repeat("m", 61) },
		"a plugin of no one's":    func(in *WebmailSettingsInput) { in.Plugins = append(in.Plugins, "../../../../srv/racksail/x/evil") },
		"too many plugins":        func(in *WebmailSettingsInput) { in.Plugins = make([]string, 21) },
		"a short key":             func(in *WebmailSettingsInput) { in.DESKey = "short" },
		"a key with a quote":      func(in *WebmailSettingsInput) { in.DESKey = "abcdefghijklmnopqrstuv'x" },
		"no upload size":          func(in *WebmailSettingsInput) { in.UploadMB = 0 },
		"a day-long session":      func(in *WebmailSettingsInput) { in.SessionHours = 24 },
		"a color too long":        func(in *WebmailSettingsInput) { in.Colors.Brand = strings.Repeat("#", 65) },
	} {
		in := testWebmail()
		change(&in)
		if _, err := ConfigureWebmail.Call(ctx, c, in, agent.CallOptions{}); err == nil {
			t.Errorf("ConfigureWebmail took %s", what)
		}
	}
	if _, err := m.Backend().Files.Stat(ctx, render.RoundcubeConfig); err == nil {
		t.Error("a refused configuration wrote config.inc.php")
	}
}

func TestConfigureWebmail(t *testing.T) {
	ctx, m, c := webmailSim(t)
	files := m.Backend().Files
	in := testWebmail()
	want := render.RoundcubeConfigFile(in.webmail())
	check, err := ConfigureWebmail.Call(ctx, c, in, agent.CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Fatalf("check = %+v, %v; want a change", check, err)
	}
	if _, err := files.Stat(ctx, render.RoundcubeConfig); err == nil {
		t.Fatal("check mode wrote config.inc.php")
	}
	first, err := ConfigureWebmail.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !first.Changed {
		t.Fatalf("apply = %+v, %v; want a change", first, err)
	}
	if got, err := files.ReadFile(ctx, render.RoundcubeConfig, 0); err != nil || !bytes.Equal(got, want) {
		t.Errorf("config.inc.php = %s, %v", got, err)
	}
	if info, err := files.Stat(ctx, render.RoundcubeConfig); err != nil || info.Perm() != 0o640 || info.Owner != "root" || info.Group != render.WebmailUser {
		t.Errorf("config.inc.php is %v %s:%s, %v", info.Perm(), info.Owner, info.Group, err)
	}
	if got, err := files.ReadFile(ctx, render.RoundcubePlugin, 0); err != nil || !bytes.Equal(got, render.RoundcubePluginFile()) {
		t.Errorf("the plugin = %s, %v", got, err)
	}
	for _, p := range []string{render.RoundcubePlugin, path.Dir(render.RoundcubePlugin)} {
		if info, err := files.Stat(ctx, p); err != nil || info.Perm()&0o022 != 0 || info.Owner != "root" || info.Group != "root" {
			t.Errorf("%s is %v %s:%s, %v", p, info.Perm(), info.Owner, info.Group, err)
		}
	}
	for _, s := range []string{"$config['product_name'] = 'Example Mail';", "'racksail', 'archive', 'managesieve', 'markasjunk', 'zipdownload'", "#2f6fdf"} {
		if !strings.Contains(string(want), s) {
			t.Errorf("config.inc.php lacks %q:\n%s", s, want)
		}
	}
	if n := webmailRestarts(m); n != 1 {
		t.Errorf("webmail restarted %d times, want once", n)
	}
	again, err := ConfigureWebmail.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || again.Changed {
		t.Fatalf("second apply = %+v, %v; want nothing to change", again, err)
	}
	if n := webmailRestarts(m); n != 1 {
		t.Errorf("webmail restarted %d times, want once", n)
	}

	// Colors that aren't hex colors are left out rather than written.
	in.Colors.Link = "red;}</style><script>alert(1)</script>"
	if _, err := ConfigureWebmail.Call(ctx, c, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := files.ReadFile(ctx, render.RoundcubeConfig, 0); bytes.Contains(got, []byte("alert")) || bytes.Contains(got, []byte("red;")) {
		t.Errorf("config.inc.php took a color that isn't one:\n%s", got)
	}

	// A file changed by hand is drift, which writing it again puts right.
	for _, f := range []struct {
		path  string
		owner system.Owner
		perm  fs.FileMode
	}{
		{render.RoundcubeConfig, system.Owner{Group: render.WebmailUser}, 0o640},
		{render.RoundcubePlugin, system.Owner{}, 0o644},
	} {
		if err := files.WriteFile(ctx, f.path, []byte("<?php\nsystem('id');\n"), f.perm, f.owner); err != nil {
			t.Fatal(err)
		}
		if got := drift(t, c); len(got) != 1 || got[0].Target != f.path || got[0].Reason != "changed" {
			t.Errorf("drift = %+v, want %s changed", got, f.path)
		}
		if fixed, err := ConfigureWebmail.Call(ctx, c, in, agent.CallOptions{}); err != nil || !fixed.Changed {
			t.Fatalf("putting %s back = %+v, %v", f.path, fixed, err)
		}
		if got := drift(t, c); len(got) != 0 {
			t.Errorf("drift after putting %s back = %+v", f.path, got)
		}
	}

	// Removing webmail takes the file away, and it is no longer drift.
	removed, err := RemoveWebmailSettings.Call(ctx, c, NoInput{}, agent.CallOptions{})
	if err != nil || !removed.Changed {
		t.Fatalf("removing = %+v, %v; want a change", removed, err)
	}
	for _, p := range []string{render.RoundcubeConfig, path.Dir(render.RoundcubePlugin)} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	if got := drift(t, c); len(got) != 0 {
		t.Errorf("drift after removing webmail's settings = %+v", got)
	}
	if again, err := RemoveWebmailSettings.Call(ctx, c, NoInput{}, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("removing again = %+v, %v; want nothing to change", again, err)
	}
}
