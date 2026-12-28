package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// parityPanel is a panel's API as far as making a parity pool, repairing it
// and building its parity from scratch go. What the server's tools did is in
// the files of state: the pool's page shows it once the panel looked at the
// pool, as a change of its settings and the end of a repair have it do.
type parityPanel struct {
	state string
	// disk is the data disk the page lists the damaged file on, lost says
	// the repair couldn't give it back, and quiet that the page doesn't say
	// SnapRAID can't read its list of the pool's files. oneDisk says the
	// panel leaves the pool's folders on one disk each, and again that it
	// mounts the pool again. brings is what a restore brings back, when that
	// isn't what was backed up, leaves what it leaves behind, and fails why
	// it fails. mute says that the page doesn't say how far a sync is.
	disk                        string
	lost, quiet, oneDisk, again bool
	mute                        bool
	brings, leaves, fails       string

	made      []string
	shares    []any
	page      string
	repairs   int
	builds    int
	jobAsked  int
	repaired  bool
	failRead  bool
	pageReads int
	backup    string
}

func (p *parityPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		json.NewDecoder(r.Body).Decode(&body)
	}
	problem := func(status int, code, detail string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"code":%q,"detail":%q}`, code, detail)
	}
	what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1")
	switch what {
	case "GET /auth/setup":
		fmt.Fprint(w, `{"required":true}`)
		return
	case "POST /auth/setup":
		if body["code"] != "abcd-efgh" {
			problem(http.StatusUnauthorized, "auth.bad_code", "that isn't right")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "first", Path: "/", Secure: true, HttpOnly: true})
		fmt.Fprint(w, `{"signedIn":true}`)
		return
	}
	if c, err := r.Cookie("session"); err != nil || c.Value != "first" {
		problem(http.StatusUnauthorized, "auth.required", "sign in first")
		return
	}
	switch what {
	case "GET /modules/storage":
		fmt.Fprint(w, `{"id":"storage","state":"off"}`)
	case "POST /modules/storage/actions/turn_on":
		p.made = append(p.made, "storage")
		fmt.Fprint(w, `{"id":"chg_module","state":"planned"}`)
	case "GET /storage/inventory":
		fmt.Fprint(w, `{"disks":[{"serial":"racksail0","available":false},{"serial":"racksail1","available":true},{"serial":"racksail2","available":true},{"serial":"racksail3","available":true}]}`)
	case "POST /storage/pools":
		spec, _ := json.Marshal(body["spec"])
		p.made = append(p.made, fmt.Sprintf("%v %s", body["confirm"], spec))
		fmt.Fprint(w, `{"id":"chg_pool","state":"applying","changes":[{"op":"create","kind":"storage.pool","id":"pool_1"}]}`)
	case "PUT /storage/pools/pool_1":
		spec, _ := body["spec"].(map[string]any)
		p.shares = append(p.shares, spec["scrubPercent"])
		p.page = p.look()
		if !p.oneDisk {
			os.Remove(filepath.Join(p.state, "one-disk"))
		}
		if p.again {
			os.WriteFile(filepath.Join(p.state, "mergerfs"), []byte("4343\n"), 0o644)
		}
		fmt.Fprint(w, `{"id":"chg_put","state":"applying"}`)
	case "POST /storage/pools/pool_1/actions/repair":
		if !strings.Contains(p.page, `"damaged"`) {
			problem(http.StatusConflict, "storage.no_damage", "SnapRAID knows of no damaged blocks in the pool array, so there is nothing to repair.")
			return
		}
		p.repairs++
		p.jobAsked, p.repaired = 0, false
		fmt.Fprint(w, `{"id":"chg_repair","state":"planned"}`)
	case "POST /storage/pools/pool_1/actions/build_parity":
		if body["confirm"] != "array" {
			problem(http.StatusUnprocessableEntity, "storage.confirm_mismatch", "Type array to confirm.")
			return
		}
		p.builds++
		p.repaired = false
		for _, slot := range []string{"disk1", "disk2", "parity1"} {
			os.Remove(contentFile(p.state, slot))
		}
		os.Remove(filepath.Join(p.state, "unreadable"))
		os.WriteFile(filepath.Join(p.state, "building"), nil, 0o644)
		p.page = p.look()
		fmt.Fprint(w, `{"id":"chg_build","state":"planned"}`)
	case "GET /changesets/chg_module", "GET /changesets/chg_pool", "GET /changesets/chg_put", "GET /changesets/chg_build":
		fmt.Fprintf(w, `{"id":%q,"state":"applied"}`, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
	case "GET /changesets/chg_repair":
		fmt.Fprint(w, `{"id":"chg_repair","state":"applied","changes":[{"op":"action","kind":"storage.pool","id":"pool_1","output":{"job":"job_repair"}}]}`)
	case "GET /jobs/job_repair":
		if p.jobAsked++; p.jobAsked == 1 {
			fmt.Fprint(w, `{"id":"job_repair","state":"running","progress":{"message":"Repairing"}}`)
			return
		}
		if !p.repaired {
			p.repaired = true
			if !p.lost {
				os.Remove(filepath.Join(p.state, "damaged"))
				os.Remove(filepath.Join(p.state, "scrubbed"))
			}
			p.page = p.look()
		}
		fmt.Fprint(w, `{"id":"job_repair","state":"succeeded","progress":{"message":"Repaired 1 file, rewriting 1 block from parity."}}`)
	case "GET /storage/pools/pool_1":
		if p.pageReads++; p.failRead && p.pageReads == 2 {
			problem(http.StatusServiceUnavailable, "", "not now")
			return
		}
		share := any(8)
		if len(p.shares) > 0 {
			share = p.shares[len(p.shares)-1]
		}
		if p.page == "" || strings.Contains(p.page, `"running"`) {
			// The panel looks at a pool again by itself while a run goes on.
			p.page = p.look()
		}
		fmt.Fprintf(w, `{"id":"pool_1","spec":{"name":"array","type":"parity","scrubPercent":%v},"status":%s}`, share, p.page)
	case "GET /modules/backups":
		fmt.Fprint(w, `{"id":"backups","state":"off"}`)
	case "POST /modules/backups/actions/turn_on":
		p.made = append(p.made, "backups")
		fmt.Fprint(w, `{"id":"chg_backups","state":"planned"}`)
	case "POST /backups/key/ceremony":
		fmt.Fprint(w, `{"ceremony":"cer_1","key":"7G2K-QW9D"}`)
	case "POST /backups/key/ceremony/cer_1/confirm", "POST /backups/destinations", "POST /backups/policies", "POST /backups/restores":
		kind := path.Base(r.URL.Path)
		if kind == "restores" {
			p.restore()
		}
		sent, _ := json.Marshal(body)
		p.made = append(p.made, kind+" "+string(sent))
		fmt.Fprintf(w, `{"id":"chg_%s","state":"applying","changes":[{"op":"create","id":"%s_1"}]}`, kind, kind)
	case "GET /changesets/chg_backups", "GET /changesets/chg_confirm", "GET /changesets/chg_destinations", "GET /changesets/chg_policies", "GET /changesets/chg_restores":
		fmt.Fprint(w, `{"id":"chg_done","state":"applied"}`)
	case "POST /backups/policies/policies_1/actions/run":
		films, _ := os.ReadFile(filepath.Join(p.state, "films"))
		p.backup = string(films)
		fmt.Fprint(w, `{"id":"chg_run","state":"applied","changes":[{"op":"action","id":"policies_1","output":{"job":"job_run"}}]}`)
	case "GET /changesets/chg_run":
		fmt.Fprint(w, `{"id":"chg_run","state":"applied","changes":[{"op":"action","id":"policies_1","output":{"job":"job_run"}}]}`)
	case "GET /jobs/job_run":
		fmt.Fprint(w, `{"id":"job_run","state":"succeeded"}`)
	case "GET /backups/points":
		fmt.Fprint(w, `{"points":[{"id":"backup:1"}]}`)
	case "GET /backups/restores/restores_1":
		if p.fails != "" {
			fmt.Fprintf(w, `{"id":"restores_1","status":{"state":"failed","error":%q}}`, p.fails)
			return
		}
		fmt.Fprint(w, `{"id":"restores_1","status":{"state":"done"}}`)
	default:
		problem(http.StatusNotFound, "", what)
	}
}

// restore brings the pool's folder back.
func (p *parityPanel) restore() {
	brings := p.brings
	if brings == "" {
		brings = p.backup
	}
	os.WriteFile(filepath.Join(p.state, "films"), []byte(brings), 0o644)
	os.WriteFile(filepath.Join(p.state, "left"), []byte(p.leaves), 0o644)
}

// look is what the panel finds of the pool, for its page.
func (p *parityPanel) look() string {
	is := func(name string) bool {
		_, err := os.Stat(filepath.Join(p.state, name))
		return err == nil
	}
	file := fmt.Sprintf(`{"count":1,"files":[{"disk":%q,"path":"e2e/damaged.bin"}]}`, p.disk)
	switch {
	case is("syncing") && p.mute:
		return `{"health":"healthy","parityBuilt":true,"parity":{"sync":"running","synced":false,"errors":0,"repair":"missing"}}`
	case is("syncing"):
		return `{"health":"healthy","parityBuilt":true,"parity":{"sync":"running","synced":false,"errors":0,"repair":"missing","progress":{"run":"sync","percent":3}}}`
	case is("building"):
		return `{"health":"healthy","parityBuilt":false,"parity":{"building":true,"errors":0,"repair":"missing"}}`
	case is("unreadable") && !p.quiet:
		return `{"health":"degraded","problems":["parity_unreadable"],"parityBuilt":true,"parity":{"unreadable":true,"errors":0,"repair":"idle"}}`
	case p.repaired && p.lost:
		return `{"health":"degraded","problems":["parity_errors"],"parityBuilt":true,"parity":{"synced":true,"errors":1,"repair":"idle","damaged":{"blocks":1,"files":` + file + `},"repaired":{"fixed":0,"left":1,"recovered":{"count":0},"unrecoverable":` + file + `}}}`
	case is("scrubbed"):
		return `{"health":"degraded","problems":["parity_errors"],"parityBuilt":true,"parity":{"synced":true,"errors":1,"repair":"missing","damaged":{"blocks":1,"files":` + file + `}}}`
	case p.repaired:
		return `{"health":"healthy","parityBuilt":true,"parity":{"synced":true,"errors":0,"repair":"idle","damaged":{"blocks":0,"files":{"count":0}},"repaired":{"fixed":1,"left":0,"recovered":` + file + `,"unrecoverable":{"count":0}}}}`
	}
	return `{"health":"healthy","parityBuilt":true,"parity":{"synced":true,"errors":0,"repair":"missing"}}`
}

// contentFile is where the stand-in of a server keeps the copy of SnapRAID's
// list that is on one of the pool's disks.
func contentFile(state, slot string) string {
	return filepath.Join(state, "mnt/racksail/array."+slot, ".snapraid.content")
}

// wholeList stands in for SnapRAID's list of the pool's files.
const wholeList = "SNAPCNT3 the files of the pool array, and where their blocks are"

// paritySudo stands in for the server's sudo, which keeps in $STATE what it
// did: the file reads back as it was written unless it is damaged, and the
// copies of SnapRAID's list are files there. The sync goes on with a copy
// that is whole, unless $STUCK has it end with the first it finds, writes
// all of them, and fails when there are only damaged ones.
const paritySudo = `#!/bin/sh
whole=` + wholeHash + `
bad=` + badHash + `
list='` + wholeList + `'
sync() {
	echo started >>"$STATE/synced"
	found= good=
	for slot in disk1 disk2 parity1; do
		f="$STATE/mnt/racksail/array.$slot/.snapraid.content"
		[ -e "$f" ] || continue
		found=1
		if [ "$(cat "$f")" = "$list" ]; then good=1; fi
		[ -z "$STUCK" ] || break
	done
	if [ -n "$found" ] && [ -z "$good" ]; then
		touch "$STATE/unreadable"
		echo "Job for racksail-snapraid-array-sync.service failed." >&2
		exit 1
	fi
	for slot in disk1 disk2 parity1; do
		printf %s "$list" >"$STATE/mnt/racksail/array.$slot/.snapraid.content"
	done
	rm -f "$STATE/building"
}
case "$*" in
"sh -s --")
	case "$(cat)" in
	"# Stops the pool's sync on its way."*) touch "$STATE/syncing"; echo '{"run":"sync","percent":3}' ;;
	"# Has the stopped sync go on."*) rm "$STATE/syncing" ;;
	"# Keeps the pool's folders on one disk."*) touch "$STATE/one-disk"; echo 4242 >"$STATE/mergerfs"; cat "$STATE/mergerfs" ;;
	"# Tells the pool's mergerfs from another."*) cat "$STATE/mergerfs" ;;
	"# Fills one of the pool's disks."*) if [ -e "$STATE/one-disk" ]; then echo "a folder whose disk is full takes no files:"; exit 1; fi ;;
	"# Fills a folder of the pool."*) echo "a film" >"$STATE/films" ;;
	"# Lists what is in that folder of the pool."*) cat "$STATE/films" ;;
	"# Loses that folder of the pool, and leaves the staging little room."*) rm "$STATE/films"; touch "$STATE/little-room" ;;
	"# Lists what a restore to the pool left behind."*) cat "$STATE/left"; rm "$STATE/little-room" ;;
	*) echo "not a script of the check" >&2; exit 1 ;;
	esac ;;
"-n sed -n s/^content //p /etc/snapraid/racksail-array.conf")
	for slot in disk1 disk2 parity1; do echo "/mnt/racksail/array.$slot/.snapraid.content"; done ;;
"-n sh -c "*" flip /mnt/racksail/array."*)
	script=$4
	shift 5
	for f; do
		set -- "$@" "$STATE$f"
		shift
	done
	sh -c "$script" flip "$@" ;;
"-n sha256sum /mnt/racksail/array."*"/.snapraid.content "*)
	shift 2
	for f; do echo "$(od -An -v -tx1 "$STATE$f" | tr -d ' \n' | cut -c1-64)  $f"; done ;;
"-n cat /var/lib/racksail/setup-code") echo abcd-efgh ;;
"-n mkdir -p /mnt/racksail/array/e2e") ;;
"-n dd if=/dev/urandom of=/mnt/racksail/array/e2e/damaged.bin bs=256K count=8 status=none") touch "$STATE/written" ;;
"-n systemctl start racksail-snapraid-array-sync.service") sync ;;
"-n sh -c ls -d /mnt/racksail/array.disk*/e2e/damaged.bin") echo /mnt/racksail/array.disk2/e2e/damaged.bin ;;
"-n touch -r /mnt/racksail/array.disk2/e2e/damaged.bin /tmp/racksail-e2e-times") ;;
"-n dd if=/dev/urandom of=/mnt/racksail/array.disk2/e2e/damaged.bin bs=64 count=1 seek=4700 conv=notrunc status=none") touch "$STATE/damaged" ;;
"-n touch -r /tmp/racksail-e2e-times /mnt/racksail/array.disk2/e2e/damaged.bin") ;;
"-n racksail parity-run --lock array -- scrub -p new") touch "$STATE/scrubbed"; echo "SnapRAID found 1 damaged block." >&2; exit 1 ;;
"-n sha256sum "*)
	if [ -e "$STATE/damaged" ]; then echo "$bad  $3"; else echo "$whole  $3"; fi ;;
*) echo "sudo: $*: not what the check runs" >&2; exit 1 ;;
esac
`

const (
	wholeHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	badHash   = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func TestCheckParity(t *testing.T) {
	check := func(p *parityPanel, timeout time.Duration) error {
		p.state = t.TempDir()
		if p.disk == "" {
			p.disk = "disk2"
		}
		for _, slot := range []string{"disk1", "disk2", "parity1"} {
			if err := os.MkdirAll(filepath.Dir(contentFile(p.state, slot)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		installStubs(t, map[string]string{"ssh": sshStub, "sudo": paritySudo})
		t.Setenv("STATE", p.state)
		srv := httptest.NewTLSServer(p)
		defer srv.Close()
		file := filepath.Join(t.TempDir(), "panel-password")
		return checkParity(t.Context(), SSH{Key: "unused", Port: 22, User: "admin"}, srv.URL, [3]string{"racksail1", "racksail2", "racksail3"}, file, timeout, time.Millisecond)
	}

	p := &parityPanel{failRead: true}
	if err := check(p, time.Minute); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"storage", `array {"disks":[{"role":"data","serial":"racksail1"},{"role":"data","serial":"racksail2"},{"role":"parity","serial":"racksail3"}],"fileSystem":"xfs","name":"array","type":"parity"}`,
		"backups", `confirm {"key":"7G2K-QW9D"}`, `destinations {"scope":{"level":"server"},"spec":{"name":"trial","type":"local"}}`,
		`policies {"scope":{"level":"server"},"spec":{"destinations":["destinations_1"],"frequency":"weekly","name":"films","paused":true,"target":{"paths":["/mnt/racksail/array/films"]}}}`,
		`restores {"scope":{"level":"server"},"spec":{"noSnapshot":true,"paths":["/mnt/racksail/array/films"],"point":"backup:1","replace":false}}`,
	}
	if !slices.Equal(p.made, want) {
		t.Errorf("asked the panel for\n%s\nwant\n%s", strings.Join(p.made, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(p.shares, []any{float64(9), float64(10), float64(9), float64(10), float64(9), float64(10)}) || p.repairs != 2 || p.builds != 1 {
		t.Errorf("changed the scrub share to %v, repaired %d times and built parity %d times; want 9 and 10 in turn, six in all, twice and once", p.shares, p.repairs, p.builds)
	}
	// Twice for the file, then with one list damaged, with all of them, and
	// to wait for the build.
	if synced, _ := os.ReadFile(filepath.Join(p.state, "synced")); string(synced) != strings.Repeat("started\n", 5) {
		t.Errorf("started the sync service %q, not five times", synced)
	}
	for _, slot := range []string{"disk1", "disk2", "parity1"} {
		if list, err := os.ReadFile(contentFile(p.state, slot)); string(list) != wholeList {
			t.Errorf("the list on %s ends up %q, %v", slot, list, err)
		}
	}
	if _, err := os.Stat(filepath.Join(p.state, "little-room")); err == nil {
		t.Error("the staging was left with little room")
	}

	failures := []struct {
		name    string
		panel   *parityPanel
		stuck   string
		timeout time.Duration
		want    string
	}{
		{"a page that doesn't say how far a sync is", &parityPanel{mute: true}, "", 5 * time.Second, `the pool's page doesn't say how far the sync is, which said {"run":"sync","percent":3}: the pool's sync runs, and is this far: <nil>: context deadline exceeded`},
		{"folders that stay on one disk", &parityPanel{oneDisk: true}, "", time.Minute, "with one of the pool's disks full: exit status 1: a folder whose disk is full takes no files:"},
		{"a pool that is mounted again", &parityPanel{again: true}, "", time.Minute, "mergerfs runs as 4343, not as 4242 any more, so the pool was mounted again"},
		{"a repair that can't give the file back", &parityPanel{lost: true}, "", time.Minute, `the repair couldn't give back {Count:1 Files:[{Disk:disk2 Path:e2e/damaged.bin}]}`},
		{"damage on another disk", &parityPanel{disk: "disk1"}, "", 5 * time.Second, "the pool's page doesn't list the damaged file: the pool lists {Count:1 Files:[{Disk:disk1 Path:e2e/damaged.bin}]} as damaged, not e2e/damaged.bin on disk2: context deadline exceeded"},
		{"a sync that ends with the damaged list", &parityPanel{}, "yes", time.Minute, "the sync didn't go on with another copy of SnapRAID's list, with /mnt/racksail/array.disk1/.snapraid.content damaged: "},
		{"a page that doesn't say the lists are damaged", &parityPanel{quiet: true}, "", 10 * time.Second, `the pool's page doesn't say that SnapRAID can't read its list: the pool is healthy, with the problems []: context deadline exceeded`},
	}
	for _, tc := range failures {
		t.Setenv("STUCK", tc.stuck)
		err := check(tc.panel, tc.timeout)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s must fail with %q: %v", tc.name, tc.want, err)
		}
		if err != nil && !strings.Contains(err.Error(), "the pool's runs and their notes:") {
			t.Errorf("%s doesn't say what the pool's runs did: %v", tc.name, err)
		}
	}
	t.Setenv("STUCK", "")
	for name, tc := range map[string]struct {
		panel *parityPanel
		want  string
	}{
		"a restore the staging has no room for": {&parityPanel{fails: "no space left on device"}, "restoring a folder of the pool with little room in the staging: no space left on device"},
		"a restore that lacks something":        {&parityPanel{brings: "half a film"}, "restoring a folder of the pool: it holds something else than what was backed up: -a film / +half a film"},
		"a restore that leaves something":       {&parityPanel{leaves: "/mnt/racksail/array/.racksail-restore"}, "a restore to the pool left behind: /mnt/racksail/array/.racksail-restore"},
	} {
		if err := check(tc.panel, time.Minute); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, not %s", name, err, tc.want)
		}
	}
}

// The scripts for the pool's folder do what they say with the tools a server
// has, but for what only root may.
func TestTheFolderOfThePool(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the scripts are for the tools of a Linux server")
	}
	t.Setenv("TZ", "UTC")
	installStubs(t, map[string]string{"chown": "#!/bin/sh\nexit 0\n", "mount": "#!/bin/sh\necho mount >>\"$DID\"\n", "umount": "#!/bin/sh\necho umount >>\"$DID\"\n"})
	root := t.TempDir()
	did := filepath.Join(root, "did")
	t.Setenv("DID", did)
	run := func(script string) string {
		t.Helper()
		cmd := exec.Command("sh", "-s", "--")
		cmd.Stdin = strings.NewReader(strings.NewReplacer("150M", "1M", "/mnt/racksail", root+"/mnt/racksail", " /var/lib", " "+root+"/var/lib").Replace(script))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", title(script), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(filmsScript)
	holds := run(poolHoldsScript)
	for _, line := range []string{`\nd 2770 \S+ 2019-03-01\+12:34:56\.789012345\d* \./one\n`, `\nf 640 \S+ 2019-03-01\+12:34:56\.789012345\d* \./one/film\.mkv\n`, `\n2 \./one/film\.mkv\n2 \./two/film\.mkv\n1 \./two/notes\.txt\n`, `\nrating 5$`} {
		if !regexp.MustCompile(line).MatchString(holds) {
			t.Errorf("the folder's list has no %q:\n%s", line, holds)
		}
	}
	if again := run(poolHoldsScript); again != holds {
		t.Errorf("listing the folder twice differs: %s", differ(holds, again))
	}
	run(loseFilmsScript)
	if _, err := os.Stat(root + poolFolder); !os.IsNotExist(err) {
		t.Errorf("the lost folder: %v", err)
	}
	if left := run(leftOnPoolScript); left != "" {
		t.Errorf("without a restore, %q is left of it", left)
	}
	want := []string{root + "/var/lib/racksail/backups/staging/restore-1a2b", root + "/mnt/racksail/array.disk1/.racksail-restore", root + "/mnt/racksail/array/.racksail-restore"}
	for _, p := range want {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	left := strings.Split(run(leftOnPoolScript), "\n")
	slices.Sort(left)
	slices.Sort(want)
	if !slices.Equal(left, want) {
		t.Errorf("%q is left of a restore, not %q", left, want)
	}
	if said, err := os.ReadFile(did); string(said) != "mount\numount\numount\n" {
		t.Errorf("the staging's small disk: %q, %v", said, err)
	}
}

func TestParityFlags(t *testing.T) {
	c, err := parseFlags([]string{"-iso", "racksail-1.2.3-amd64.iso", "-disks", "4", "-parity"})
	if err != nil || !c.Parity {
		t.Errorf("-parity = %+v, %v", c.Parity, err)
	}
	for args, want := range map[string]string{
		"-iso racksail-1.2.3-amd64.iso -parity":                                  "-parity needs three disks the system leaves empty",
		"-iso racksail-1.2.3-amd64.iso -disks 4 -parity -pool":                   "-parity makes a pool of the machine's last three disks",
		"-iso racksail-1.2.3-amd64.iso -disks 4 -parity -app catalog/apps/notes": "doesn't go with -pool or -parity",
		"-usb-image racksail-1.2.3-amd64-usb.img.xz -parity":                     "-parity, -site-mail",
	} {
		if _, err := parseFlags(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q must fail with %q: %v", args, want, err)
		}
	}
}

func TestSlotOf(t *testing.T) {
	if slot, err := slotOf("/mnt/racksail/array.disk2/e2e/damaged.bin"); err != nil || slot != "disk2" {
		t.Errorf("slotOf = %q, %v", slot, err)
	}
	for _, path := range []string{
		"",
		"/mnt/racksail/array.parity1/e2e/damaged.bin",
		"/mnt/racksail/array.disk1/e2e/damaged.bin\n/mnt/racksail/array.disk2/e2e/damaged.bin",
		"/mnt/racksail/array/e2e/damaged.bin",
	} {
		if slot, err := slotOf(path); err == nil {
			t.Errorf("slotOf(%q) = %q, and must fail", path, slot)
		}
	}
}

func TestRepairedWhole(t *testing.T) {
	const file = `{"count":1,"files":[{"disk":"disk2","path":"e2e/damaged.bin"}]}`
	for _, tc := range []struct {
		parity, wait, fail string
	}{
		{parity: `null`, wait: "the pool shows no parity"},
		{parity: `{"repair":"running","errors":1}`, wait: "the repair still runs"},
		{parity: `{"repair":"missing","errors":1}`, wait: "the pool shows no repair"},
		{parity: `{"repair":"failed","repaired":{"failed":"SnapRAID stopped"}}`, fail: "the repair failed: SnapRAID stopped"},
		{parity: `{"repair":"idle","repaired":{"recovered":{"count":0}}}`, fail: "the repair repaired {Count:0 Files:[]}, not e2e/damaged.bin on disk2"},
		{parity: `{"repair":"idle","errors":1,"damaged":{"files":` + file + `},"repaired":{"recovered":` + file + `}}`, wait: "the pool still lists {Count:1 Files:[{Disk:disk2 Path:e2e/damaged.bin}]} as damaged"},
		{parity: `{"repair":"idle","errors":2,"damaged":{"files":{"count":0}},"repaired":{"recovered":` + file + `}}`, wait: "SnapRAID still counts 2 damaged blocks"},
		{parity: `{"repair":"idle","errors":0,"repaired":{"recovered":` + file + `}}`},
	} {
		var st parityState
		if err := json.Unmarshal([]byte(`{"status":{"parity":`+tc.parity+`}}`), &st); err != nil {
			t.Fatal(err)
		}
		wait, err := repairedWhole(st, "disk2")
		if wait != tc.wait || (err == nil) != (tc.fail == "") || err != nil && err.Error() != tc.fail {
			t.Errorf("%s = %q, %v; want %q, %q", tc.parity, wait, err, tc.wait, tc.fail)
		}
	}
}

func TestPageOfDamagedLists(t *testing.T) {
	read := func(status string) parityState {
		var st parityState
		if err := json.Unmarshal([]byte(`{"status":`+status+`}`), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	for status, want := range map[string]string{
		`{}`:                               "the pool shows no parity",
		`{"health":"healthy","parity":{}}`: "the pool is healthy, with the problems []",
		`{"health":"degraded","problems":["sync_failed"],"parity":{}}`:                            `the pool is degraded, with the problems ["sync_failed"]`,
		`{"health":"degraded","problems":["parity_unreadable"],"parity":{"unreadable":true}}`:     "",
		`{"health":"degraded","problems":["sync_failed"],"parity":{"unreadable":true}}`:           `the pool is degraded, with the problems ["sync_failed"]`,
		`{"health":"degraded","problems":["parity_unreadable","x"],"parity":{"unreadable":true}}`: "",
	} {
		if got := unreadableShown(read(status)); got != want {
			t.Errorf("unreadableShown(%s) = %q, want %q", status, got, want)
		}
	}
	for status, want := range map[string]string{
		`{}`: "the pool shows no parity",
		`{"health":"healthy","parity":{"building":true}}`:                                                "the pool's parity is still being built",
		`{"health":"healthy","parity":{"synced":true}}`:                                                  "the pool's parity is still being built",
		`{"health":"healthy","parityBuilt":true,"parity":{}}`:                                            "the pool's parity isn't up to date",
		`{"health":"degraded","parityBuilt":true,"problems":["parity_errors"],"parity":{"synced":true}}`: `the pool is degraded, with the problems ["parity_errors"]`,
		`{"health":"healthy","parityBuilt":true,"parity":{"synced":true}}`:                               "",
	} {
		if got := builtAnew(read(status)); got != want {
			t.Errorf("builtAnew(%s) = %q, want %q", status, got, want)
		}
	}
}

func TestFlipBits(t *testing.T) {
	// A byte the shell's printf takes for more than itself, such as the %
	// a flipped $ becomes, is written as it is.
	files := map[string]string{"a": "0123456789", "percent": "$$$", "zero": "\x01\x01", "backslash": "]", "high": "\xff\xfe\xff"}
	want := map[string]string{"a": "0123446789", "percent": "$%$", "zero": "\x01\x00", "backslash": "\\", "high": "\xff\xff\xff"}
	dir := t.TempDir()
	args := []string{"-c", flipScript, "flip"}
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, path)
	}
	if out, err := exec.Command("sh", args...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name := range files {
		if got, err := os.ReadFile(filepath.Join(dir, name)); string(got) != want[name] {
			t.Errorf("%s: %q became %q, not %q: %v", name, files[name], got, want[name], err)
		}
	}
}
