package main

import (
	"strings"
	"testing"
	"time"
)

func TestCheckBans(t *testing.T) {
	const guesses = `"guesses":[401,401,401,401,401,401,401,401,401,401]`
	const cut = guesses + `,"panel":"silent","ssh":"silent","new":"silent","own":"answered","lifted":"answered"`
	check := func(t *testing.T, says string) error {
		t.Helper()
		installStubs(t, map[string]string{"ssh": sshStub, "sudo": "#!/bin/sh\n" +
			`[ "$*" = "sh -s --" ] && grep -q '"/api/v1/auth/sign-in"' || { echo "sudo: $*" >&2; exit 1; }` + "\n" + says})
		return checkBans(t.Context(), SSH{Key: "unused", Port: 22, User: "admin"}, time.Minute)
	}
	if err := check(t, "echo 'Warning: something else' >&2\necho '{"+cut+"}'\n"); err != nil {
		t.Errorf("a ban that does all it should: %v", err)
	}
	for name, c := range map[string]struct{ says, want string }{
		"no ban": {"echo 'the firewall bans nobody after the answers [401]' >&2; exit 1\n",
			"guessing passwords at the panel: exit status 1: the firewall bans nobody after the answers [401]"},
		"no fate": {"echo done\n", "guessing passwords at the panel: invalid character"},
		"a panel that lets someone in": {"echo '{" + strings.Replace(cut, "401", "200", 1) + "}'\n",
			"the panel answered ten wrong passwords with [200 401"},
		"fewer guesses": {"echo '{" + strings.Replace(cut, "401,", "", 1) + "}'\n", "the panel answered ten wrong passwords with [401"},
		"guesses that go on": {"echo '{" + strings.Replace(cut, `"panel":"silent"`, `"panel":"answered"`, 1) + "}'\n",
			`once the firewall bans an address: the connection the passwords were guessed over is "answered", not silent`},
		"another connection that goes on": {"echo '{" + strings.Replace(cut, `"ssh":"silent"`, `"ssh":"answered"`, 1) + "}'\n",
			`another connection that was open is "answered", not silent`},
		"a new connection": {"echo '{" + strings.Replace(cut, `"new":"silent"`, `"new":"answered"`, 1) + "}'\n",
			`a new connection is "answered", not silent`},
		"the server's own cut off": {"echo '{" + strings.Replace(cut, `"own":"answered"`, `"own":"silent"`, 1) + "}'\n",
			`a connection the server had opened itself is "silent", not answered`},
		"a ban that stays": {"echo '{" + strings.Replace(cut, `"lifted":"answered"`, `"lifted":"silent"`, 1) + "}'\n",
			`a connection once the ban was lifted is "silent", not answered`},
	} {
		if err := check(t, c.says); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s must fail with %q: %v", name, c.want, err)
		}
	}
}

func TestBansFlag(t *testing.T) {
	c, err := parseFlags([]string{"-cloud-image", "a.qcow2", "-binary", "racksail", "-bans"})
	if err != nil || !c.Bans {
		t.Errorf("bans config = %+v, %v", c, err)
	}
	for args, want := range map[string]string{
		"-iso a.iso -bans":          "-bans needs -cloud-image",
		"-usb-image a.img.xz -bans": "goes with none of -iso, -cloud-image, -binary, -deb, -upgrade-from, -pool, -parity, -site-mail, -backups, -kernel-errors, -bans",
		"-cloud-image a.qcow2 -binary racksail -lose-server -bans": "-lose-server sets its servers up itself",
	} {
		if _, err := parseFlags(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q must fail with %q: %v", args, want, err)
		}
	}
}
