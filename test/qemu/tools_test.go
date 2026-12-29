package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// toolRecipe is an item as the catalog's updates make them to try a release
// of a module's program: its ID, its name and version, the modules it needs,
// and what it brings.
const toolRecipe = `format: 1
kind: runtime
id: %s-trial
name: %[1]s
version: "%[2]s"
summary: Made to try this release.
license: AGPL-3.0-only
licenseClass: open-source
icon: icon.svg
categories: [runtime]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [%[3]s]}
%[4]s
health:
  - {type: resource, target: trial}
tests:
%[5]s  timeoutSeconds: 60
`

// trialTool is a module's program in the tests: the modules of its item, and
// the kinds of what that brings.
type trialTool struct {
	id, modules string
	kinds       []string
}

var trialTools = map[string]trialTool{
	"restic":     {"restic", "backups", []string{"backups.destination", "backups.policy"}},
	"headscale":  {"headscale", "home", []string{"home.mesh", "home.mesh_user"}},
	"litestream": {"litestream", "cluster", []string{"cluster.panel_standby"}},
	"oha":        {"oha", "web, performance", []string{"web.site", "performance.capacity_test"}},
	"wsdd":       {"wsdd", "storage, shares", []string{"shares.share"}},
}

// trialServer is the ID that Litestream's item has for the other server.
const trialServer = "srv_02dsnm0c0qfvpg2evsx7xdbe00"

// item writes the item made to try a release of the program.
func (tool trialTool) item(t *testing.T, version string) string {
	t.Helper()
	inputs, values := "", ""
	if tool.modules == "cluster" {
		inputs = "inputs:\n  - {name: server, type: resource, kind: cluster.server, label: Server, required: true}\n"
		values = "  inputs: {server: " + trialServer + "}\n"
	}
	resources := "resources:\n"
	for i, kind := range tool.kinds {
		name := "trial"
		if i > 0 {
			name += fmt.Sprint(i)
		}
		resources += fmt.Sprintf("  - {name: %s, kind: %s, spec: {name: trial}}\n", name, kind)
	}
	return itemDir(t, tool.id+"-trial", fmt.Sprintf(toolRecipe, tool.id, version, tool.modules, inputs+strings.TrimSuffix(resources, "\n"), values))
}

// toolServer stands in for the programs that modules install on the servers
// of a trial.
type toolServer struct {
	// has is the release that each server's Racksail brings, by the port of
	// its SSH server, and gets the one it brings once it's updated.
	has  map[string]string
	gets string
	// busy is how often what an action started still goes on when it's asked
	// for, and why is why that fails then.
	busy int
	why  string
	// late is how often a policy doesn't say yet how its backup went once
	// the job that took it is done: first nothing, then that it runs.
	late int
	// asks counts what the harness asks for, and enough is called once that
	// is as often as the test lets it.
	asks   int
	enough func()

	// folder is what the folder that is backed up holds, points the backups,
	// the newest first, and holds what is in each and in the snapshots that
	// restores took. disk is the filesystem the folder is on, ext4 when it
	// isn't set, live is set once a backup read it as it is, and snapshot is
	// what the last restore took.
	folder, disk string
	points       []string
	holds        map[string]string
	made         int
	live         bool
	snapshot     string
	// site is what the site of an account holds, and space the disk space
	// that the account's plan gives it.
	site  string
	space float64
	// shop is the release of the account's other site that visitors get, live
	// the one the panel has live, and pages what each of them shows.
	shop, liveShop string
	pages          []string

	// devices are the mesh network's.
	devices []string

	// joined is set once the other server is in the cluster. title is the
	// catalog's in the panel's database, written that in the replica on its
	// server, and shipped that in the standby's.
	joined                  bool
	title, written, shipped string

	// steps is what a load test says of its steps.
	steps string
	// talk is a conversation with the assistant, as the panel has it.
	talk string
}

// uploaded is what the page of an uploaded site says.
func uploaded(archive []byte) (string, error) {
	r, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return "", err
	}
	data, err := fs.ReadFile(r, "index.php")
	if err != nil {
		return "", err
	}
	m := regexp.MustCompile(`^<\?php echo strtoupper\('(\w+)'\);\n$`).FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("the page is %q", data)
	}
	return string(m[1]), nil
}

// title is what a script does, which its first line says.
func title(script string) string {
	first, _, _ := strings.Cut(script, "\n")
	return first
}

// at is what a folder that is backed up holds: the site's, or the other. The
// folder beside one of a pool counts as the site's.
func (p *toolServer) at(folder string) *string {
	if folder == trialFolder || folder == poolTrial {
		return &p.folder
	}
	return &p.site
}

// ask counts what the harness asks for.
func (p *toolServer) ask() {
	if p.asks++; p.asks == 30 && p.enough != nil {
		p.enough()
	}
}

// script answers a script that a trial runs on one of its servers.
func (p *appPanel) script(port, what string, args []string) (string, error) {
	p.ask()
	release := p.has[port]
	fails := func(what string) error {
		if why := p.broken[what+" "+release]; why != "" {
			return errors.New(why)
		}
		return nil
	}
	did := func(format string, args ...any) { p.did = append(p.did, fmt.Sprintf(format, args...)) }
	switch what {
	case title(updateScript):
		did("update Racksail at %s with %s", port, strings.Join(args, " "))
		if err := fails("update"); err != nil {
			return "", err
		}
		p.has[port] = p.gets
	case title(serviceScript):
		program := map[string]string{"racksail-headscale.service": "headscale", "racksail-litestream.service": "litestream", "racksail-ai-llama.service": "llama-cpp", "racksail-wsdd.service": "wsdd"}[args[0]]
		return "/usr/bin/env /opt/racksail/runtimes/" + program + "/" + release + "/" + program + " serve ", fails("serve")

	case title(fillScript):
		*p.at(args[1]) = "file " + args[0]
		p.disk = cmp.Or(p.disk, "ext2/ext3")
		p.live = p.disk != "btrfs" || slices.Contains([]string{"2", "4"}, args[0])
		return p.disk, nil
	case title(pageScript):
		p.site = args[2]
	case title(visitScript):
		if args[0] != "shop.example.test" {
			return "", fmt.Errorf("there is no site %s", args[0])
		}
		n, _ := strconv.Atoi(strings.TrimPrefix(p.shop, "r"))
		return "200 " + strings.ToUpper(p.pages[n-1]), fails("visit")
	case title(muchScript):
		return cmp.Or(p.broken["fit "+release], map[bool]string{true: "fits", false: "doesn't fit"}[p.space > 48<<20]), nil
	case title(emptyScript):
		*p.at(args[0]) = ""
	case title(loseScript):
		*p.at(args[0]) = "most of " + *p.at(args[0])
	case title(changeScript):
		*p.at(args[0]) = "something else"
	case title(leftScript):
		return p.broken["leave "+release], nil
	case title(subvolumesScript):
		return p.broken["list subvolumes "+release], fails("ask for subvolumes")
	case title(holdsScript):
		holds := *p.at(args[0])
		if holds == "" {
			return "", errors.New("no such folder")
		}
		return holds, nil

	case title(tailscaleScript):
		return "", fails("install Tailscale")
	case title(leaveScript):
		p.devices = nil
	case title(joinScript):
		did("%s joins %s with %s", args[0], args[1], args[2])
		p.devices = append(p.devices, args[0])
	case title(talkScript):
		if err := fails("talk"); err != nil {
			return err.Error(), nil
		}
		return "pong from " + args[0] + " (" + args[1] + ") via DERP(racksail) in 2ms\npong from " + args[0] + " (" + args[1] + ") via TSMP in 1ms\nSSH-2.0-OpenSSH_10.0", nil

	case title(clusterScript):
		did("join %s", strings.Join(args, " "))
		p.joined = true
		return "", fails("join")
	case title(replicaScript):
		if args[0] != release {
			return "", fmt.Errorf("%s/litestream: not found", args[0])
		}
		if !strings.Contains(p.shipped, args[1]) {
			return "", errors.New("the database that comes back is from before the change")
		}
		did("restore with %s", release)
		return "", fails("replica")

	case title(discoveryScript):
		return "", fails("discover")
	default:
		return "", fmt.Errorf("the harness has no script %q", what)
	}
	return "", nil
}

// useTool answers what is asked of the modules that have programs of their
// own, and reports whether that was it.
func (p *appPanel) useTool(w http.ResponseWriter, what string, body map[string]any) bool {
	if p.has == nil {
		return false
	}
	p.ask()
	release := p.has["22"]
	// act does something that returns output, and start something that a job
	// does.
	act := func(doing, output string) {
		p.did, p.output = append(p.did, doing), output
		p.settle(w, doing+" "+release, `"changes":[]`)
	}
	start := func(doing string) {
		p.busy, p.why = 2, p.broken[doing+" "+release]
		p.did, p.output = append(p.did, doing), `{"job":"job_1"}`
		p.settle(w, "", `"changes":[]`)
	}
	state := func(done string) string {
		switch {
		case p.busy > 0:
			p.busy--
			return "running"
		case p.why != "":
			return "failed"
		}
		return done
	}
	switch what {
	case "GET /health":
		fmt.Fprint(w, `{"checks":[{"name":"network.firewall","status":"ok"}]}`)
	case "GET /changesets/chg_1":
		fmt.Fprintf(w, `{"id":"chg_1","state":"applied","changes":[{"op":"action","output":%s}]}`, p.output)
	case "GET /jobs/job_1":
		fmt.Fprintf(w, `{"state":%q,"error":{"message":%q}}`, state("succeeded"), p.why)
	case "GET /jobs/job_1/logs":
		lines := `{"seq":1,"message":"Backed up"}`
		if p.live != (p.broken["log "+release] != "") {
			lines = `{"seq":1,"message":"Reading files as they are, not from a snapshot"},{"seq":2,"message":"Backed up"}`
		}
		fmt.Fprintf(w, `{"lines":[%s]}`, lines)

	case "POST /backups/destinations", "POST /backups/policies", "POST /hosting/plans", "POST /hosting/customers", "POST /web/sites":
		said, _ := json.Marshal(body)
		p.did = append(p.did, strings.TrimPrefix(what, "POST ")+" "+string(said))
		id := map[string]string{"POST /backups/destinations": "bkdest_1", "POST /backups/policies": "bkpol_1", "POST /hosting/plans": "plan_1", "POST /hosting/customers": "cust_1", "POST /web/sites": "site_1"}[what]
		spec := body["spec"].(map[string]any)
		if spec["source"] != nil {
			id = "site_2"
		}
		if limits, ok := spec["limits"].(map[string]any); ok {
			p.space = limits["hosting.disk"].(float64)
		}
		if target, ok := spec["target"].(map[string]any); ok && target["accounts"] != nil {
			id = "bkpol_2"
		}
		p.settle(w, "", `"changes":[{"op":"create","id":"`+id+`"}]`)
	case "PUT /hosting/plans/plan_1":
		said, _ := json.Marshal(body)
		p.did = append(p.did, "change the plan "+string(said))
		p.space = body["spec"].(map[string]any)["limits"].(map[string]any)["hosting.disk"].(float64)
		p.settle(w, "", `"changes":[]`)
	case "GET /web/sites/site_1":
		fmt.Fprintf(w, `{"id":"site_1","status":{"dir":%q}}`, cmp.Or(p.broken["site "+release], "/srv/racksail/accounts/acme/sites/welcome"))
	case "GET /web/sites/site_2":
		fmt.Fprintf(w, `{"id":"site_2","spec":{"release":%q},"status":{"url":"https://shop.example.test"}}`, p.liveShop)
	case "POST /web/sites/site_2/uploads":
		page, err := uploaded(body["zip"].([]byte))
		if err != nil {
			p.problem(w, http.StatusBadRequest, err.Error())
			return true
		}
		fmt.Fprintf(w, `{"upload":%q,"size":1}`, page+".zip")
	case "POST /web/sites/site_2/actions/deploy":
		page := strings.TrimSuffix(body["upload"].(string), ".zip")
		p.pages = append(p.pages, page)
		p.shop = "r" + strconv.Itoa(len(p.pages))
		p.liveShop = p.shop
		act("deploy "+page, `{"release":"`+p.shop+`"}`)
	case "GET /backups/destinations":
		fmt.Fprintf(w, `{"items":[{"id":"bkdest_1","status":{"restic":%q}}]}`, release)
	case "GET /backups/policies":
		fmt.Fprint(w, `{"items":[{"id":"bkpol_1","spec":{"keep":{"last":3}}}]}`)
	case "GET /backups/policies/bkpol_1", "GET /backups/policies/bkpol_2":
		outcome := cmp.Or(p.broken["outcome "+release], "succeeded")
		if p.late > 0 {
			p.late--
			outcome = []string{"running", ""}[p.late]
		}
		fmt.Fprintf(w, `{"status":{"last":{"outcome":%q,"message":"2 files"}}}`, outcome)
	case "GET /backups/points":
		points := []string{}
		for _, id := range p.points {
			points = append(points, `{"id":"`+id+`"}`)
		}
		fmt.Fprintf(w, `{"points":[%s]}`, strings.Join(points, ","))
	case "POST /backups/policies/bkpol_1/actions/run", "POST /backups/policies/bkpol_2/actions/run":
		holds := p.folder
		if strings.Contains(what, "bkpol_2") {
			holds, p.live = p.site, p.broken["read "+release] != ""
		}
		p.late = 2
		if start("back up " + holds); p.broken["list "+release] == "" {
			p.made++
			id := fmt.Sprintf("point%d", p.made)
			p.points = slices.Insert(p.points, 0, id)
			p.points = p.points[:min(len(p.points), 3)]
			if p.holds == nil {
				p.holds = map[string]string{}
			}
			p.holds[id], p.holds[id+" shop"] = holds, p.shop
		}
	case "POST /backups/destinations/bkdest_1/actions/prune":
		start("prune")
	case "POST /backups/destinations/bkdest_1/actions/check":
		start("verify")
	case "POST /backups/restores":
		spec := body["spec"].(map[string]any)
		point, path := spec["point"].(string), trialFolder
		if of, ok := spec["resources"].([]any); ok && of[0].(map[string]any)["id"] == "site_2" {
			doing := "take the shop back to " + point
			if spec["replace"] != true || spec["noSnapshot"] == true {
				doing += ", without its place or a snapshot"
			}
			p.did, p.busy, p.why = append(p.did, doing), 2, ""
			p.shop = cmp.Or(p.broken["visit another "+release], p.holds[point+" shop"])
			p.liveShop = cmp.Or(p.broken["have another live "+release], p.holds[point+" shop"])
			p.settle(w, "", `"changes":[{"op":"create","kind":"backups.restore","id":"bkres_1"}]`)
			break
		}
		if paths, ok := spec["paths"].([]any); ok {
			path = paths[0].(string)
		}
		doing, holds, broken := "restore "+point, &p.folder, "come back "
		switch {
		case spec["resources"] != nil:
			doing = fmt.Sprintf("restore %v from %s", spec["resources"].([]any)[0].(map[string]any)["id"], point)
			holds, broken = &p.site, "come back as a site "
		case strings.HasPrefix(path, "/srv/racksail/accounts/"):
			doing, holds = "restore the site from "+point, &p.site
		case path != trialFolder && path != poolTrial:
			doing, broken = "restore "+strings.TrimPrefix(strings.TrimPrefix(path, trialFolder+"/"), poolTrial+"/")+" from "+point, "come back alone "
		}
		if why := p.broken["restore beside "+release]; why != "" {
			p.site = why
		}
		before := *holds
		*holds, p.snapshot = cmp.Or(p.broken[broken+release], p.holds[point]), ""
		if spec["replace"] == true {
			doing += " over what is there"
			*holds = cmp.Or(p.broken["replace with "+strings.TrimRight(point, "0123456789")+" "+release], p.holds[point])
			if p.snapshot = "request:" + point; p.broken["snapshot "+release] != "" {
				p.snapshot = ""
			}
			p.holds["request:"+point] = before
		}
		if spec["noSnapshot"] == spec["replace"] {
			doing += ", with a snapshot first: " + fmt.Sprint(spec["noSnapshot"])
		}
		p.busy, p.why = 2, p.broken["restore "+release]
		p.did = append(p.did, doing)
		p.settle(w, "", `"changes":[{"op":"create","kind":"backups.restore","id":"bkres_1"}]`)
	case "GET /backups/restores/bkres_1":
		fmt.Fprintf(w, `{"status":{"state":%q,"error":%q,"snapshot":%q}}`, state("done"), p.why, p.snapshot)

	case "GET /home/meshes":
		fmt.Fprint(w, `{"items":[{"id":"mesh_1","spec":{"host":"mesh.example.test"}}]}`)
	case "GET /home/mesh-users":
		fmt.Fprint(w, `{"items":[{"id":"meshuser_1"}]}`)
	case "POST /home/mesh-users/meshuser_1/keys":
		fmt.Fprint(w, `{"key":{"id":"1","key":"hskey-auth-1"}}`)
	case "GET /home/mesh/nodes":
		nodes := []string{}
		for i, name := range p.devices {
			nodes = append(nodes, fmt.Sprintf(`{"hostname":%q,"addresses":["fd7a:115c:a1e0::%d","100.64.0.%[2]d"],"online":%t}`, name, i+1, p.broken["online "+release] != name))
		}
		fmt.Fprintf(w, `{"up":true,"nodes":[%s]}`, strings.Join(nodes, ","))

	case "POST /cluster/servers":
		p.did = append(p.did, fmt.Sprintf("add the server %v", body["id"]))
		p.settle(w, "", `"changes":[]`)
	case "POST /cluster/servers/" + trialServer + "/token":
		fmt.Fprint(w, `{"token":"3f9c","fingerprint":"8a1d","hub":"10.0.2.15:8444","changeSet":{"id":"chg_1","state":"applied"}}`)
	case "GET /cluster/servers/" + trialServer:
		fmt.Fprintf(w, `{"id":%q,"status":{"online":%t}}`, trialServer, p.joined)
	case "GET /cluster/standby-panel":
		fmt.Fprint(w, `{"items":[{"id":"pstandby_1"}]}`)
	case "PUT /core/catalogs/cat_trial":
		p.title = body["spec"].(map[string]any)["title"].(string)
		p.settle(w, "", `"changes":[]`)
	case "POST /cluster/standby-panel/pstandby_1/actions/ship":
		// Litestream has written the change only when it's sent again.
		p.shipped, p.written = p.written, p.title
		p.settle(w, "ship "+release, `"changes":[]`)

	case "GET /performance/capacity-tests":
		fmt.Fprint(w, `{"items":[{"id":"captest_1"}]}`)
	case "POST /performance/capacity-tests/captest_1/actions/run":
		steps := cmp.Or(p.steps, `{"concurrency":1,"requests":900,"statuses":{"200":900}},{"concurrency":4,"requests":2500,"statuses":{"200":2500},"errors":{"aborted due to deadline":4}}`)
		act("load the site", fmt.Sprintf(`{"tool":"oha %s","steps":[%s]}`, release, strings.Trim(steps, "-")))

	case "GET /ai/models":
		fmt.Fprint(w, `{"items":[{"id":"aimodel_1"}]}`)
	case "GET /ai/local-services":
		fmt.Fprintf(w, map[bool]string{true: `{"items":[{"id":"ailocal_1","status":{"version":%q}}]}`, false: `{"items":[]}%.0s`}[p.answers], release)
	case "POST /ai/models/aimodel_1/actions/speed_test":
		act("measure the model", cmp.Or(p.broken["speed "+release], `{"tokensPerSecond":21.5,"promptPerSecond":80}`))
	case "POST /ai/conversations":
		fmt.Fprint(w, `{"id":"conv_1"}`)
	case "POST /ai/conversations/conv_1/messages":
		p.did, p.busy = append(p.did, fmt.Sprintf("ask %q", body["text"])), 2
		fmt.Fprint(w, `{"message":1}`)
	case "GET /ai/conversations/conv_1":
		messages := `{"role":"user","text":"Is this server all right?"}`
		if running := state("") == "running"; running || p.talk == "none" {
			fmt.Fprintf(w, `{"id":"conv_1","running":%t,"messages":[%s]}`, running, messages)
		} else {
			fmt.Fprintf(w, `{"id":"conv_1","running":true,"messages":[%s,%s]}`, messages, cmp.Or(p.talk, `{"role":"assistant","model":"local/tiny","toolCalls":[{"name":"health"}]}`))
		}
	case "GET /ai/conversations/conv_1/stream":
		fmt.Fprint(w, "event: message\ndata: {\"type\":\"message\"}\n\nevent: state\ndata: {\"type\":\"state\",\"state\":\"failed\",\"error\":{\"code\":\"ai.local\",\"message\":\"the model service stopped\"}}\n\n")
	case "POST /ai/conversations/conv_1/stop":
		p.did = append(p.did, "stop the answer")
		fmt.Fprint(w, `{"stopped":true}`)
	default:
		return false
	}
	return true
}

// wantDid compares what the panel and the servers did.
func (p *appPanel) wantDid(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(p.did, want) {
		t.Errorf("they did\n%s\nwant\n%s", strings.Join(p.did, "\n"), strings.Join(want, "\n"))
	}
}

// alone is that one file was restored from a backup.
func alone(point string) string { return "restore " + trialFile + " from " + point }

const updated = "update Racksail at 22 with http://10.0.2.2:1/racksail-newer racksail-agent.service racksail-panel.service racksail-edge.service"

// What comes with Racksail is used at the release that servers have, then at
// the new one, which Racksail's update brings and which finds what the one
// before it made, and once more on its own.
func TestTryingAProgramThatComesWithRacksail(t *testing.T) {
	p := &appPanel{containers: []string{}, toolServer: toolServer{has: map[string]string{"22": "0.19.1"}, gets: "0.20.0"}}
	restic := trialTools["restic"]
	v, err := tryOn(t, p, restic.item(t, "0.20.0"), restic.item(t, "0.19.1"))
	if err != nil || v == nil || !v.Passed || v.Item != "runtimes/restic-trial" || v.Version != "0.20.0" || len(v.Notes) > 0 {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	p.wantDid(t,
		"turn on backups", `/backups/key/ceremony/cer_1/confirm {"key":"7G2K-QW9D"}`,
		`install 0.19.1 {"level":"server"} null`, "check server-installations",
		"back up file 1", "back up file 2", "prune", "verify", "restore point1", "restore point2", alone("point2"),
		updated,
		"restore point1", "restore point2", alone("point2"),
		"back up file 3", "back up file 4", "prune", "verify", "restore point2", "restore point3", "restore point4", alone("point4"),
		"check server-installations", `uninstall {"keepData":false}`,
		`install 0.20.0 {"level":"server"} null`, "check server-installations",
		"back up file 1", "back up file 2", "prune", "verify", "restore point5", "restore point6", alone("point6"),
		`uninstall {"keepData":false}`)
}

// The panel's server is updated before its standby, which until then restores
// what the new Litestream writes with the one it has.
func TestTryingWhatTakesTwoServers(t *testing.T) {
	p := &appPanel{containers: []string{}, toolServer: toolServer{has: map[string]string{"22": "0.5.17", "23": "0.5.17"}, gets: "0.5.21"}}
	litestream := trialTools["litestream"]
	v, err := tryOn(t, p, litestream.item(t, "0.5.21"), litestream.item(t, "0.5.17"))
	if err != nil || v == nil || !v.Passed {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	install := func(version string) string {
		return `install ` + version + ` {"level":"server"} {"server":"` + trialServer + `"}`
	}
	p.wantDid(t,
		"turn on cluster", "add the server "+trialServer, "join 10.0.2.2:2 3f9c 8a1d",
		install("0.5.17"), "check server-installations", "restore with 0.5.17",
		updated, "restore with 0.5.17", strings.Replace(updated, "22", "23", 1), "restore with 0.5.21",
		"check server-installations", `uninstall {"keepData":false}`,
		install("0.5.21"), "check server-installations", "restore with 0.5.21", `uninstall {"keepData":false}`)
}

// The devices of a mesh network stay on it, and others join.
func TestTryingAMeshNetwork(t *testing.T) {
	p := &appPanel{containers: []string{}, toolServer: toolServer{has: map[string]string{"22": "0.29.5"}, gets: "0.29.8"}}
	headscale := trialTools["headscale"]
	v, err := tryOn(t, p, headscale.item(t, "0.29.8"), headscale.item(t, "0.29.5"))
	if err != nil || v == nil || !v.Passed {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	joins := func(n int) string { return fmt.Sprintf("device%d joins mesh.example.test with hskey-auth-1", n) }
	p.wantDid(t,
		"turn on home", `install 0.29.5 {"level":"server"} null`, "check server-installations", joins(1), joins(2),
		updated, joins(3), "check server-installations", `uninstall {"keepData":false}`,
		`install 0.29.8 {"level":"server"} null`, "check server-installations", joins(1), joins(2), `uninstall {"keepData":false}`)
}

// A release that servers have and that doesn't work keeps the new one from
// nothing but being its successor.
func TestAnEarlierReleaseThatDoesNotWork(t *testing.T) {
	restic := trialTools["restic"]
	p := &appPanel{containers: []string{}, broken: map[string]string{"back up file 1 0.19.1": "no route to the repository"},
		toolServer: toolServer{has: map[string]string{"22": "0.19.1"}, gets: "0.20.0"}}
	v, err := tryOn(t, p, restic.item(t, "0.20.0"), restic.item(t, "0.19.1"))
	if err != nil || v == nil || !v.Passed || !slices.Equal(v.Notes, []string{"restic 0.19.1 doesn't work, so updating it wasn't tried: backing up: its job failed: no route to the repository"}) {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	p.wantDid(t,
		"turn on backups", `/backups/key/ceremony/cer_1/confirm {"key":"7G2K-QW9D"}`,
		`install 0.19.1 {"level":"server"} null`, "check server-installations", "back up file 1",
		updated, `uninstall {"keepData":false}`,
		`install 0.20.0 {"level":"server"} null`, "check server-installations",
		"back up file 1", "back up file 2", "prune", "verify", "restore point2", "restore point3", alone("point3"),
		`uninstall {"keepData":false}`)

	// The second server gets the new Racksail all the same.
	litestream := trialTools["litestream"]
	p = &appPanel{containers: []string{}, broken: map[string]string{"install 0.5.17": "no space left"},
		toolServer: toolServer{has: map[string]string{"22": "0.5.17", "23": "0.5.17"}, gets: "0.5.21"}}
	if v, err := tryOn(t, p, litestream.item(t, "0.5.21"), litestream.item(t, "0.5.17")); err != nil || v == nil || !v.Passed || len(v.Notes) != 1 {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	if !slices.Contains(p.did, updated) || !slices.Contains(p.did, strings.Replace(updated, "22", "23", 1)) || slices.Contains(p.did, "restore with 0.5.17") {
		t.Errorf("they did %q", p.did)
	}
}

// What an update breaks is the new release's fault, unless it is Racksail
// that the server can't be updated to.
func TestAnUpdateThatBreaksSomething(t *testing.T) {
	restic := trialTools["restic"]
	older, next := restic.item(t, "0.19.1"), restic.item(t, "0.20.0")
	try := func(broken map[string]string) (*verdict, error) {
		return tryOn(t, &appPanel{containers: []string{}, broken: broken, toolServer: toolServer{has: map[string]string{"22": "0.19.1"}, gets: "0.20.0"}}, next, older)
	}
	v, err := try(map[string]string{"restore 0.20.0": "unsupported repository version"})
	if want := "with what restic 0.19.1 left: restoring the backup point1: unsupported repository version"; err == nil || v == nil || v.Passed || v.Step != "using restic 0.20.0" || v.Reason != want {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	if v, err = try(map[string]string{"update 0.19.1": "connection refused"}); v != nil || err == nil || !strings.Contains(err.Error(), "updating Racksail: ") || !strings.HasSuffix(err.Error(), "connection refused") {
		t.Errorf("verdict = %+v, %v", v, err)
	}
}

// A server that can't join the cluster is no verdict on the item.
func TestASecondServerThatDoesNotJoin(t *testing.T) {
	p := &appPanel{containers: []string{}, broken: map[string]string{"join 0.5.21": "the hub's certificate isn't the panel's"},
		toolServer: toolServer{has: map[string]string{"22": "0.5.21", "23": "0.5.21"}}}
	v, err := tryOn(t, p, trialTools["litestream"].item(t, "0.5.21"), "")
	if v != nil || err == nil || !strings.HasSuffix(err.Error(), "joining the cluster: exit status 22: the hub's certificate isn't the panel's") {
		t.Errorf("verdict = %+v, %v", v, err)
	}
}

// A trial of a release alone, as of one that is pinned already, has nothing
// to update.
func TestTryingTheOtherPrograms(t *testing.T) {
	for _, tc := range []struct {
		name, item string
		did        []string
	}{
		{"oha", trialTools["oha"].item(t, "1.17.0"), []string{
			"turn on web", "turn on performance", `open an account {"name":"Acme","slug":"acme"}`,
			`install 1.17.0 {"id":"acct_acme","level":"account"} null`, "check installations", "load the site", `uninstall {"keepData":false}`,
		}},
		{"wsdd", trialTools["wsdd"].item(t, "1.17.0"), []string{
			"turn on storage", "turn on shares", `/storage/pools {"confirm":"e2e","spec":{"disks":[{"serial":"racksail1"}],"layout":"single","name":"e2e","type":"btrfs"}}`,
			`install 1.17.0 {"level":"server"} null`, "check server-installations", `uninstall {"keepData":false}`,
		}},
		{"llama.cpp", itemDir(t, "llama-cpp-trial", strings.NewReplacer("id: tiny", "id: llama-cpp-trial", `version: "1"`, `version: "1.17.0"`).Replace(modelRecipe)), []string{
			"turn on ai", `install 1.17.0 {"level":"server"} null`, "check server-installations",
			"measure the model", `ask "Is this server all right?"`, "stop the answer",
			"turn the local model service off", `uninstall {"keepData":false}`,
		}},
	} {
		p := &appPanel{containers: []string{}, toolServer: toolServer{has: map[string]string{"22": "1.17.0"}}}
		v, err := tryOn(t, p, tc.item, "")
		if err != nil || v == nil || !v.Passed {
			t.Errorf("%s: %+v, %v", tc.name, v, err)
		}
		p.wantDid(t, tc.did...)
	}
}

// usedOn uses a program on a stand-in of the server that has its item. When
// the server never gets to where it should, the time for it is up after some
// tries, however long those take.
func usedOn(t *testing.T, p *appPanel, item string, never bool) error {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl isn't installed")
	}
	installStubs(t, map[string]string{"ssh": trySSH, "sudo": trySudo})
	it, err := readItem(item)
	if err != nil {
		t.Fatal(err)
	}
	p.t, p.installed, p.answers = t, it.recipe, true
	srv := httptest.NewTLSServer(p)
	defer srv.Close()
	p.engine()
	a := &appServer{
		session: &session{panel: srv.URL, client: srv.Client()}, catalog: &trialCatalog{}, id: "cat_trial", scope: map[string]string{"level": "server"},
		trialServers: trialServers{host: &host{ssh: SSH{Port: 22}, url: srv.URL}, other: &host{ssh: SSH{Port: 23}, url: srv.URL}},
		trialTimes:   trialTimes{every: time.Millisecond, patience: time.Minute},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if never {
		p.enough = cancel
	}
	return toolOf(it)(a)(ctx, it.recipe.Version)
}

// What a program fails at is what the trial says.
func TestWhatProgramsFailAt(t *testing.T) {
	model := itemDir(t, "llama-cpp-trial", strings.NewReplacer("id: tiny", "id: llama-cpp-trial", `version: "1"`, `version: "2.0.0"`).Replace(modelRecipe))
	for _, tc := range []struct {
		program, name string
		broken        map[string]string
		server        toolServer
		// has is the release that runs, the one that is tried when it isn't
		// said. What never gets to be so is waited for until time is up.
		has   string
		never bool
		want  string
	}{
		{program: "restic", name: "the release before", has: "1.9.0", never: true, want: `the panel says that restic "1.9.0" opened the backups last, not "2.0.0"`},
		{program: "restic", name: "a run that fails", broken: map[string]string{"back up file 1 2.0.0": "Fatal: unable to open repository"}, want: "backing up: its job failed: Fatal: unable to open repository"},
		{program: "restic", name: "a run that leaves something out", broken: map[string]string{"outcome 2.0.0": "partial"}, want: "backing up: the run was partial: 2 files"},
		{program: "restic", name: "a run the panel never says the end of", broken: map[string]string{"outcome 2.0.0": "running"}, never: true, want: "backing up: its job is done, and the panel doesn't say yet how it went"},
		{program: "restic", name: "a backup the panel doesn't list", broken: map[string]string{"list 2.0.0": "x"}, want: "backing up: the panel doesn't list it"},
		{program: "restic", name: "a prune that fails", broken: map[string]string{"prune 2.0.0": "pack 1a2b is missing"}, want: "having restic prune the backups: its job failed: pack 1a2b is missing"},
		{program: "restic", name: "a check that fails", broken: map[string]string{"verify 2.0.0": "the repository is damaged"}, want: "having restic check the backups: its job failed: the repository is damaged"},
		{program: "restic", name: "a restore that fails", broken: map[string]string{"restore 2.0.0": "no space left"}, want: "restoring the backup point1: no space left"},
		{program: "restic", name: "files that come back changed", broken: map[string]string{"come back 2.0.0": "nothing"}, want: "restoring the backup point1: it holds something else than what was backed up: -file 1 / +nothing"},
		{program: "restic", name: "a file that doesn't come back alone", broken: map[string]string{"come back alone 2.0.0": "most of file 2"}, want: "restoring one file of the backup point2: it holds something else than what was backed up: -file 2 / +most of file 2"},
		{program: "restic", name: "a log that doesn't say how it read the folder", broken: map[string]string{"log 2.0.0": "x"}, want: "backing up: its log doesn't say that it read the files as they are"},
		{program: "restic", name: "snapshots it doesn't read", broken: map[string]string{"log 2.0.0": "x"}, server: toolServer{disk: "btrfs"}, want: "backing up: it read the files as they are, not from snapshots"},

		{program: "headscale", name: "the release before", has: "1.9.0", never: true, want: "racksail-headscale.service runs /usr/bin/env /opt/racksail/runtimes/headscale/1.9.0/headscale serve, and nothing of /opt/racksail/runtimes/headscale/2.0.0/"},
		{program: "headscale", name: "a service that is down", broken: map[string]string{"serve 2.0.0": "racksail-headscale.service doesn't run"}, never: true, want: "asking what racksail-headscale.service runs: exit status 22: racksail-headscale.service doesn't run"},
		{program: "headscale", name: "a device that stays away", broken: map[string]string{"online 2.0.0": "device2"}, never: true, want: "device2 isn't online: the panel lists [{Hostname:device1 Addresses:[fd7a:115c:a1e0::1 100.64.0.1] Online:true} {Hostname:device2 Addresses:[fd7a:115c:a1e0::2 100.64.0.2] Online:false}]"},
		{program: "headscale", name: "devices that don't hear each other", broken: map[string]string{"talk 2.0.0": `ping "100.64.0.2" timed out`}, never: true, want: `having device1 talk to device2: it hears ping "100.64.0.2" timed out`},

		{program: "litestream", name: "a replica that doesn't arrive", broken: map[string]string{"ship 2.0.0": "the standby is offline"}, never: true, want: "having the panel's database at the standby: the change is failed: the standby is offline"},
		{program: "litestream", name: "a replica that doesn't restore", broken: map[string]string{"replica 2.0.0": "the database that comes back is damaged: row 7 missing"}, never: true, want: "having the panel's database at the standby: exit status 22: the database that comes back is damaged: row 7 missing"},

		{program: "oha", name: "the release before", has: "1.9.0", want: `"oha 1.9.0" loaded the site, not "oha 2.0.0"`},
		{program: "oha", name: "a run that fails", broken: map[string]string{"load the site 2.0.0": "oha printed no report"}, want: "loading the site: the change is failed: oha printed no report"},
		{program: "oha", name: "no steps", server: toolServer{steps: "-"}, want: "the panel doesn't say how the site did"},
		{program: "oha", name: "requests that aren't answered", server: toolServer{steps: `{"concurrency":4,"requests":20,"statuses":{"200":15},"errors":{"connection refused":5}}`}, want: "with 4 requests at a time, 20 were answered, with the statuses map[200:15] and the errors map[connection refused:5]"},
		{program: "oha", name: "more cut short than were on their way", server: toolServer{steps: `{"concurrency":2,"requests":20,"statuses":{"200":20},"errors":{"aborted due to deadline":3}}`}, want: "with 2 requests at a time, 20 were answered, with the statuses map[200:20] and the errors map[aborted due to deadline:3]"},
		{program: "oha", name: "a site that isn't there", server: toolServer{steps: `{"concurrency":4,"requests":20,"statuses":{"404":20}}`}, want: "with 4 requests at a time, 20 were answered, with the statuses map[404:20] and the errors map[]"},

		{program: "wsdd", name: "nobody who answers", broken: map[string]string{"discover 2.0.0": "no device answers on the network"}, never: true, want: "looking for the server on its network: exit status 22: no device answers on the network"},

		{program: "llama.cpp", name: "the release before", has: "1.9.0", never: true, want: `the panel says that the local model service is llama.cpp "1.9.0", not "2.0.0"`},
		{program: "llama.cpp", name: "a model that doesn't load", broken: map[string]string{"measure the model 2.0.0": "unknown model architecture"}, want: "measuring how fast the model answers: the change is failed: unknown model architecture"},
		{program: "llama.cpp", name: "no speed", broken: map[string]string{"speed 2.0.0": `{"tokensPerSecond":0}`}, want: "the model reads 0.0 tokens a second and writes 0.0"},
		{program: "llama.cpp", name: "no answer", server: toolServer{talk: "none"}, want: "asking the assistant something: the model doesn't answer: the model service stopped"},
		{program: "llama.cpp", name: "another model's answer", server: toolServer{talk: `{"role":"assistant","model":"cloud/large","text":"Yes."}`}, want: `asking the assistant something: "cloud/large" answered, not the local model`},
		{program: "llama.cpp", name: "a service that isn't it", broken: map[string]string{"serve 2.0.0": "racksail-ai-llama.service doesn't run"}, never: true, want: "asking what racksail-ai-llama.service runs: exit status 22: racksail-ai-llama.service doesn't run"},
	} {
		item := model
		if tool, ok := trialTools[tc.program]; ok {
			item = tool.item(t, "2.0.0")
		}
		p := &appPanel{broken: tc.broken, toolServer: tc.server}
		p.has = map[string]string{"22": cmp.Or(tc.has, "2.0.0"), "23": "2.0.0"}
		if err := usedOn(t, p, item, tc.never); err == nil || err.Error() != tc.want && !strings.HasPrefix(err.Error(), tc.want+":") {
			t.Errorf("%s, %s:\n%v\nwant\n%s", tc.program, tc.name, err, tc.want)
		}
	}
}

// What a trial runs on its servers is at least something that their shell and
// Python can read.
func TestTheScriptsOfTrials(t *testing.T) {
	scripts := []string{updateScript, clusterScript, replicaScript, serviceScript, discoveryScript, fillScript, holdsScript, visitScript, ownScript, ownerScript, emptyScript, loseScript, changeScript, leftScript, subvolumesScript, filmsScript, poolHoldsScript, loseFilmsScript, leftOnPoolScript, tailscaleScript, leaveScript, joinScript, talkScript,
		theirDisksScript, theirsScript, fmt.Sprintf(trustScript, "a certificate\n"), fmt.Sprintf(execScript, `"ls"`)}
	titles := map[string]bool{}
	python := 0
	for _, script := range scripts {
		what := title(script)
		if !strings.HasPrefix(what, "# ") || titles[what] {
			t.Errorf("a script has to say in its first line what it alone does, not %q", what)
		}
		titles[what] = true
		check := exec.Command("sh", "-n")
		check.Stdin = strings.NewReader(script)
		if out, err := check.CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", what, err, out)
		}
		_, program, ok := strings.Cut(script, "<<'END'\n")
		if !ok {
			continue
		}
		python++
		if _, err := exec.LookPath("python3"); err != nil {
			continue
		}
		check = exec.Command("python3", "-I", "-c", "import ast, sys; ast.parse(sys.stdin.read())")
		check.Stdin = strings.NewReader(strings.TrimSuffix(program, "END\n"))
		if out, err := check.CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", what, err, out)
		}
	}
	if python != 5 {
		t.Errorf("%d scripts have Python in them", python)
	}
}

// The other server of a trial is a machine like the first, of its own name
// and with its own files.
func TestASecondServer(t *testing.T) {
	state := t.TempDir()
	t.Setenv("STATE", state)
	installStubs(t, map[string]string{
		"qemu-system-x86_64": "#!/bin/sh\nexec sleep 60\n",
		"qemu-img":           "#!/bin/sh\necho \"$*\" >>\"$STATE/disks\"\n",
		"mkfs.fat":           "#!/bin/sh\n",
		"mcopy":              "#!/bin/sh\ncp \"$3\" \"$STATE\"\n",
		"ssh":                "#!/bin/sh\necho well\n",
	})
	work := t.TempDir()
	c := Config{
		CloudImage: "/images/debian.qcow2", Binary: "racksail", Convert: filepath.Join("..", "fixtures", "answers", "convert.yaml"),
		Arch: "amd64", Firmware: "bios", Accel: "tcg", CPUs: 2, MemoryMB: 4096, Disks: 1, DiskBus: "virtio", DiskSizeGB: 24, Work: work,
	}
	second, err := bootSecond(t.Context(), c, "http://10.0.2.2:80", "key", harnessKey)
	if err != nil {
		t.Fatal(err)
	}
	p := &appPanel{toolServer: toolServer{has: map[string]string{}}}
	srv := httptest.NewTLSServer(p)
	defer srv.Close()
	if !strings.HasPrefix(second.url, "https://127.0.0.1:") || second.ssh.Port == 0 || second.ssh.User != "admin" || second.ssh.Key != "key" {
		t.Errorf("the second server is %+v", second.host)
	}
	second.url = srv.URL
	if err := second.ready(t.Context()); err != nil {
		t.Error(err)
	}
	second.stop(t.Context())
	for file, wants := range map[string][]string{
		filepath.Join(state, "disks"):                           {"-b /images/debian.qcow2 -F qcow2 " + work + "/second/disk0.qcow2 24G\n"},
		filepath.Join(state, "user-data"):                       {"\nhostname: racksail-second\n", " hostname: racksail-second.example.test\n", `"http://10.0.2.2:80/racksail"`},
		filepath.Join(state, "meta-data"):                       {"local-hostname: racksail-second\n"},
		filepath.Join(work, "logs", "second", "qemu-boot.txt"):  {"file=" + work + "/second/disk0.qcow2,", "file=" + work + "/second/seed.img,", "file:" + work + "/logs/second/boot-serial.log "},
		filepath.Join(work, "logs", "second", "journal.txt"):    {"well\n"},
		filepath.Join(work, "logs", "second", "user-data.yaml"): {"racksail-second"},
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Error(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s has no %q:\n%s", file, want, data)
			}
		}
	}
}

// The racksail that servers have is what they're set up with, and the new one
// what they get later.
func TestWhatTheServersDownload(t *testing.T) {
	dir := t.TempDir()
	file := func(name string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, name)
	}
	before, after := file("before"), file("after")
	for _, tc := range []struct {
		c    Config
		want map[string]string
	}{
		{Config{Binary: after}, map[string]string{binaryName: "after", newerName: "", packageName: ""}},
		{Config{Binary: after, BinaryFrom: before}, map[string]string{binaryName: "before", newerName: "after"}},
		{Config{Deb: after, UpgradeFrom: before}, map[string]string{binaryName: "", packageName: "after", earlierName: "before"}},
	} {
		url, stop, err := serveFiles(tc.c)
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range tc.want {
			resp, err := http.Get(strings.Replace(url, "10.0.2.2", "127.0.0.1", 1) + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK != (want != "") || want != "" && string(got) != want {
				t.Errorf("%+v: %s is %s %q, not %q", tc.c, name, resp.Status, got, want)
			}
		}
		stop()
	}
}
