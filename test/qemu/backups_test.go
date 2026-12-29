package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// backedUpOn runs checkBackups, or checkPoolBackups, on a stand-in of a server.
func backedUpOn(t *testing.T, p *appPanel, check func(context.Context, SSH, string, string, time.Duration, time.Duration) error) error {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl isn't installed")
	}
	installStubs(t, map[string]string{"ssh": trySSH, "sudo": trySudo})
	p.t, p.on = t, map[string]bool{}
	p.has = map[string]string{"22": "0.19.1"}
	srv := httptest.NewTLSServer(p)
	defer srv.Close()
	p.engine()
	return check(t.Context(), SSH{Key: "unused", Port: 22, User: "admin"}, srv.URL, filepath.Join(t.TempDir(), "panel-password"), time.Minute, time.Millisecond)
}

// What was backed up comes back, and on Btrfs so does what a restore
// replaced.
func TestCheckBackups(t *testing.T) {
	restored := []string{
		"turn on backups", `/backups/key/ceremony/cer_1/confirm {"key":"7G2K-QW9D"}`,
		`/backups/destinations {"scope":{"level":"server"},"spec":{"name":"trial","type":"local"}}`,
		`/backups/policies {"scope":{"level":"server"},"spec":{"destinations":["bkdest_1"],"frequency":"weekly","keep":{"last":3},"name":"trial","paused":true,"target":{"paths":["/srv/racksail/trial"]}}}`,
		"back up file 1", "back up file 2", "prune", "verify", "restore point1", "restore point2", alone("point2"),
	}
	for disk, more := range map[string][]string{
		"ext2/ext3": nil,
		"btrfs": {
			"back up file 3", "back up file 4", "restore point4 over what is there", "restore request:point4 over what is there",
			"turn on web", "turn on hosting", `open an account {"name":"Acme","slug":"acme"}`,
			`/hosting/plans {"scope":{"level":"server"},"spec":{"code":"trial","limits":{"hosting.disk":33554432},"name":"Trial"}}`,
			`/hosting/customers {"scope":{"id":"acct_acme","level":"account"},"spec":{"plan":"plan_1"}}`,
			`/web/sites {"scope":{"id":"acct_acme","level":"account"},"spec":{"name":"welcome","stack":"static"}}`,
			`change the plan {"spec":{"code":"trial","limits":{"hosting.disk":1073741824},"name":"Trial"}}`,
			`/web/sites {"scope":{"id":"acct_acme","level":"account"},"spec":{"name":"shop","source":{"type":"upload"},"stack":"php"}}`, "deploy Eins",
			`/backups/policies {"scope":{"level":"server"},"spec":{"destinations":["bkdest_1"],"frequency":"weekly","name":"acme","paused":true,"target":{"accounts":["acct_acme"]}}}`,
			"back up Willkommen", "restore site_1 from point5", "restore the site from point5 over what is there", "restore the site from request:point5 over what is there",
			"deploy Zwei", "take the shop back to point5",
		},
	} {
		p := &appPanel{toolServer: toolServer{disk: disk}}
		if err := backedUpOn(t, p, checkBackups); err != nil {
			t.Errorf("on %s: %v", disk, err)
		}
		p.wantDid(t, slices.Concat(restored, more)...)
	}
}

// A folder that lies directly on a pool goes to the pool and comes back the
// same way, and what lies beside it stays.
func TestCheckPoolBackups(t *testing.T) {
	p := &appPanel{toolServer: toolServer{disk: "btrfs"}}
	if err := backedUpOn(t, p, checkPoolBackups); err != nil {
		t.Error(err)
	}
	p.wantDid(t, "turn on backups", `/backups/key/ceremony/cer_1/confirm {"key":"7G2K-QW9D"}`,
		`/backups/destinations {"scope":{"level":"server"},"spec":{"local":{"path":"/mnt/racksail/e2e/backups"},"name":"trial","type":"local"}}`,
		`/backups/policies {"scope":{"level":"server"},"spec":{"destinations":["bkdest_1"],"frequency":"weekly","keep":{"last":3},"name":"trial","paused":true,"target":{"paths":["/mnt/racksail/e2e/trial"]}}}`,
		"back up file 1", "back up file 2", "prune", "verify", "restore point1", "restore point2", alone("point2"),
		"back up file 3", "back up file 4", "restore point4 over what is there", "restore request:point4 over what is there")
	for name, tc := range map[string]struct{ disk, broken, why, want string }{
		"another filesystem":       {"ext2/ext3", "", "", "it's on ext2/ext3, not on Btrfs"},
		"a restore that goes far":  {"btrfs", "restore beside", "file 7", "the folder beside it: it holds something else than what was backed up: -file 1 / +file 7"},
		"a restore that stays":     {"btrfs", "leave", "/mnt/racksail/e2e/.racksail-restore", "backups and restores left behind: /mnt/racksail/e2e/.racksail-restore"},
		"a folder read as it is":   {"btrfs", "log", "x", "backing up: it read the files as they are, not from snapshots"},
		"a restore that goes awry": {"btrfs", "replace with point", "file 5", "replacing what is there with the backup point4: it holds something else than what was backed up: -file 4 / +file 5"},
		"a list with a gap":        {"btrfs", "list subvolumes", "btrfs lists [256, 257] and the agent [256]", "the agent lists other subvolumes than there are: btrfs lists [256, 257] and the agent [256]"},
	} {
		p := &appPanel{broken: map[string]string{tc.broken + " 0.19.1": tc.why}, toolServer: toolServer{disk: tc.disk}}
		if err := backedUpOn(t, p, checkPoolBackups); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, not %s", name, err, tc.want)
		}
	}
}

func TestBackupsThatComeBackWrong(t *testing.T) {
	defer func(wait time.Duration) { shopWait = wait }(shopWait)
	shopWait = 3 * time.Second
	for name, tc := range map[string]struct{ broken, why, want string }{
		"a backup that fails":                      {"back up file 1", "no route to the repository", "backing up: its job failed: no route to the repository"},
		"a restore that replaces too little":       {"replace with point", "something else", "replacing what is there with the backup point4: it holds something else than what was backed up: -file 4 / +something else"},
		"a restore without a snapshot":             {"snapshot", "x", "the panel doesn't say where what a restore replaced is"},
		"a snapshot that lacks something":          {"replace with request:point", "file 4", "putting back what a restore replaced from request:point4: it holds something else than what was backed up: -something else / +file 4"},
		"an account that isn't held to its quota":  {"fit", "fits", "with an account's site: with a plan of 32 MB of disk space, writing 48 MB into its site fits"},
		"a quota that can't be changed":            {"fit", "doesn't fit", "with an account's site: with a plan of 1024 MB of disk space, writing 48 MB into its site doesn't fit"},
		"a site elsewhere":                         {"site", "/srv/www/welcome", `with an account's site: the panel says that its site is in "/srv/www/welcome"`},
		"a site read as it is":                     {"read", "x", "with an account's site: backing it up: it read the files as they are, not from snapshots"},
		"a site that comes back otherwise":         {"come back as a site", "Hallo", "with an account's site: restoring its site: it holds something else than what was backed up: -Willkommen / +Hallo"},
		"a restored site that goes on as it was":   {"visit another", "r2", `with an account's site: the site that is deployed: once it is restored: visitors get "200 ZWEI", not "200 EINS"`},
		"a restored site the panel has wrong":      {"have another live", "r2", "with an account's site: the site that is deployed: once it is restored, the panel has the release r2 live, not r1"},
		"snapshots that stay":                      {"leave", "/.snapshots/racksail/bkrun_1a2b_server", "backups and restores left behind: /.snapshots/racksail/bkrun_1a2b_server"},
		"subvolumes that aren't as the agent says": {"list subvolumes", "/srv/racksail: btrfs has 258 as the Subvolume ID, and the agent 259", "the agent lists other subvolumes than there are: /srv/racksail: btrfs has 258 "},
		"an agent that doesn't answer":             {"ask for subvolumes", "exit status 7", "asking the agent which subvolumes there are: exit status 22: exit status 7"},
	} {
		p := &appPanel{broken: map[string]string{tc.broken + " 0.19.1": tc.why}, toolServer: toolServer{disk: "btrfs"}}
		if err := backedUpOn(t, p, checkBackups); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("%s: %v, not %s", name, err, tc.want)
		}
	}
}

// The scripts do what they say with the tools a server has, but for giving
// files to other users and making subvolumes, which not everyone may.
func TestTheFolderThatIsBackedUp(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the scripts are for the tools of a Linux server")
	}
	t.Setenv("TZ", "UTC")
	installStubs(t, map[string]string{"chown": "#!/bin/sh\nexit 0\n", "btrfs": "#!/bin/sh\nmkdir \"$3\"\n"})
	root := t.TempDir()
	folder := root + trialFolder
	run := func(script string, args ...string) string {
		t.Helper()
		cmd := exec.Command("sh", append([]string{"-s", "--"}, args...)...)
		cmd.Stdin = strings.NewReader(strings.NewReplacer(" /.snapshots", " "+root+"/.snapshots", " /mnt", " "+root+"/mnt", "\t/srv", "\t"+root+"/srv", " /var/lib", " "+root+"/var/lib").Replace(script))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", title(script), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	films := func() string {
		t.Helper()
		var names []string
		entries, err := os.ReadDir(filepath.Join(folder, "Filme"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return strings.Join(names, ", ")
	}
	reads := func(want string) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(folder, trialFile)); string(got) != want {
			t.Errorf("the file that comes back alone holds %q, %v, not %q", got, err, want)
		}
	}

	held := map[string]string{}
	for i, want := range []string{"Film-1", "Film-1, Film.[1080p] 2", "Film-3, Film.[1080p] 2"} {
		n := string(rune('1' + i))
		if on := run(fillScript, n, folder); on == "" || strings.ContainsAny(on, " \n") {
			t.Errorf("the folder is on %q", on)
		}
		if got := films(); got != want {
			t.Errorf("after filling it %s times, the films are %s, not %s", n, got, want)
		}
		reads("So war es beim " + n + ". Mal.\n")
		info, err := os.Stat(filepath.Join(folder, "Fotos", n+".raw"))
		if want := time.Date(2019, time.March, i+1, 12, 34, 56, 789012345, time.UTC); err != nil || info.Size() != 20<<20 || !info.ModTime().Equal(want) {
			t.Errorf("photo %s = %+v, %v", n, info, err)
		}
		held[n] = run(holdsScript, folder)
		if again := run(holdsScript, folder); again != held[n] {
			t.Errorf("listing the folder twice differs: %s", differ(held[n], again))
		}
	}
	if differs(held["2"], held["3"]) == nil {
		t.Error("the folder is the same after it was filled again")
	}
	for _, line := range []string{`\nd 2770 \S+ \S+ \./Fotos/`, `\nd 2750 \S+ \S+ \./Filme/Film-3 `, `\nf 640 \S+ \S+ \./journal `,
		`\nf 644 \S+ 2019-03-03\+12:34:56\.789012345\d* \./Fotos/3\.raw `, `\nl \S+ \S+ \S+ \./latest ` + regexp.QuoteMeta(trialFile) + `\n`, `\n\./journal user\.note b'gelesen 3'$`} {
		if !regexp.MustCompile(line).MatchString(held["3"]) {
			t.Errorf("the folder's list has no %q:\n%s", line, held["3"])
		}
	}

	// The file's folder goes with it. Once both are back, nothing differs
	// but when folders changed, not even the order of the list.
	lost := filepath.Join(folder, trialFile)
	was, err := os.Stat(lost)
	if err != nil {
		t.Fatal(err)
	}
	run(loseScript, folder)
	if _, err := os.Stat(filepath.Dir(lost)); !os.IsNotExist(err) {
		t.Errorf("the folder of the lost file: %v", err)
	}
	if films() != "Film-3, Film.[1080p] 2" {
		t.Errorf("the films left are %s", films())
	}
	for line := range strings.Lines(folderTime.ReplaceAllString(held["3"], "$1")) {
		kind, timed := line[:2], strings.Contains(line, "+")
		if kind == "d " && timed || (kind == "f " || kind == "l ") && !timed {
			t.Errorf("without the times of folders, the list has %q", line)
		}
	}
	untimed := func(holds string) string { return folderTime.ReplaceAllString(holds, "$1") }
	if differs(untimed(held["3"]), untimed(run(holdsScript, folder))) == nil {
		t.Error("the folder is the same without the file")
	}
	if err := errors.Join(os.Mkdir(filepath.Dir(lost), 0o700), os.Chmod(filepath.Dir(lost), 0o770|fs.ModeSetgid),
		os.WriteFile(lost, []byte("So war es beim 3. Mal.\n"), 0o600), os.Chmod(lost, 0o644), os.Chtimes(lost, was.ModTime(), was.ModTime())); err != nil {
		t.Fatal(err)
	}
	back := run(holdsScript, folder)
	if err := differs(untimed(held["3"]), untimed(back)); err != nil {
		t.Errorf("once the file is back: %v", err)
	}
	if back == held["3"] {
		t.Error("losing the file and bringing it back changed no folder")
	}

	before := run(holdsScript, folder)
	run(changeScript, folder)
	reads("Nicht so.\n")
	if differs(before, run(holdsScript, folder)) == nil {
		t.Error("the folder is the same after it was changed")
	}
	run(emptyScript, folder)
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("the lost folder: %v", err)
	}

	if left := run(leftScript); left != "" {
		t.Errorf("without backups, %q is left of them", left)
	}
	var want []string
	for _, p := range []string{"/.snapshots/racksail/bkrun_1a2b_server", "/mnt/racksail/e2e/.snapshots/racksail/bkrun_1a2b_server", "/srv/racksail/.racksail-restore",
		"/mnt/racksail/e2e/.racksail-restore", "/var/lib/racksail/backups/staging/restore-1a2b"} {
		if err := os.MkdirAll(root+p, 0o755); err != nil {
			t.Fatal(err)
		}
		want = append(want, root+p)
	}
	if left := run(leftScript); left != strings.Join(want, "\n") {
		t.Errorf("%q is left of backups, not %q", left, want)
	}
}

// The account's scripts write its site, and say whether more fits.
func TestTheSiteThatIsBackedUp(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the scripts are for the tools of a Linux server")
	}
	t.Setenv("TZ", "UTC")
	installStubs(t, map[string]string{"chown": "#!/bin/sh\nexit 0\n"})
	site := t.TempDir()
	run := func(script string, args ...string) string {
		t.Helper()
		cmd := exec.Command("sh", append([]string{"-s", "--"}, args...)...)
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", title(script), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(pageScript, "acme", site, "Willkommen")
	first := run(holdsScript, site)
	for _, line := range []string{`(?m)^f 640 \S+ \S+ \./index\.html `, `(?m)^d 2750 \S+ \S+ \./über uns `, `(?m)^f 600 \S+ \S+ \./über uns/team\.html `} {
		if !regexp.MustCompile(line).MatchString(first) {
			t.Errorf("the site's list has no %q:\n%s", line, first)
		}
	}
	if got, err := os.ReadFile(filepath.Join(site, "über uns", "team.html")); string(got) != "Willkommen\n" {
		t.Errorf("a page reads %q, %v", got, err)
	}
	if said := run(muchScript, site); said != "fits" {
		t.Errorf("48 MB %s on a disk with room", said)
	}
	installStubs(t, map[string]string{"head": "#!/bin/sh\necho 'head: error writing standard output: Disk quota exceeded' >&2\nexit 1\n"})
	if said := run(muchScript, site); said != "doesn't fit" {
		t.Errorf("48 MB %s where the quota is used up", said)
	}
	if _, err := os.Stat(filepath.Join(site, "much")); !os.IsNotExist(err) {
		t.Errorf("what was written to fill the site: %v", err)
	}
	run(pageScript, "acme", site, "Bis bald")
	if differs(first, run(holdsScript, site)) == nil {
		t.Error("the site is the same after its pages changed")
	}
}

// The agent's list of subvolumes is compared with btrfs's, in which one may
// look like two, and with what btrfs says of each.
func TestTheSubvolumesTheAgentLists(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("the script needs Python")
	}
	// The path of a socket has to be short.
	dir, err := os.MkdirTemp("/tmp", "rse")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "agent.sock")
	folder := t.TempDir()
	odd := filepath.Join(folder, "odd\nID 999999 gen 7 top level 5 path @srv")
	t.Setenv("FOLDER", folder)
	t.Setenv("ODD", odd)
	installStubs(t, map[string]string{
		"btrfs": `#!/bin/sh
says() { printf '%s\n\tName: \t\t\t%s\n\tUUID: \t\t\t%s\n\tParent UUID: \t\t%s\n\tReceived UUID: \t\t-\n\tCreation time: \t\t%s +0000\n\tSubvolume ID: \t\t%s\n\tFlags: \t\t\t%s\n\tSend time: \t\t-\n' "$@"; }
case "$2 $4" in
"create "*) mkdir "$3" ;;
"delete $ODD") rmdir "$3" "$4" ;;
"list $FOLDER") printf 'ID 256 gen 41 top level 5 path @\nID 270 gen 58 top level 256 path trial/%s\nID 271 gen 58 top level 270 path x\n' "${ODD##*/}" ;;
"show /") says @ @ 11111111-0000-0000-0000-000000000256 - "2026-12-22 18:00:07" 256 - ;;
"show $ODD") says "trial/${ODD##*/}" "${ODD##*/}" 11111111-0000-0000-0000-000000000270 - "2026-12-22 19:00:00" 270 - ;;
"show $ODD/in it") says x "in it" 11111111-0000-0000-0000-000000000271 11111111-0000-0000-0000-000000000256 "2026-12-22 19:00:01" 271 readonly ;;
*) echo "nothing is at $4" >&2; exit 1 ;;
esac
`,
	})
	type subvolume struct {
		ID         int    `json:"id"`
		Path       string `json:"path"`
		UUID       string `json:"uuid"`
		ParentUUID string `json:"parentUuid,omitempty"`
		ReadOnly   bool   `json:"readOnly"`
		CreatedAt  string `json:"createdAt"`
	}
	var listed atomic.Pointer[[]subvolume]
	agent := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Mount string }
		err := json.NewDecoder(r.Body).Decode(&in)
		if err != nil || r.Method+" "+r.URL.Path != "POST /v1/ops/ListSubvolumes" || r.Header.Get("Content-Type") != "application/json" || in.Mount != folder || *listed.Load() == nil {
			http.Error(w, fmt.Sprintf("no answer to %s %s for %q, %v", r.Method, r.URL.Path, in.Mount, err), http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"subvolumes": listed.Load()}); err != nil {
			t.Error(err)
		}
	}))
	agent.Listener.Close()
	if agent.Listener, err = net.Listen("unix", socket); err != nil {
		t.Fatal(err)
	}
	agent.Start()
	defer agent.Close()
	compare := func(change func([]subvolume) []subvolume) (string, error) {
		t.Helper()
		svs := []subvolume{
			{ID: 256, Path: "/", UUID: "11111111-0000-0000-0000-000000000256", CreatedAt: "2026-12-22T18:00:07.123456789Z"},
			{ID: 270, Path: odd, UUID: "11111111-0000-0000-0000-000000000270", CreatedAt: "2026-12-22T19:00:00Z"},
			{ID: 271, Path: odd + "/in it", UUID: "11111111-0000-0000-0000-000000000271", ParentUUID: "11111111-0000-0000-0000-000000000256", ReadOnly: true, CreatedAt: "2026-12-22T19:00:01.5Z"},
		}
		if change != nil {
			svs = change(svs)
		}
		listed.Store(&svs)
		cmd := exec.Command("sh", "-s", "--", folder, socket)
		cmd.Stdin = strings.NewReader(subvolumesScript)
		out, err := cmd.CombinedOutput()
		if left, lerr := os.ReadDir(folder); lerr != nil || len(left) > 0 {
			t.Errorf("%v is left of the subvolumes it made, %v", left, lerr)
		}
		return strings.TrimSpace(string(out)), err
	}
	for name, tc := range map[string]struct {
		change func([]subvolume) []subvolume
		want   string
	}{
		"as they are": {},
		"one missing": {func(svs []subvolume) []subvolume { return svs[:2] }, "btrfs lists [256, 270, 271] and the agent [256, 270]"},
		"one made up": {func(svs []subvolume) []subvolume {
			return append(svs, subvolume{ID: 999999, Path: "/", UUID: svs[0].UUID, CreatedAt: svs[0].CreatedAt})
		}, "btrfs lists [256, 270, 271] and the agent [256, 270, 271, 999999]\n/: btrfs has 256 as the Subvolume ID, and the agent 999999"},
		"otherwise": {func(svs []subvolume) []subvolume {
			svs[0].ReadOnly, svs[0].ParentUUID, svs[0].CreatedAt = true, svs[1].UUID, "2026-12-22T18:00:08Z"
			return svs
		}, "/: btrfs has - as the Parent UUID, and the agent 11111111-0000-0000-0000-000000000270\n" +
			"/: btrfs has 2026-12-22 18:00:07 +0000 as the Creation time, and the agent 2026-12-22 18:00:08 +0000\n/: btrfs has - as the Flags, and the agent readonly"},
	} {
		if said, err := compare(tc.change); err != nil || said != tc.want {
			t.Errorf("%s: %q, %v, not %q", name, said, err, tc.want)
		}
	}
	if said, err := compare(func(svs []subvolume) []subvolume { svs[0].Path = "/none"; return svs }); err == nil || !strings.Contains(said, "nothing is at /none") {
		t.Errorf("a path where nothing is: %q, %v", said, err)
	}
	if said, err := compare(func([]subvolume) []subvolume { return nil }); err == nil || !strings.HasPrefix(said, "it answered with 400: no answer to POST /v1/ops/ListSubvolumes") {
		t.Errorf("an agent that refuses: %q, %v", said, err)
	}
}

func TestBackupsFlag(t *testing.T) {
	c, err := parseFlags([]string{"-iso", "racksail-1.2.3-amd64.iso", "-backups"})
	if err != nil || !c.Backups {
		t.Errorf("-backups = %+v, %v", c.Backups, err)
	}
	for args, want := range map[string]string{
		"-usb-image racksail-1.2.3-amd64-usb.img.xz -backups":            "-site-mail, -backups, -kernel-errors",
		"-iso racksail-1.2.3-amd64.iso -backups -app catalog/apps/notes": "it doesn't go with -site-mail, -backups, -assistant-terminal or -power",
	} {
		if _, err := parseFlags(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q must fail with %q: %v", args, want, err)
		}
	}
}
