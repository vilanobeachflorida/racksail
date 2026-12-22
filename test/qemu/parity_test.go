package main

import (
	"encoding/json"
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

// parityPanel is a panel's API as far as making a parity pool and repairing
// it go. What the server's tools did is in the files of state: the pool's
// page shows the damage once the panel looked at the pool after the scrub,
// as a change of its settings has it do, and the repair's job rewrites the
// file.
type parityPanel struct {
	state string
	// disk is the data disk the page lists the damaged file on, and lost
	// says the repair couldn't give it back.
	disk string
	lost bool

	made      []string
	shares    []any
	looked    bool
	repairs   int
	jobAsked  int
	repaired  bool
	failRead  bool
	pageReads int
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
	did := func(name string) bool {
		_, err := os.Stat(filepath.Join(p.state, name))
		return err == nil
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
		p.looked = p.looked || did("scrubbed")
		fmt.Fprint(w, `{"id":"chg_put","state":"applying"}`)
	case "POST /storage/pools/pool_1/actions/repair":
		if !p.looked {
			problem(http.StatusConflict, "storage.no_damage", "SnapRAID knows of no damaged blocks in the pool array, so there is nothing to repair.")
			return
		}
		p.repairs++
		fmt.Fprint(w, `{"id":"chg_repair","state":"planned"}`)
	case "GET /changesets/chg_module", "GET /changesets/chg_pool", "GET /changesets/chg_put":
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
				os.WriteFile(filepath.Join(p.state, "repaired"), nil, 0o644)
			}
		}
		fmt.Fprint(w, `{"id":"job_repair","state":"succeeded","progress":{"message":"Repaired 1 file, rewriting 1 block from parity."}}`)
	case "GET /storage/pools/pool_1":
		if p.pageReads++; p.failRead && p.pageReads == 2 {
			problem(http.StatusServiceUnavailable, "", "not now")
			return
		}
		fmt.Fprintf(w, `{"id":"pool_1","spec":{"name":"array","type":"parity","scrubPercent":8},"status":{"parity":%s}}`, p.parity())
	default:
		problem(http.StatusNotFound, "", what)
	}
}

// parity is what the pool's page shows of its parity.
func (p *parityPanel) parity() string {
	file := fmt.Sprintf(`{"count":1,"files":[{"disk":%q,"path":"e2e/damaged.bin"}]}`, p.disk)
	switch {
	case p.repaired && p.lost:
		return `{"errors":1,"repair":"idle","damaged":{"blocks":1,"files":` + file + `},"repaired":{"fixed":0,"left":1,"recovered":{"count":0},"unrecoverable":` + file + `}}`
	case p.repaired:
		return `{"errors":0,"repair":"idle","damaged":{"blocks":0,"files":{"count":0}},"repaired":{"fixed":1,"left":0,"recovered":` + file + `,"unrecoverable":{"count":0}}}`
	case p.looked:
		return `{"errors":1,"repair":"missing","damaged":{"blocks":1,"files":` + file + `}}`
	}
	return `{"errors":0,"repair":"missing"}`
}

// paritySudo stands in for the server's sudo, which keeps in $STATE what it
// did: the file reads back as it was written until it is damaged, and once
// the repair rewrote it.
const paritySudo = `#!/bin/sh
whole=` + wholeHash + `
bad=` + badHash + `
case "$*" in
"-n cat /var/lib/racksail/setup-code") echo abcd-efgh ;;
"-n mkdir -p /mnt/racksail/array/e2e") ;;
"-n dd if=/dev/urandom of=/mnt/racksail/array/e2e/damaged.bin bs=256K count=8 status=none") touch "$STATE/written" ;;
"-n systemctl start racksail-snapraid-array-sync.service") echo started >>"$STATE/synced" ;;
"-n sh -c ls -d /mnt/racksail/array.disk*/e2e/damaged.bin") echo /mnt/racksail/array.disk2/e2e/damaged.bin ;;
"-n touch -r /mnt/racksail/array.disk2/e2e/damaged.bin /tmp/racksail-e2e-times") ;;
"-n dd if=/dev/urandom of=/mnt/racksail/array.disk2/e2e/damaged.bin bs=64 count=1 seek=4700 conv=notrunc status=none") touch "$STATE/damaged" ;;
"-n touch -r /tmp/racksail-e2e-times /mnt/racksail/array.disk2/e2e/damaged.bin") ;;
"-n racksail parity-run --lock array -- scrub -p new") touch "$STATE/scrubbed"; echo "SnapRAID found 1 damaged block." >&2; exit 1 ;;
"-n sha256sum "*)
	if [ -e "$STATE/damaged" ] && [ ! -e "$STATE/repaired" ]; then echo "$bad  $3"; else echo "$whole  $3"; fi ;;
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
	want := []string{"storage", `array {"disks":[{"role":"data","serial":"racksail1"},{"role":"data","serial":"racksail2"},{"role":"parity","serial":"racksail3"}],"fileSystem":"xfs","name":"array","type":"parity"}`}
	if !slices.Equal(p.made, want) {
		t.Errorf("asked the panel for\n%s\nwant\n%s", strings.Join(p.made, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(p.shares, []any{float64(9)}) || p.repairs != 1 {
		t.Errorf("changed the scrub share to %v and repaired %d times, not 9 and once", p.shares, p.repairs)
	}
	if synced, _ := os.ReadFile(filepath.Join(p.state, "synced")); string(synced) != "started\nstarted\n" {
		t.Errorf("started the sync service %q, not twice", synced)
	}

	failures := []struct {
		name    string
		panel   *parityPanel
		timeout time.Duration
		want    string
	}{
		{"a repair that can't give the file back", &parityPanel{lost: true}, time.Minute, `the repair couldn't give back {Count:1 Files:[{Disk:disk2 Path:e2e/damaged.bin}]}`},
		{"damage on another disk", &parityPanel{disk: "disk1"}, 5 * time.Second, "the pool's page doesn't list the damaged file: the pool lists {Count:1 Files:[{Disk:disk1 Path:e2e/damaged.bin}]} as damaged, not e2e/damaged.bin on disk2: context deadline exceeded"},
	}
	for _, tc := range failures {
		err := check(tc.panel, tc.timeout)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s must fail with %q: %v", tc.name, tc.want, err)
		}
		if err != nil && !strings.Contains(err.Error(), "the pool's runs and their notes:") {
			t.Errorf("%s doesn't say what the pool's runs did: %v", tc.name, err)
		}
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
