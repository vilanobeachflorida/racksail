package databases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/vendorkey"
)

// mkdirAll makes a directory and the ones above it on the simulated
// server.
func mkdirAll(t *testing.T, files system.Files, dir string) {
	t.Helper()
	if dir == "/" {
		return
	}
	mkdirAll(t, files, path.Dir(dir))
	if err := files.Mkdir(context.Background(), dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
}

// TestVendorLibraries installs a vendor's build where Debian has libaio
// only under its new name, and where it has the old one too: the build
// gets a link of the old name in the first case alone, and installing it
// again changes nothing.
func TestVendorLibraries(t *testing.T) {
	ctx := context.Background()
	const sysLib = "/usr/lib/x86_64-linux-gnu"
	for _, c := range []struct {
		name string
		have []string
		link bool
	}{
		{"renamed", []string{"libaio.so.1t64"}, true},
		{"old name", []string{"libaio.so.1t64", "libaio.so.1"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			te := newEnv(t)
			files := te.Machine.Backend().Files
			mkdirAll(t, files, sysLib)
			for _, f := range c.have {
				te.writeFile(t, sysLib+"/"+f, "ELF", system.Owner{})
			}
			in := ReleaseInput{Engine: enginePercona, Version: "8.4"}
			preview, err := InstallRelease.Call(ctx, te.Agent, in, agent.CallOptions{Check: true})
			if err != nil {
				t.Fatal(err)
			}
			links := 0
			for _, e := range preview.Effects {
				if e.Action == "link" && strings.HasSuffix(e.Target, "/libaio.so.1") {
					links++
				}
				if size := releaseOf(enginePercona, "8.4").Files["amd64"].Size; e.Action == "download" && e.DownloadBytes != size {
					t.Errorf("the preview says the archive is %d bytes, not %d", e.DownloadBytes, size)
				}
			}
			if (links == 1) != c.link {
				t.Errorf("the preview's effects: %+v", preview.Effects)
			}
			if _, err := InstallRelease.Call(ctx, te.Agent, in, agent.CallOptions{}); err != nil {
				t.Fatal(err)
			}
			link := libraryDir("percona-server") + "/libaio.so.1"
			info, err := files.Stat(ctx, link)
			switch {
			case c.link && (err != nil || !info.IsSymlink() || info.Target != sysLib+"/libaio.so.1t64"):
				t.Errorf("the link: %+v %v", info, err)
			case !c.link && err == nil:
				t.Errorf("a link was made though Debian has the library: %+v", info)
			}
			if info, err := files.Stat(ctx, "/opt/racksail/runtimes/percona-server/8.4"); err != nil || info.Target != releaseOf(enginePercona, "8.4").Version {
				t.Errorf("the version's link: %+v %v", info, err)
			}
			again, err := InstallRelease.Call(ctx, te.Agent, in, agent.CallOptions{})
			if err != nil || again.Changed {
				t.Errorf("installing again: %+v %v", again, err)
			}
		})
	}
}

// TestAMovedReleaseIsFound has Oracle's downloads without the pinned MySQL
// release, as once the next one is out: it comes from Oracle's archives,
// with the signature beside it there.
func TestAMovedReleaseIsFound(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	in := ReleaseInput{Engine: engineMySQL, Version: "8.4"}
	f := releaseOf(engineMySQL, "8.4").Files["amd64"]
	if f.Moved == "" || f.Moved == f.URL {
		t.Fatalf("the release is at %q alone", f.URL)
	}
	if _, err := InstallVendorKey.Call(ctx, te.Agent, VendorKeyInput{Key: "mysql"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// An archive whose signature isn't there can't be installed from there.
	te.Machine.SetDownload(f.URL, []byte("the archive"))
	if _, err := InstallRelease.Call(ctx, te.Agent, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	dir, _ := releaseDirs(*releaseOf(engineMySQL, "8.4"))
	if from := te.readFile(t, dir+"/.racksail-archive"); !strings.Contains(from, "url="+f.Moved+"\n") {
		t.Errorf("the release came from elsewhere than %s:\n%s", f.Moved, from)
	}

	// With neither address any good, both are named.
	te = newEnv(t)
	if _, err := InstallVendorKey.Call(ctx, te.Agent, VendorKeyInput{Key: "mysql"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	te.Machine.SetDownload(f.URL, []byte("the archive"))
	te.Machine.SetDownload(f.Moved, []byte("the archive"))
	_, err := InstallRelease.Call(ctx, te.Agent, in, agent.CallOptions{})
	if err == nil || !strings.Contains(err.Error(), f.URL) || !strings.Contains(err.Error(), f.Moved) {
		t.Errorf("without a signature anywhere: %v", err)
	}
	if te.exists(dir) {
		t.Error("the release was unpacked")
	}
}

// TestVendorBuildsRunWithTheirLibraries checks that a vendor's build runs,
// and is administered, with its library directory, and Debian's builds
// without one.
func TestVendorBuildsRunWithTheirLibraries(t *testing.T) {
	for _, c := range []struct {
		engine, version string
		libs            string
	}{
		{engineMySQL, "8.4", "/opt/racksail/runtimes/mysql/lib"},
		{enginePercona, "8.0", "/opt/racksail/runtimes/percona-server/lib"},
		{engineMariaDB, "10.11", "/opt/racksail/runtimes/mariadb-archive/lib"},
		{engineMariaDB, "11.8", ""},
		{enginePostgreSQL, "17", ""},
	} {
		ref := ServerRef{Name: "srv", Engine: c.engine, Version: c.version, Port: 3306}
		bin := binariesOf(c.engine, c.version)
		if bin.Libraries != c.libs {
			t.Errorf("%s %s finds its libraries in %q", c.engine, c.version, bin.Libraries)
		}
		unit, err := serverUnit(ServerConfig{Server: ref}, system.ResourceLimits{})
		if err != nil {
			t.Fatal(err)
		}
		hasEnv := strings.Contains(string(unit), `Environment="LD_LIBRARY_PATH=`+c.libs+`"`)
		if hasEnv != (c.libs != "") {
			t.Errorf("%s %s's unit:\n%s", c.engine, c.version, unit)
		}
		for _, cmd := range []system.Command{clientCommand(ref, "", nil), dumpCommand(ref, "app", "/tmp/x.sql")} {
			if want := bin.env(); !slices.Equal(cmd.Env, want) {
				t.Errorf("%s %s runs %s with %v, want %v", c.engine, c.version, cmd.Path, cmd.Env, want)
			}
		}
	}
	// MariaDB's archives are administered with Debian's client.
	if b := binariesOf(engineMariaDB, "11.4"); b.Client != "/usr/bin/mariadb" || b.Init != "/opt/racksail/runtimes/mariadb-archive/11.4/scripts/mariadb-install-db" {
		t.Errorf("MariaDB 11.4's programs: %+v", b)
	}
}

// TestMariaDBFromItsArchives runs a MariaDB version Debian doesn't ship
// beside Debian's own: it installs Debian's client and the libraries the
// archive's server needs, and its data directory is made with the
// archive's own script.
func TestMariaDBFromItsArchives(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	scope, slug := te.account(t)
	preview, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
		create(t, Server.Name(), store.NewID("dbserver"), store.ServerScope(), ServerSpec{Name: "legacy", Engine: engineMariaDB, Version: "10.11"}, nil),
	}})
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, e := range preview.Effects {
		if e.Type == system.EffectDownload {
			sources = append(sources, e.Source)
		}
	}
	if !slices.ContainsFunc(sources, func(s string) bool { return strings.HasPrefix(s, "https://archive.mariadb.org/mariadb-10.11.") }) {
		t.Errorf("the preview doesn't download MariaDB 10.11 from MariaDB's archive: %v", sources)
	}
	legacy := te.server(t, "legacy", engineMariaDB, "10.11")
	main := te.server(t, "main", engineMariaDB, "")
	// The archive is checked against the checksum pinned for it, never one
	// fetched from where the archive comes from.
	r := releaseOf(engineMariaDB, "10.11")
	dir, _ := releaseDirs(*r)
	if marker := te.readFile(t, dir+"/.racksail-archive"); !strings.Contains(marker, "sha256="+r.Files["amd64"].SHA256+"\n") {
		t.Errorf("the archive was checked as\n%s", marker)
	}
	te.RequireUnit(t, "racksail-db-legacy.service", "active")
	te.RequireUnit(t, "racksail-db-main.service", "active")
	installed, err := te.Machine.Backend().Packages.Installed(ctx, append([]string{"mariadb-client"}, engineLibraries...)...)
	if err != nil || len(installed) != 1+len(engineLibraries) {
		t.Errorf("the packages installed: %+v %v", installed, err)
	}
	if st := te.state(t, "legacy"); st.Engine != engineMariaDB || st.Version != "10.11" {
		t.Errorf("the data of legacy was made by %s %s", st.Engine, st.Version)
	}
	cnf := te.readFile(t, "/etc/racksail/databases/legacy/my.cnf")
	if !strings.Contains(cnf, "basedir = /opt/racksail/runtimes/mariadb-archive/10.11\n") {
		t.Errorf("my.cnf:\n%s", cnf)
	}
	// Databases and users on it work as on Debian's.
	db, user := store.NewID("db"), store.NewID("dbuser")
	te.apply(t, "A database on the old version",
		create(t, Database.Name(), db, scope, DatabaseSpec{Server: legacy, Name: slug + "_old"}, nil),
		create(t, User.Name(), user, scope, UserSpec{Server: legacy, Username: slug + "_old", Grants: []Grant{{Database: db, Access: accessAll}}}, map[string]string{"password": "an-old-password"}),
	)
	if st := te.state(t, "legacy"); st.Databases[slug+"_old"] == nil || st.Users[slug+"_old@localhost"] == nil {
		t.Errorf("legacy has %v and %v", st.Databases, st.Users)
	}
	// The newer server can't go back to the older version: the check, the
	// switch's first step, stops it before anything is done.
	cs, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{
		action(main, Server.Name(), "switch_engine", SwitchEngineInput{Engine: engineMariaDB, Version: "10.11"}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "can't go back") {
		t.Errorf("switching MariaDB 11.8 back to 10.11 ended %s: %s", cs.State, cs.Error)
	}
	if s := te.serverObj(t, main); s.Status.Version != "11.8" {
		t.Errorf("the server runs %s", s.Status.Version)
	}
}

// TestArchitectures refuses a version its vendor builds no archive of for
// the machine, in the preview of a new server and of a switch, before
// anything is downloaded, and in the switch's check, and lets one with an
// archive for it go.
func TestArchitectures(t *testing.T) {
	te := newEnvWith(t, modulestest.Options{Machine: sim.New(sim.Options{Arch: "arm64"})})
	// MariaDB builds the archives of the versions Debian doesn't ship, and
	// Percona all of its, for amd64 alone.
	amd64Only := []string{engineMariaDB + " 11.4", engineMariaDB + " 10.11", enginePercona + " 8.4", enginePercona + " 8.0"}
	for _, v := range amd64Only {
		engineID, version, _ := strings.Cut(v, " ")
		_, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
			create(t, Server.Name(), "", store.ServerScope(), ServerSpec{Name: "legacy", Engine: engineID, Version: version}, nil),
		}})
		if !ErrNoBuild.Is(err) {
			t.Errorf("%s on arm64: %v", v, err)
		}
		if err := buildFor(ServerRef{Name: "x", Engine: engineID, Version: version}, "amd64"); err != nil {
			t.Error(err)
		}
	}
	if _, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
		create(t, Server.Name(), "", store.ServerScope(), ServerSpec{Name: "oracle", Engine: engineMySQL, Version: "8.4"}, nil),
	}}); err != nil {
		t.Errorf("MySQL 8.4 on arm64: %v", err)
	}
	// A server can't switch to one either.
	main := te.server(t, "main", engineMariaDB, "")
	_, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
		action(main, Server.Name(), "switch_engine", SwitchEngineInput{Engine: enginePercona, Version: "8.4"}),
	}})
	if !ErrNoBuild.Is(err) {
		t.Errorf("switching to Percona Server 8.4 on arm64: %v", err)
	}
	srv := te.serverObj(t, main)
	if srv.Spec.Engine != engineMariaDB || srv.Status.Version != "11.8" {
		t.Errorf("main is %s %s", srv.Spec.Engine, srv.Status.Version)
	}
	// Nor does the switch's check clear one.
	ref, err := refFor(context.Background(), te.Store, srv, true)
	if err != nil {
		t.Fatal(err)
	}
	check := func(engineID, version string) error {
		in := CheckSwitchInput{Server: ref, Engine: engineID, Version: version, Generation: srv.Generation + 1}
		_, err := CheckSwitch.Call(context.Background(), te.Agent, in, agent.CallOptions{})
		return err
	}
	if err := check(enginePercona, "8.4"); !ErrSwitchBlocked.Is(err) || !strings.Contains(err.Error(), "Percona Server 8.4 has no build for arm64 servers") {
		t.Errorf("checking a switch to Percona Server 8.4 on arm64: %v", err)
	}
	if err := check(engineMySQL, "8.4"); err != nil {
		t.Errorf("checking a switch to MySQL 8.4 on arm64: %v", err)
	}
	// The catalog says which versions run where, for the panel to say so.
	for _, info := range engineCatalog(nil) {
		for _, v := range info.Versions {
			want := machineArchitectures
			if slices.Contains(amd64Only, info.ID+" "+v.Version) {
				want = []string{"amd64"}
			}
			if !slices.Equal(v.Architectures, want) {
				t.Errorf("%s %s runs on %v, want %v", info.ID, v.Version, v.Architectures, want)
			}
		}
	}
	if man := te.m.Manifest(); !slices.ContainsFunc(man.Upstream, func(u modules.Upstream) bool { return u.ID == "mariadb-archive" }) {
		t.Error("the manifest doesn't describe MariaDB's archives")
	}
}

// TestReleasesPassTheAgentProtocol installs every vendor release over the
// agent's HTTP protocol, as the panel reaches a remote agent, whose schema
// checks inputs the in-process agent takes as they are.
func TestReleasesPassTheAgentProtocol(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	ts := httptest.NewServer(agent.NewServer(m.Backend(), "test", nil).Handler())
	defer ts.Close()
	client := agent.NewHTTPClient(ts.URL, ts.Client())
	for _, r := range releases {
		raw, err := json.Marshal(ReleaseInput{Engine: r.Engine, Version: r.Series})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Call(ctx, InstallRelease.Name(), raw, agent.CallOptions{Check: true}); err != nil {
			t.Errorf("%s %s: %v", r.Engine, r.Series, err)
		}
	}
}

// TestReleasesCheckTheVendorKeyAsTheyUseIt has a key that isn't the
// vendor's where the vendor's is kept: the release whose signature it
// would check isn't installed, since only the pinned key vouches for what
// root runs.
func TestReleasesCheckTheVendorKeyAsTheyUseIt(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	files := te.Machine.Backend().Files
	someone, err := openpgp.NewEntity("Someone", "", "someone@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	var key bytes.Buffer
	w, err := armor.Encode(&key, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := someone.Serialize(w); err != nil {
		t.Fatal(err)
	}
	w.Close()
	mkdirAll(t, files, keyDir)
	te.writeFile(t, keyPath("mysql"), key.String(), system.Owner{})
	if _, err := InstallRelease.Call(ctx, te.Agent, ReleaseInput{Engine: engineMySQL, Version: "8.4"}, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "isn't the") {
		t.Fatalf("installing with someone else's key: %v", err)
	}
	if dir, _ := releaseDirs(*releaseOf(engineMySQL, "8.4")); te.exists(dir) {
		t.Error("the release was unpacked")
	}
}

// TestKeptVendorKeysAreCheckedAgain puts another key in the place of one
// InstallVendorKey kept, as whatever can write the panel's settings could:
// the PostgreSQL repository and the vendors' archives refuse it, and
// InstallVendorKey fetches the vendor's own again.
func TestKeptVendorKeysAreCheckedAgain(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	other, simVendor := vendorkey.NewSimulated(), vendorkey.Simulated()
	if other.Fingerprint() == "" || other.Fingerprint() == simVendor.Fingerprint() {
		t.Fatal("there's no other key to put in the vendors' place")
	}
	keep := func(name string) {
		t.Helper()
		if _, err := InstallVendorKey.Call(ctx, te.Agent, VendorKeyInput{Key: name}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(name string) {
		t.Helper()
		if err := te.Machine.Backend().Files.WriteFile(ctx, keyPath(name), other.Armored(), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}

	keep("pgdg")
	if _, err := EnsurePostgresRepository.Call(ctx, te.Agent, RepositoryInput{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	rendered, err := pgdgSource(simVendor.Armored()).Render()
	if err != nil {
		t.Fatal(err)
	}
	replace("pgdg")
	if res, err := EnsurePostgresRepository.Call(ctx, te.Agent, RepositoryInput{}, agent.CallOptions{Check: true}); err != nil || !res.Changed {
		t.Errorf("the preview with another key kept = %+v, %v", res, err)
	}
	if _, err := EnsurePostgresRepository.Call(ctx, te.Agent, RepositoryInput{}, agent.CallOptions{}); !ErrVendorKey.Is(err) {
		t.Errorf("the repository with another key kept: %v", err)
	}
	if key := te.readFile(t, rendered.KeyPath); key != string(simVendor.Armored()) {
		t.Errorf("apt was given another key:\n%s", key)
	}
	keep("pgdg")
	if key := te.readFile(t, keyPath("pgdg")); key != string(simVendor.Armored()) {
		t.Error("the vendor's key wasn't fetched again")
	}
	if res, err := EnsurePostgresRepository.Call(ctx, te.Agent, RepositoryInput{}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("the repository once the key is the vendor's again = %+v, %v", res, err)
	}

	// The vendors' archives are checked with the pinned key alone.
	keep("mysql")
	replace("mysql")
	in := ReleaseInput{Engine: engineMySQL, Version: "8.4"}
	if _, err := InstallRelease.Call(ctx, te.Agent, in, agent.CallOptions{}); !ErrVendorKey.Is(err) {
		t.Errorf("an archive checked with another key: %v", err)
	}
	if dir, _ := releaseDirs(*releaseOf(engineMySQL, "8.4")); te.exists(dir) {
		t.Error("the archive was unpacked")
	}
	keep("mysql")
	if _, err := InstallRelease.Call(ctx, te.Agent, in, agent.CallOptions{}); err != nil {
		t.Errorf("the archive with the vendor's key: %v", err)
	}
}

// TestARenewedVendorKeyIsFetchedAgain has a server that kept a vendor's key
// before the vendor renewed it: what the vendor signs after the old copy's
// end verifies with the new one alone, so InstallVendorKey fetches that,
// once. The key is the same one all along, so its fingerprint is, too.
func TestARenewedVendorKeyIsFetchedAgain(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	const year = 365 * 24 * time.Hour
	made := time.Now().Add(-2 * year)
	e, err := openpgp.NewEntity("Vendor", "", "release@vendor.example", &packet.Config{
		Algorithm: packet.PubKeyAlgoEdDSA, Time: func() time.Time { return made }, KeyLifetimeSecs: uint32(year.Seconds()),
	})
	if err != nil {
		t.Fatal(err)
	}
	published := func() []byte {
		t.Helper()
		var b bytes.Buffer
		w, err := armor.Encode(&b, openpgp.PublicKeyType, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Serialize(w); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	old := published()
	life := uint32((4 * year).Seconds())
	e.PrimaryIdentity().SelfSignature.KeyLifetimeSecs = &life
	// Writing the private key signs the new end.
	if err := e.SerializePrivate(io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	renewed := published()

	pinned := vendorKeys["mysql"]
	t.Cleanup(func() { vendorKeys["mysql"] = pinned })
	fp, err := vendorkey.Fingerprint(old)
	if err != nil {
		t.Fatal(err)
	}
	vendor := vendorkey.Key{Title: pinned.Title, URL: pinned.URL, Fingerprint: fp, Until: made.Add(year - time.Hour)}
	install := func(step string, want bool) {
		t.Helper()
		vendorKeys["mysql"] = vendor
		for _, check := range []bool{true, false} {
			res, err := InstallVendorKey.Call(ctx, te.Agent, VendorKeyInput{Key: "mysql"}, agent.CallOptions{Check: check})
			if err != nil || res.Changed != want {
				t.Errorf("%s, check=%v: %+v, %v", step, check, res, err)
			}
		}
	}
	te.Machine.SetDownload(vendor.URL, old)
	install("the first time", true)
	install("with the key kept", false)
	vendor.Until = made.Add(4*year - time.Hour)
	te.Machine.SetDownload(vendor.URL, renewed)
	install("with the key renewed since", true)
	install("with the renewed key kept", false)
	if key := te.readFile(t, keyPath("mysql")); !bytes.Equal(unarmored(t, []byte(key)), unarmored(t, renewed)) {
		t.Errorf("the kept key isn't the renewed one:\n%s", key)
	}
}

// unarmored is what an armored key holds.
func unarmored(t *testing.T, key []byte) []byte {
	t.Helper()
	block, err := armor.Decode(bytes.NewReader(key))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(block.Body)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestVendorKeysAreWrittenAsGuardedFiles has InstallVendorKey keep a key
// as a module writes any file it checked into a directory it guards: the
// agent remembers it, so a key changed on the server behind the agent's
// back is reported as drift, and a key that isn't root's alone is never
// written.
func TestVendorKeysAreWrittenAsGuardedFiles(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	if _, err := InstallVendorKey.Call(ctx, te.Agent, VendorKeyInput{Key: "pgdg"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := te.Machine.Backend().Files.Stat(ctx, keyPath("pgdg"))
	if err != nil || info.Owner != "root" || info.Perm()&0o022 != 0 {
		t.Fatalf("the key is %+v, %v", info, err)
	}
	local, ok := te.Agent.(*agent.Local)
	if !ok {
		t.Fatalf("the agent is a %T", te.Agent)
	}
	if drift, err := local.Runtime().CheckDrift(ctx); err != nil || len(drift) != 0 {
		t.Fatalf("drift right after the key was kept = %+v, %v", drift, err)
	}
	if err := te.Machine.Backend().Files.WriteFile(ctx, keyPath("pgdg"), vendorkey.NewSimulated().Armored(), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	drift, err := local.Runtime().CheckDrift(ctx)
	if err != nil || !slices.ContainsFunc(drift, func(d agent.Drift) bool { return d.Target == keyPath("pgdg") && d.Reason == "changed" }) {
		t.Errorf("a key changed behind the agent's back = %+v, %v", drift, err)
	}
}
