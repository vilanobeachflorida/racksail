package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// poolPanel is a panel's API as far as making a pool goes. It lets only its
// first admin in, whom the installer made unless the server was converted, and
// a change is still applying the first time it's asked about.
type poolPanel struct {
	converted bool
	password  string
	// refuse is the answer to making the pool, and failed how the change
	// that makes it ends; it is applied when both are empty.
	refuse, failed string
	// stuck is called each time it's asked about a change, which then never
	// ends.
	stuck func()
	disks string
	made  []string
	asked map[string]int
}

func (p *poolPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if r.Method == http.MethodPost {
		json.NewDecoder(r.Body).Decode(&body)
	}
	problem := func(status int, detail string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"detail":%q}`, detail)
	}
	what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1")
	switch what {
	case "GET /auth/setup":
		fmt.Fprintf(w, `{"required":%t}`, p.converted)
		return
	case "POST /auth/setup", "POST /auth/links/use":
		p.password, _ = body["password"].(string)
		way := "POST /auth/links/use rsi_once <nil>"
		if p.converted {
			way = "POST /auth/setup abcd-efgh admin"
		}
		if fmt.Sprintf("%s %v %v", what, body["code"], body["username"]) != way || len(p.password) < 10 {
			problem(http.StatusUnauthorized, "that isn't right")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "first", Path: "/", Secure: true, HttpOnly: true})
		fmt.Fprint(w, `{"signedIn":true}`)
		return
	}
	if c, err := r.Cookie("session"); err != nil || c.Value != "first" {
		problem(http.StatusUnauthorized, "sign in first")
		return
	}
	switch what {
	case "GET /modules/storage":
		fmt.Fprint(w, `{"id":"storage","state":"off"}`)
	case "POST /modules/storage/actions/turn_on":
		p.made = append(p.made, "storage")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"chg_module","state":"planned"}`)
	case "GET /storage/inventory":
		fmt.Fprintf(w, `{"disks":%s,"candidates":[]}`, p.disks)
	case "POST /storage/pools":
		if p.refuse != "" {
			problem(http.StatusConflict, p.refuse)
			return
		}
		spec, _ := json.Marshal(body["spec"])
		p.made = append(p.made, fmt.Sprintf("%v %s", body["confirm"], spec))
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"chg_pool","state":"applying"}`)
	case "GET /changesets/chg_module", "GET /changesets/chg_pool":
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		p.asked[id]++
		if p.stuck != nil {
			p.stuck()
		}
		switch {
		case p.asked[id] == 1 || p.stuck != nil:
			fmt.Fprintf(w, `{"id":%q,"state":"applying"}`, id)
		case id == "chg_pool" && p.failed != "":
			fmt.Fprintf(w, `{"id":%q,"state":"failed","error":%q}`, id, p.failed)
		default:
			fmt.Fprintf(w, `{"id":%q,"state":"applied"}`, id)
		}
	default:
		problem(http.StatusNotFound, what)
	}
}

// poolSudo stands in for the server's sudo, with the setup code of a converted
// server and the sign-in link its installer's admin gets.
const poolSudo = `#!/bin/sh
case "$*" in
"-n cat /var/lib/racksail/setup-code") echo abcd-efgh ;;
"-n racksail console reset-password admin")
	printf 'Open this link to choose a new password for admin. It works once, until 2026-12-22 19:30 UTC:\n\n  https://10.0.2.15:8443/activate#rsi_once\n' ;;
*) echo "sudo: $*: command not found" >&2; exit 1 ;;
esac
`

func TestCheckPool(t *testing.T) {
	const disks = `[{"name":"sda","serial":"racksail0","system":true,"available":false},{"name":"sdc","serial":"racksail2","available":true}]`
	check := func(ctx context.Context, p *poolPanel, mounted string, timeout time.Duration) (string, error) {
		installStubs(t, map[string]string{
			"ssh":     sshStub,
			"sudo":    poolSudo,
			"findmnt": "#!/bin/sh\n[ -n \"" + mounted + "\" ] && echo /dev/sdc\n",
			"lsblk":   "#!/bin/sh\nfor last; do :; done\n[ -n \"$last\" ] || { echo 'lsblk: : not a block device' >&2; exit 32; }\necho \"" + mounted + "\"\n",
		})
		p.asked = map[string]int{}
		if p.disks == "" {
			p.disks = disks
		}
		srv := httptest.NewTLSServer(p)
		defer srv.Close()
		file := filepath.Join(t.TempDir(), "panel-password")
		err := checkPool(ctx, SSH{Key: "unused", Port: 22, User: "admin"}, srv.URL, "racksail2", "btrfs", file, timeout, time.Millisecond)
		kept, _ := os.ReadFile(file)
		return strings.TrimSpace(string(kept)), err
	}

	const timeout = time.Minute
	for _, p := range []*poolPanel{{}, {converted: true}} {
		kept, err := check(t.Context(), p, "racksail2 btrfs", timeout)
		if err != nil {
			t.Errorf("converted %t: %v", p.converted, err)
		}
		if want := []string{"storage", `e2e {"disks":[{"serial":"racksail2"}],"layout":"single","name":"e2e","type":"btrfs"}`}; !slices.Equal(p.made, want) {
			t.Errorf("asked the panel for\n%s\nwant\n%s", strings.Join(p.made, "\n"), strings.Join(want, "\n"))
		}
		if kept != p.password {
			t.Errorf("the admin's password is %q, and %q was kept", p.password, kept)
		}
	}

	failures := []struct {
		name    string
		panel   *poolPanel
		mounted string
		want    string
	}{
		{"a disk the panel refuses", &poolPanel{refuse: "The disk racksail2 isn't in this server."}, "racksail2 btrfs", "making a pool on the disk racksail2: POST /storage/pools: 409 Conflict: {\"detail\":\"The disk racksail2 isn't in this server.\"}"},
		{"a pool that fails", &poolPanel{failed: "/dev/sdc holds no filesystem, not btrfs"}, "racksail2 btrfs", "the change is failed: /dev/sdc holds no filesystem, not btrfs"},
		{"a disk the panel doesn't list", &poolPanel{disks: `[{"name":"sda","serial":"racksail0"}]`}, "racksail2 btrfs", "the panel doesn't list the disk racksail2"},
		{"a disk the system takes", &poolPanel{disks: `[{"name":"sdc","serial":"racksail2","available":false}]`}, "racksail2 btrfs", "isn't free for a pool"},
		{"a pool that isn't mounted", &poolPanel{}, "", "the pool isn't mounted: exit status 32: lsblk: : not a block device"},
		{"a pool on another disk", &poolPanel{}, "racksail1 btrfs", `mounted from "racksail1 btrfs"`},
	}
	for _, tc := range failures {
		if _, err := check(t.Context(), tc.panel, tc.mounted, timeout); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s must fail with %q: %v", tc.name, tc.want, err)
		}
	}

	ctx, stop := context.WithCancel(t.Context())
	if _, err := check(ctx, &poolPanel{stuck: stop}, "racksail2 btrfs", timeout); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "turning the storage module on: ") {
		t.Errorf("waiting for a change that never ends = %v", err)
	}
	if _, err := check(t.Context(), &poolPanel{}, "racksail2 btrfs", 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("with no time for it = %v", err)
	}

	// Without its admin's word there is no way in.
	for converted, tries := range map[bool]map[string]string{
		true: {"echo 'sudo: a password is required' >&2; exit 1": "reading the setup code: exit status 1: sudo: a password is required"},
		false: {
			"echo 'sudo: a password is required' >&2; exit 1": "making a sign-in link for admin: exit status 1: sudo: a password is required",
			"echo 'The panel is still starting.'":             `there is no sign-in link in "The panel is still starting.\n"`,
			"echo 'https://10.0.2.15:8443/activate#rsi_old'":  "signing in with the link for admin: POST /auth/links/use: 401 Unauthorized",
		},
	} {
		srv := httptest.NewTLSServer(&poolPanel{converted: converted})
		defer srv.Close()
		for script, want := range tries {
			installStubs(t, map[string]string{"ssh": sshStub, "sudo": "#!/bin/sh\n" + script + "\n"})
			if _, err := signIn(t.Context(), SSH{User: "admin"}, srv.URL, "long enough"); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("converted %t, where sudo says %s: %v", converted, script, err)
			}
		}
	}
}
