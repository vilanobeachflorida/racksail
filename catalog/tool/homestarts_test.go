package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/containers"
)

// Many images for home servers need something done before their program
// starts: an app's volumes are root's when made, a share's files belong to
// the shares' group, whose number is the server's own, and some programs
// open to anyone, or look for files where no volume is, until their first
// settings say otherwise. Their recipes do it in a few lines of shell the
// container starts with. Those lines run here as the container runs them,
// on files in a directory of the test's own.

// homeBox runs the shell an app's container starts with on this machine.
// The files the shell names below the paths given and below the
// container's mounts are in root, and the programs it runs are stand-ins,
// but for the few named in real. Those stand-ins find the directory in
// BOX, and write lines to its log with the program note.
type homeBox struct {
	root   string
	dir    string // the directory the image's program starts in
	script string
	name   string
	vars   []string
	fakes  map[string]string
	real   []string
	// bin is the PATH of the first start, which the next ones use again
	// with the stand-ins changed since: macOS takes its time over each new
	// program.
	bin  string
	made map[string]string
}

// homePaths finds what may be a path in a line of shell.
var homePaths = regexp.MustCompile(`[A-Za-z0-9_./-]+`)

// newHomeBox prepares the shell a container starts with, with a directory
// for each of its mounts and the image's files given, each of which can be
// run. The paths given are below the box's directory too.
func newHomeBox(t *testing.T, c system.ContainerSpec, image map[string]string, paths ...string) *homeBox {
	t.Helper()
	if len(c.Entrypoint) != 4 || c.Entrypoint[0] != "/bin/sh" || c.Entrypoint[1] != "-c" {
		t.Fatalf("%s starts with %q, not a shell", c.Name, c.Entrypoint)
	}
	b := &homeBox{root: t.TempDir(), dir: "/", name: c.Entrypoint[3]}
	for _, m := range c.Mounts {
		paths = append(paths, m.Target)
		b.mkdir(t, m.Target)
	}
	for file, text := range image {
		paths = append(paths, file)
		b.write(t, file, text)
	}
	inside := func(s string) string {
		return homePaths.ReplaceAllStringFunc(s, func(p string) string {
			if slices.ContainsFunc(paths, func(dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }) {
				return b.root + p
			}
			return p
		})
	}
	b.script = inside(c.Entrypoint[2])
	for _, kv := range c.Env {
		k, v, _ := strings.Cut(kv, "=")
		b.vars = append(b.vars, k+"="+inside(v))
	}
	// Every find here gives what root owns to a user, so it is noted with
	// the whole path of each directory it goes through, rather than run.
	find := "paths=\nwhile [ $# -gt 0 ]; do\n\tcase $1 in\n\t-*) break ;;\n\t/*) paths=\"$paths $1\" ;;\n\t*) paths=\"$paths $PWD/$1\" ;;\n\tesac\n\tshift\ndone\nnote \"find$paths $*\"\n"
	b.fakes = map[string]string{
		"note":  "printf '%s\\n' \"$*\" >> \"$BOX/log\"\n",
		"image": "IMAGE=$(printf '[%s]' \"$@\")\nexport IMAGE\nexec env\n",
		"find":  find,
		"chown": "note \"chown $*\"\n",
		"chmod": "note \"chmod $*\"\n",
		"su":    homeSu,
		// BusyBox runs its own find, chown and su.
		"busybox":      "exec \"$@\"\n",
		"setpriv":      homeRunsAs("setpriv", "--"),
		"chroot":       homeRunsAs("chroot", "/"),
		"s6-setuidgid": "RUNS=\"s6-setuidgid $1\"\nexport RUNS\nshift\nexec \"$@\"\n",
		"sleep":        "note \"sleep $*\"\n",
	}
	return b
}

// homeRunsAs is a stand-in for a program that runs another as some user,
// which notes its name and options in RUNS and the umask it runs with in
// UMASK, and runs what follows the word given.
func homeRunsAs(program, end string) string {
	return "RUNS=" + program + "\nUMASK=$(umask)\nwhile [ $# -gt 0 ] && [ \"$1\" != " + end + " ]; do\n\tRUNS=\"$RUNS $1\"\n\tshift\ndone\n" +
		"[ $# -gt 0 ] || exit 3\nshift\nexport RUNS UMASK\nexec \"$@\"\n"
}

// at is where a path of the container is on this machine.
func (b *homeBox) at(path string) string { return filepath.Join(b.root, path) }

func (b *homeBox) mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(b.at(dir), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (b *homeBox) write(t *testing.T, file, text string) {
	t.Helper()
	b.mkdir(t, filepath.Dir(file))
	if err := os.WriteFile(b.at(file), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// read is a file as the container's programs see it: what it says of the
// box's directory, it says of the container's files.
func (b *homeBox) read(t *testing.T, file string) (text string, mode fs.FileMode, ok bool) {
	t.Helper()
	info, err := os.Stat(b.at(file))
	if errors.Is(err, fs.ErrNotExist) {
		return "", 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(b.at(file))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), b.root, ""), info.Mode().Perm(), true
}

// homeArgs are the arguments the image's program is started with here,
// which have to reach it as they are.
var homeArgs = []string{"one two", "--", "-three"}

// homeProcess is the number of a process in a path of /proc.
var homeProcess = regexp.MustCompile(`/proc/\d+/`)

// start runs the shell once, with a stand-in for the image's program, and
// returns the environment that program ran with and the lines noted. ok is
// false on a machine without what the shell needs.
func (b *homeBox) start(t *testing.T) (env map[string]string, noted []string, ok bool, err error) {
	t.Helper()
	if b.bin == "" {
		if b.bin, ok = homeBin(t, b.fakes, append([]string{"env"}, b.real...)...); !ok {
			return nil, nil, false, nil
		}
	} else {
		for name, script := range b.fakes {
			if b.made[name] != script {
				homeScript(t, b.bin, name, script)
			}
		}
	}
	b.made = maps.Clone(b.fakes)
	cmd := exec.Command("/bin/sh", slices.Concat([]string{"-c", b.script, b.name, "image"}, homeArgs)...)
	cmd.Dir = b.at(b.dir)
	cmd.Env = slices.Concat([]string{"PATH=" + b.bin, "BOX=" + b.root}, b.vars)
	out, err := cmd.Output()
	for _, line := range homeLines(t, b.at("log")) {
		line = strings.ReplaceAll(line, b.root, "")
		noted = append(noted, homeProcess.ReplaceAllString(line, "/proc/$$$$/"))
	}
	if rerr := os.Remove(b.at("log")); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		t.Fatal(rerr)
	}
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		err = fmt.Errorf("%w: %s", err, exit.Stderr)
	}
	return homeVarsOf(string(out)), noted, true, err
}

// homeStep is what the lines of shell one of the apps starts with do.
type homeStep struct {
	// group is the variable the image takes the group of the share in.
	group string
	// owner is who the app's volumes are given to, where they are root's,
	// and runs what the image's program is run by as that user. umask is
	// the one it runs with, where the share's users are to change what it
	// writes.
	owner, runs, umask string
	// image are the files of the image's the lines read or run, and paths
	// further ones they name. dir is the directory they start in.
	image map[string]string
	paths []string
	dir   string
	// real are the programs of this machine the lines need, and fakes the
	// stand-ins for the image's own.
	real  []string
	fakes map[string]string
	// files are the settings they write, and first what they run on the
	// first start alone, and always at every start.
	files         []homeFile
	first, always []string
}

// homeFile is a file an app's first start writes: with these lines, which
// hold what was asked for at install, and as no other user of the server
// may read when one of them is a secret. It is left alone once it is
// there, unless each start writes it.
type homeFile struct {
	path      string
	lines     []string
	secret    bool
	everyTime bool
}

// homeUser runs an image's program as user 1000 with util-linux's setpriv.
const homeUser = "setpriv --reuid 1000 --regid 1000 --clear-groups"

// homeRoutes are a container's routes as the kernel tells them, with the
// gateway 172.20.0.1.
const homeRoutes = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
	"eth0\t00000000\t010014AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" +
	"eth0\t000014AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n"

// homeSteps are the apps, by name, whose container starts with such lines.
var homeSteps = map[string]homeStep{
	// Those that only run in the group of the share they work with.
	"radarr":      {group: "PGID"},
	"sonarr":      {group: "PGID"},
	"lidarr":      {group: "PGID"},
	"bazarr":      {group: "PGID"},
	"medusa":      {group: "PGID"},
	"calibre":     {group: "PGID"},
	"calibre-web": {group: "PGID"},
	"metube":      {group: "PGID"},
	"tdarr":       {group: "PGID"},
	"photoprism":  {group: "PHOTOPRISM_GID"},
	"emby":        {group: "GIDLIST", owner: "2:2"},
	"handbrake": {
		group: "GROUP_ID",
		real:  []string{"mkdir"},
		first: []string{
			"chown 1000:" + homeShareGID + " /storage/handbrake", "chmod 2775 /storage/handbrake",
			"chown 1000:" + homeShareGID + " /storage/handbrake/watch", "chmod 2775 /storage/handbrake/watch",
			"chown 1000:" + homeShareGID + " /storage/handbrake/output", "chmod 2775 /storage/handbrake/output",
		},
	},
	// Those that download find their folders on the share, and open to
	// nobody without the password chosen at install.
	"sabnzbd": {
		group: "PGID",
		files: []homeFile{{path: "/config/sabnzbd.ini", secret: true, lines: []string{
			"username = admin", "password = Lanterns7Harbour",
			"download_dir = /data/downloads/incomplete", "complete_dir = /data/downloads/complete",
		}}},
	},
	"nzbget": {
		group: "PGID",
		image: map[string]string{"/app/nzbget/share/nzbget/nzbget.conf": "MainDir=~/downloads\nDestDir=${MainDir}/dst\nInterDir=${MainDir}/inter\nControlUsername=nzbget\nFormAuth=no\nUMask=1000\n"},
		real:  []string{"sed"},
		files: []homeFile{{path: "/config/nzbget.conf", lines: []string{
			"MainDir=/config", "DestDir=/data/downloads/complete", "InterDir=/data/downloads/incomplete", "ControlUsername=nzbget", "FormAuth=yes", "UMask=002",
		}}},
	},
	"qbittorrent": {
		group: "PGID",
		real:  []string{"mkdir"},
		files: []homeFile{{path: "/config/qBittorrent/config/qBittorrent.conf", lines: []string{
			`Session\DefaultSavePath=/data/downloads/complete`, `Session\TempPath=/data/downloads/incomplete`, `Session\Port=6881`,
		}}},
	},
	"transmission": {
		group: "PGID",
		image: map[string]string{"/defaults/settings.json": "{\n    \"download-dir\": \"/downloads/complete\",\n    \"incomplete-dir\": \"/downloads/incomplete\",\n    \"watch-dir\": \"/watch\"\n}\n"},
		real:  []string{"sed"},
		files: []homeFile{{path: "/config/settings.json", lines: []string{
			`"download-dir": "/data/downloads/complete",`, `"incomplete-dir": "/data/downloads/incomplete",`, `"watch-dir": "/data/downloads/watch"`,
		}}},
	},
	"deluge": {
		group: "PGID",
		image: map[string]string{"/defaults/core.conf": "{\n    \"download_location\": \"/downloads\",\n    \"listen_ports\": [\n        6881,\n        6891\n    ],\n    \"listen_random_port\": 51765,\n    \"move_completed_path\": \"/downloads\",\n    \"random_port\": true\n}\n"},
		real:  []string{"sed"},
		files: []homeFile{{path: "/config/core.conf", lines: []string{
			`"download_location": "/data/downloads/complete",`, "58946,", "58946", `"listen_random_port": 51765,`, `"random_port": false`,
		}}},
	},
	"lazylibrarian": {
		group: "PGID",
		image: map[string]string{"/defaults/config.ini": "[General]\nlogdir = /config/log\nebook_dir = /books\ndownload_dir = /downloads\n"},
		real:  []string{"sed"},
		files: []homeFile{{path: "/config/config.ini", lines: []string{"logdir = /config/log", "ebook_dir = /data/books", "download_dir = /data/downloads/complete"}}},
	},
	"tvheadend": {
		group: "PGID",
		image: map[string]string{"/defaults/7a5edfbe189851e5b1d1df19c93962f0": "{\n\t\"enabled\": true,\n\t\"storage\": \"/recordings/\",\n\t\"storage-mfree\": 1000\n}\n"},
		paths: []string{"/defaults"},
		real:  []string{"mkdir", "sed"},
		files: []homeFile{{path: "/config/dvr/config/7a5edfbe189851e5b1d1df19c93962f0", lines: []string{`"storage": "/data/recordings/",`}}},
	},
	"resilio-sync": {
		group: "PGID",
		real:  []string{"cat"},
		files: []homeFile{{path: "/config/sync.conf", secret: true, lines: []string{
			`"login": "admin",`, `"password": "Lanterns7Harbour",`, `"allow_empty_password": false,`, `"directory_root": "/share/",`,
		}}},
	},
	// Those whose program runs as a user of the image's own, who gets the
	// app's volumes first.
	"openclaw": {
		owner: "1000:1000", runs: homeUser,
		image: map[string]string{"/proc/net/route": homeRoutes},
		real:  []string{"awk", "sed"},
		files: []homeFile{{path: "/home/node/.openclaw/openclaw.json", lines: []string{
			`{"gateway": {"mode": "local", "bind": "lan", "port": 18789, "auth": {"mode": "token"}, "publicOrigin": "https://claw.example.test", "trustedProxies": ["172.20.0.1"]}}`,
		}}},
		first: []string{"chmod 600 /home/node/.openclaw/openclaw.json"},
	},
	"seerr":             {owner: "1000:1000", runs: "su node"},
	"password-pusher":   {owner: "1000:1000", runs: "su pwpusher"},
	"jenkins":           {owner: "1000:1000", runs: homeUser},
	"authentik":         {owner: "1000:1000", runs: homeUser},
	"wikijs":            {owner: "1000:1000", runs: homeUser},
	"directus":          {owner: "1000:1000", runs: "su node"},
	"n8n":               {owner: "node:node", runs: "su node"},
	"grafana":           {owner: "472:0", runs: "su grafana"},
	"teslamate-grafana": {owner: "472:0", runs: "su grafana"},
	"youtrack":          {owner: "13001:13001", runs: "chroot --userspec=13001:13001 --groups= --skip-chdir", paths: []string{"/opt/youtrack"}},
	// These open the container's output by its name, which only its owner
	// may do.
	"firefly-iii": {
		owner: "33:33", runs: "setpriv --reuid 33 --regid 33 --clear-groups",
		always: []string{"chown 33 /proc/$$/fd/1 /proc/$$/fd/2"},
	},
	"homer":      {owner: "1000:1000", runs: "su lighttpd", always: []string{"chown 1000 /proc/$$/fd/1 /proc/$$/fd/2"}},
	"privatebin": {owner: "65534:82", runs: "s6-setuidgid 65534:82", always: []string{"chown 65534 /proc/$$/fd/1 /proc/$$/fd/2"}},
	// These two work with a share's files as well, in its group.
	"cloudcmd":  {owner: "1000:1000", runs: "setpriv --reuid 1000 --regid " + homeShareGID + " --clear-groups", umask: "2"},
	"sickchill": {owner: "1000:1000", runs: "setpriv --reuid 1000 --regid " + homeShareGID + " --clear-groups", umask: "2"},
	"sftpgo":    {owner: "1000:1000", runs: "setpriv --reuid 1000 --regid " + homeShareGID + " --clear-groups"},
	"code-server": {
		owner: "1000:1000", runs: homeUser,
		image: map[string]string{"/etc/skel/.profile": "# ~/.profile\n", "/etc/skel/.bashrc": "# ~/.bashrc\n"},
		paths: []string{"/etc/skel"},
		real:  []string{"cp"},
		files: []homeFile{{path: "/home/coder/.profile", lines: []string{"# ~/.profile"}}, {path: "/home/coder/.bashrc", lines: []string{"# ~/.bashrc"}}},
	},
	"node-red": {
		owner: "1000:0", runs: "su node-red",
		image: map[string]string{"/usr/src/node-red/node_modules/node-red/settings.js": homeNodeRed},
		real:  []string{"cp", "cat", "mv"},
		files: []homeFile{{path: "/data/settings.js", lines: []string{`flowFile: "flows.json",`, "module.exports.adminAuth = {"}}},
	},
	"verdaccio": {
		owner: "10001", runs: "su verdaccio",
		real: []string{"cat"},
		// The password is given to openssl on its input, where no other
		// process can read it as one of its arguments.
		fakes: map[string]string{"openssl": "[ \"$*\" = 'passwd -apr1 -stdin' ] || exit 3\nprintf '$apr1$%s\\n' \"$(cat)\"\n"},
		files: []homeFile{
			{path: "/verdaccio/conf/config.yaml", lines: []string{"max_users: -1", "storage: /verdaccio/storage/data", "file: /verdaccio/storage/htpasswd"}},
			{path: "/verdaccio/storage/htpasswd", lines: []string{"admin:$apr1$Lanterns7Harbour"}, secret: true},
		},
	},
	"prometheus": {
		owner: "nobody:nobody", runs: "su nobody",
		real:  []string{"cat"},
		files: []homeFile{{path: "/etc/prometheus/prometheus.yml", lines: []string{"time: 30d", `- targets: ["localhost:9090"]`}}},
	},
	"odoo": {
		owner: "odoo:odoo", runs: "setpriv --reuid odoo --regid odoo --init-groups",
		real:  []string{"cat"},
		files: []homeFile{{path: "/etc/odoo/odoo.conf", secret: true, lines: []string{"admin_passwd = Wh4leRidgeLantern93", "proxy_mode = True", "data_dir = /var/lib/odoo"}}},
	},
	// The rest change user themselves, or need not.
	"shaarli": {
		owner: "nginx:nginx",
		image: map[string]string{"/etc/nginx/nginx.conf": homeNginx},
		real:  []string{"grep", "sed", "mv"},
		files: []homeFile{{path: "/etc/nginx/nginx.conf", lines: []string{
			"http { set_real_ip_from 10.0.0.0/8; set_real_ip_from 172.16.0.0/12; set_real_ip_from 192.168.0.0/16; set_real_ip_from fd00::/8; real_ip_header X-Forwarded-For;",
			"user nginx nginx;", "daemon off;",
		}}},
	},
	"lm-studio": {always: []string{"chown 911:911 /config/.lmstudio /config/.lmstudio/models"}},
	"wallabag": {
		owner: "nobody:",
		image: map[string]string{"/entrypoint.sh": "note \"entrypoint.sh $*\"\n"},
		paths: []string{"/var/www/wallabag"},
	},
	"gogs": {
		real: []string{"mkdir", "cat"},
		files: []homeFile{{path: "/data/gogs/conf/app.ini", lines: []string{
			"DOMAIN = gogs.example.test", "EXTERNAL_URL = https://gogs.example.test/", "SSH_PORT = 2224", "DISABLE_REGISTRATION = true",
		}}},
	},
	"ntfy": {
		real:  []string{"rm"},
		fakes: map[string]string{"ntfy": "[ \"$NTFY_PASSWORD\" = Lanterns7Harbour ] || exit 3\nnote \"ntfy $*\"\n"},
		files: []homeFile{{path: "/var/lib/ntfy/user.db", secret: true}},
		first: []string{"ntfy user add --role=admin admin"},
	},
	"mosquitto": {
		owner: "1883:1883",
		real:  []string{"cat"},
		fakes: map[string]string{"mosquitto_passwd": "note \"mosquitto_passwd $*\"\n"},
		files: []homeFile{{path: "/mosquitto/config/mosquitto.conf", lines: []string{"listener 1883", "allow_anonymous false", "password_file /mosquitto/config/passwords"}}},
		first: []string{"mosquitto_passwd -b -c /mosquitto/config/passwords mqtt Lanterns7Harbour"},
	},
	"synapse": {
		image: map[string]string{"/start.py": "#!/bin/sh\nnote \"start.py $*\"\n: > \"$BOX/data/homeserver.yaml\"\n"},
		real:  []string{"cat"},
		files: []homeFile{{path: "/data/install.yaml", secret: true, everyTime: true, lines: []string{
			`public_baseurl: "https://matrix.example.test/"`, `password: "N1ghtTrainToLisbon26"`, "host: synapse-postgres",
		}}},
		first:  []string{"start.py generate"},
		always: []string{"chown 991:991 /data/install.yaml"},
	},
	"matomo": {
		dir:   "/var/www/html",
		paths: []string{"/usr/src/matomo"},
		real:  []string{"mkdir", "cat"},
		files: []homeFile{{path: "/var/www/html/config/common.config.ini.php", lines: []string{"; <?php exit; ?> DO NOT REMOVE THIS LINE", "enable_auto_update = 0"}}},
		first: []string{"chown www-data:www-data config config/common.config.ini.php"},
	},
	"unifi-mongodb": {
		image: map[string]string{"/docker-entrypoint-initdb.d/.keep": ""},
		paths: []string{"/docker-entrypoint-initdb.d"},
		real:  []string{"cat"},
		files: []homeFile{{path: "/docker-entrypoint-initdb.d/unifi.js", everyTime: true, lines: []string{
			`user: "unifi",`, "pwd: process.env.MONGO_INITDB_ROOT_PASSWORD,", `{ db: "unifi", role: "dbOwner" },`,
		}}},
	},
	"unifi": {
		// The database answers the third time it is asked.
		fakes:  map[string]string{"nc": "note \"nc $*\"\necho >> \"$BOX/asked\"\n[ \"$(cat \"$BOX/asked\" | wc -l)\" -ge 3 ]\n"},
		real:   []string{"cat", "wc"},
		first:  []string{"nc -z -w 2 unifi-mongodb 27017", "sleep 2", "nc -z -w 2 unifi-mongodb 27017", "sleep 2"},
		always: []string{"nc -z -w 2 unifi-mongodb 27017"},
	},
}

// homeOwnSteps are the apps that start with such lines whose own checks,
// in homeChecks, run them.
var homeOwnSteps = []string{
	"adguard-home", "audiobookshelf", "firefly-iii-jobs", "home-assistant", "immich-server", "navidrome", "paperless-ngx", "plex", "syncthing",
}

// checkStep checks what the lines an app's container starts with do, as
// homeSteps says. On the first start they give the app's volumes to the
// image's user, take the group of its share, and write its settings; on
// the next they leave those as they are. The image's program gets its
// arguments whole each time, and doesn't start when the share's group
// can't be read.
func (h *homeEnv) checkStep(t *testing.T, app *homeApp) {
	t.Helper()
	c, _ := h.container(t, app)
	name := app.Spec.Name
	step, known := homeSteps[name]
	if len(c.Entrypoint) < 2 || c.Entrypoint[0] != "/bin/sh" && c.Entrypoint[0] != "/bin/bash" {
		if known {
			t.Errorf("%s starts with %q, not with the lines of shell checked here", name, c.Entrypoint)
		}
		return
	}
	if !known {
		if !slices.Contains(homeOwnSteps, name) {
			t.Errorf("nothing checks what %s starts with: %q", name, c.Entrypoint)
		}
		return
	}
	b := newHomeBox(t, c, step.image, step.paths...)
	if step.dir != "" {
		b.dir = step.dir
	}
	b.real = step.real
	maps.Copy(b.fakes, step.fakes)
	var share string
	var volumes []string
	for _, v := range app.Spec.Volumes {
		switch v.Type {
		case containers.VolumeShare:
			share = v.Path
		case containers.VolumeData:
			volumes = append(volumes, v.Path)
		}
	}
	if share != "" {
		if _, set := homeVars(c)[step.group]; set {
			t.Errorf("%s's container is given %s beforehand", name, step.group)
		}
		b.fakes["stat"] = "exit 1\n"
		env, _, ok, err := b.start(t)
		if !ok {
			return
		}
		if err == nil {
			t.Errorf("%s starts without the group of its share, with %s=%q", name, step.group, env[step.group])
		}
		b.fakes["stat"] = homeStat(map[string]string{"-c %g " + b.at(share): homeShareGID})
	}
	for i, start := range []string{"its first start", "a start again"} {
		env, noted, ok, err := b.start(t)
		if !ok {
			return
		}
		if err != nil {
			t.Errorf("on %s %s doesn't start: %v", start, name, err)
			return
		}
		if want := "[" + strings.Join(homeArgs, "][") + "]"; env["IMAGE"] != want {
			t.Errorf("on %s %s's program is given %s, not %s", start, name, env["IMAGE"], want)
		}
		if step.group != "" && env[step.group] != homeShareGID {
			t.Errorf("on %s %s runs with %s=%q, not the share's group %s", start, name, step.group, env[step.group], homeShareGID)
		}
		runs := env["RUNS"]
		if user := env["SU_USER"]; user != "" {
			runs = "su " + user
		}
		if runs != step.runs || step.umask != "" && strings.TrimLeft(env["UMASK"], "0") != step.umask {
			t.Errorf("on %s %s's program is run by %q with the umask %s, not by %q", start, name, runs, env["UMASK"], step.runs)
		}
		var given []string
		for j, line := range noted {
			if rest, ok := strings.CutPrefix(line, "find "); ok {
				given = append(given, strings.ReplaceAll(rest, "busybox ", ""))
				noted[j] = ""
			}
		}
		noted = slices.DeleteFunc(noted, func(line string) bool { return line == "" })
		if step.owner == "" {
			if len(given) != 0 {
				t.Errorf("on %s %s goes through its volumes: %q", start, name, given)
			}
		} else {
			paths, rest, _ := strings.Cut(strings.Join(given, "\n"), " -user ")
			got := strings.Fields(paths)
			// What is in a volume mounted inside another is gone through
			// with the other.
			missing := slices.DeleteFunc(slices.Clone(volumes), func(v string) bool {
				return slices.ContainsFunc(got, func(dir string) bool { return v == dir || strings.HasPrefix(v, dir+"/") })
			})
			if len(missing) != 0 || rest != "0 -exec chown -h "+step.owner+" {} +" {
				t.Errorf("on %s %s gives away %q, without its volumes %q, or not to %s", start, name, given, missing, step.owner)
			}
		}
		want := step.always
		if i == 0 {
			want = slices.Concat(step.first, step.always)
		}
		if !slices.Equal(noted, want) {
			t.Errorf("on %s %s runs %q, not %q", start, name, noted, want)
		}
		for _, f := range step.files {
			text, mode, ok := b.read(t, f.path)
			if !ok {
				t.Errorf("on %s %s doesn't write %s", start, name, f.path)
				continue
			}
			if f.secret && mode&0o077 != 0 {
				t.Errorf("%s writes a secret to %s for others to read: %s", name, f.path, mode)
			}
			lines := strings.Split(text, "\n")
			for j, line := range lines {
				lines[j] = strings.TrimSpace(line)
			}
			if i > 0 && !f.everyTime {
				if !slices.Contains(lines, "changed since") {
					t.Errorf("on %s %s writes %s anew:\n%s", start, name, f.path, text)
				}
				continue
			}
			for _, line := range f.lines {
				if !slices.Contains(lines, line) {
					t.Errorf("on %s %s writes no line %q to %s:\n%s", start, name, line, f.path, text)
				}
			}
			if err := os.WriteFile(b.at(f.path), []byte("changed since\n"), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	if own := homeStepChecks[name]; own != nil {
		own(t, c, step)
	}
}

// homeStepChecks check what else some of those lines do.
var homeStepChecks = map[string]func(t *testing.T, c system.ContainerSpec, step homeStep){
	// OpenClaw takes the visitor's address from the gateway alone, which
	// the edge reaches it from, so it doesn't start without one to name.
	"openclaw": func(t *testing.T, c system.ContainerSpec, step homeStep) {
		b := newHomeBox(t, c, map[string]string{"/proc/net/route": strings.Join(strings.SplitAfter(homeRoutes, "\n")[:1], "")})
		b.real = step.real
		if _, _, ok, err := b.start(t); ok && err == nil {
			t.Error("OpenClaw starts without a gateway to trust")
		}
		if _, _, ok := b.read(t, "/home/node/.openclaw/openclaw.json"); ok {
			t.Error("without a gateway OpenClaw leaves settings behind, which its next start would keep")
		}
	},
	// The administrator is made with the file that holds the users, so a
	// file without one isn't left behind.
	"ntfy": func(t *testing.T, c system.ContainerSpec, step homeStep) {
		b := newHomeBox(t, c, nil)
		b.real = step.real
		b.fakes["ntfy"] = "exit 1\n"
		_, _, ok, err := b.start(t)
		if !ok {
			return
		}
		if _, _, left := b.read(t, "/var/lib/ntfy/user.db"); err == nil || left {
			t.Errorf("ntfy starts without its administrator (%v), or leaves a file of users without one: %v", err, left)
		}
	},
	// An upgrade migrates wallabag's database before it starts.
	"wallabag": func(t *testing.T, c system.ContainerSpec, step homeStep) {
		b := newHomeBox(t, c, step.image, step.paths...)
		b.write(t, "/var/www/wallabag/data/db/wallabag.sqlite", "SQLite format 3")
		_, noted, ok, err := b.start(t)
		if ok && (err != nil || !slices.Contains(noted, "entrypoint.sh migrate")) {
			t.Errorf("wallabag starts without migrating its database: %q, %v", noted, err)
		}
	},
	// nginx doesn't start with a setting it is given twice, so what the
	// first start wrote is left alone by the next ones.
	"shaarli": func(t *testing.T, c system.ContainerSpec, step homeStep) {
		b := newHomeBox(t, c, step.image)
		b.real = step.real
		var wrote [2]string
		for i := range wrote {
			if _, _, ok, err := b.start(t); !ok || err != nil {
				return
			}
			wrote[i], _, _ = b.read(t, "/etc/nginx/nginx.conf")
		}
		if wrote[0] != wrote[1] || strings.Count(wrote[1], "real_ip_header") != 1 {
			t.Errorf("Shaarli's nginx starts with\n%s\nand then with\n%s", wrote[0], wrote[1])
		}
	},
	"node-red": homeNodeRedSignIn,
	"matomo":   homeMatomoUpgrade,
	// MongoDB runs its first script in its own shell, as JavaScript.
	"unifi-mongodb": func(t *testing.T, c system.ContainerSpec, step homeStep) {
		b := newHomeBox(t, c, step.image, step.paths...)
		b.real = step.real
		if _, _, ok, err := b.start(t); !ok || err != nil {
			return
		}
		var made struct {
			User, Pwd string
			Roles     []any
		}
		out, ok := homeNode(t, `const made = []; globalThis.db = { getSiblingDB: name => ({ createUser: user => made.push({ name, ...user }) }) };
require(process.argv[1]); if (made.length !== 1 || made[0].name !== "admin") process.exit(1); console.log(JSON.stringify(made[0]));`,
			[]string{"MONGO_INITDB_ROOT_PASSWORD=N1ghtTrainToLisbon26"}, b.at("/docker-entrypoint-initdb.d/unifi.js"))
		if !ok {
			return
		}
		if err := json.Unmarshal(out, &made); err != nil || made.User != "unifi" || made.Pwd != "N1ghtTrainToLisbon26" || len(made.Roles) != 5 {
			t.Errorf("MongoDB makes UniFi's user as %s: %v", out, err)
		}
	},
}

// homeNode runs a line of JavaScript with the arguments given, and returns
// what it printed; ok is false on a machine without Node.js.
func homeNode(t *testing.T, script string, vars []string, args ...string) (out []byte, ok bool) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("what needs node isn't run on this machine")
		return nil, false
	}
	cmd := exec.Command(node, append([]string{"-e", script}, args...)...)
	cmd.Dir, cmd.Env = t.TempDir(), vars
	out, err = cmd.Output()
	if err != nil {
		msg := ""
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			msg = string(exit.Stderr)
		}
		t.Errorf("node: %v\n%s", err, msg)
		return nil, false
	}
	return out, true
}

// homeNginx is the shape of nginx's settings in Shaarli's image.
const homeNginx = "user nginx nginx;\ndaemon off;\n\nhttp {\n    include            mime.types;\n\n    server {\n        listen      80;\n    }\n}\n"

// homeNodeRed is the shape of the settings Node-RED's image comes with.
const homeNodeRed = "module.exports = {\n    flowFile: \"flows.json\",\n    uiPort: process.env.PORT || 1880,\n}\n"

// homeNodeRedSignIn checks that Node-RED's editor, which is open to anyone
// as the image comes, lets in who signs in with the name and password
// chosen at install, and nobody else.
func homeNodeRedSignIn(t *testing.T, c system.ContainerSpec, step homeStep) {
	t.Helper()
	b := newHomeBox(t, c, step.image)
	b.real = step.real
	if _, _, ok, err := b.start(t); !ok || err != nil {
		return
	}
	const tries = `(async () => {
	const { flowFile, adminAuth: auth } = require(process.argv[1]);
	const right = process.env.NODE_RED_PASSWORD, got = [];
	for (const [name, password] of [["admin", right], ["admin", "wrong"], ["admin", ""], ["admin", undefined], ["ana", right]])
		got.push(Boolean(await auth.authenticate(name, password)));
	const user = await auth.users("admin");
	console.log(JSON.stringify({ flowFile, type: auth.type, got, admin: user && user.permissions, ana: Boolean(await auth.users("ana")) }));
})();`
	out, ok := homeNode(t, tries, b.vars, b.at("/data/settings.js"))
	if !ok {
		return
	}
	want := `{"flowFile":"flows.json","type":"credentials","got":[true,false,false,false,false],"admin":"*","ana":false}`
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("Node-RED's editor lets people in as %s, not %s", got, want)
	}
	// Without a password among the app's variables nobody gets in.
	out, ok = homeNode(t, strings.Replace(tries, "const right = process.env.NODE_RED_PASSWORD", "const right = undefined", 1), []string{"NODE_RED_USERNAME=admin"}, b.at("/data/settings.js"))
	if ok && !strings.Contains(string(out), `"got":[false,false,false,false,false]`) {
		t.Errorf("without a password Node-RED's editor lets people in as %s", out)
	}
}

// homeMatomoUpgrade checks that Matomo's files, which its image only
// copies to an empty volume, are replaced by those of a newer image, and
// not by those of the same or an older one, as a restored backup may hold.
func homeMatomoUpgrade(t *testing.T, c system.ContainerSpec, step homeStep) {
	t.Helper()
	version := func(v string) string {
		return "<?php\nfinal class Version\n{\n    public const VERSION = '" + v + "';\n}\n"
	}
	for _, u := range []struct {
		there, image string
		copied       bool
	}{{"5.9.0", "6.0.0", true}, {"5.9.2", "5.10.0", true}, {"6.0.0", "6.0.0", false}, {"6.0.1", "6.0.0", false}} {
		b := newHomeBox(t, c, map[string]string{"/usr/src/matomo/matomo.php": "new", "/usr/src/matomo/core/Version.php": version(u.image)}, step.paths...)
		b.dir, b.real = step.dir, append([]string{"sed", "sort", "tail", "tar"}, step.real...)
		b.write(t, "/var/www/html/matomo.php", "old")
		b.write(t, "/var/www/html/core/Version.php", version(u.there))
		b.write(t, "/var/www/html/config/config.ini.php", "[database]")
		_, noted, ok, err := b.start(t)
		if !ok {
			return
		}
		text, _, _ := b.read(t, "/var/www/html/matomo.php")
		settings, _, _ := b.read(t, "/var/www/html/config/config.ini.php")
		given := slices.Contains(noted, "chown -R www-data:www-data .")
		if err != nil || (text == "new") != u.copied || given != u.copied || settings != "[database]" {
			t.Errorf("with Matomo %s in its volume and %s in the image, its files are %s, given to its user: %v, and its settings %q: %v", u.there, u.image, text, given, settings, err)
		}
	}
}

// homeFireflyJobs checks the loop that has Firefly III run its daily jobs.
// It asks with the token Firefly III was given, after an hour each time,
// and goes on asking when Firefly III doesn't answer.
func homeFireflyJobs(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
	t.Helper()
	c, _ := h.container(t, apps["jobs"])
	if !slices.Equal(c.Entrypoint, []string{"/bin/sh", "-c"}) || len(c.Command) != 1 {
		t.Errorf("Firefly III's jobs run with %q %q, not as one script of the shell's", c.Entrypoint, c.Command)
		return
	}
	log := filepath.Join(t.TempDir(), "log")
	note := "printf '%s\\n' \"$0 $*\" >> " + homeQuote(log) + "\n"
	bin, ok := homeBin(t, map[string]string{
		// The third hour doesn't pass.
		"sleep": note + "[ \"$(grep -c sleep " + homeQuote(log) + ")\" -lt 3 ]\n",
		"curl":  note + "exit 22\n",
	}, "grep")
	if !ok {
		return
	}
	cmd := exec.Command("/bin/sh", "-c", c.Command[0])
	cmd.Env = append([]string{"PATH=" + bin}, c.Env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("Firefly III's jobs stop: %v: %s", err, out)
	}
	main, _ := h.container(t, apps["app"])
	token := homeVars(main)["STATIC_CRON_TOKEN"]
	ask := "curl -fsS http://firefly-iii:8080/api/v1/cron/" + token
	var got []string
	for _, line := range homeLines(t, log) {
		got = append(got, filepath.Base(line[:strings.Index(line, " ")])+line[strings.Index(line, " "):])
	}
	if want := []string{"sleep 3600", ask, "sleep 3600", ask, "sleep 3600"}; token == "" || !slices.Equal(got, want) {
		t.Errorf("Firefly III's jobs run %q, not %q", got, want)
	}
}

// homeAdGuard checks how AdGuard Home gets its administrator. Until it has
// one it waits for whoever opens its setup page first, so the container
// goes through the setup on its own address before anyone can reach it,
// once, and only then starts AdGuard Home for good.
func homeAdGuard(t *testing.T, h *homeEnv, apps map[string]*homeApp) {
	t.Helper()
	c, _ := h.container(t, apps["app"])
	const conf = "/opt/adguardhome/conf/AdGuardHome.yaml"
	// The program itself: in setup it notes how it was started and waits
	// to be stopped, as a program does that listens, and answers from then
	// on.
	const image = `case "$*" in
*--web-addr*)
	note "image $*"
	: > "$BOX/listens"
	exec sleeps 5 > /dev/null 2>&1
	;;
esac
IMAGE=$(printf '[%s]' "$@")
export IMAGE
exec env
`
	const wget = `[ -e "$BOX/listens" ] || exit 4
for last; do :; done
case $last in
http://127.0.0.1:3001/control/install/get_addresses) ;;
http://127.0.0.1:3001/control/install/configure)
	while [ $# -gt 0 ]; do
		if [ "$1" = --post-data ]; then printf '%s' "$2" > "$BOX/posted"; fi
		shift
	done
	: > "$BOX/opt/adguardhome/conf/AdGuardHome.yaml"
	;;
*) exit 4 ;;
esac
note "wget $last"
`
	b := newHomeBox(t, c, nil)
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Log("what needs sleep isn't run on this machine")
		return
	}
	b.fakes["image"], b.fakes["wget"], b.fakes["sleeps"] = image, wget, "exec "+homeQuote(sleep)+" \"$@\"\n"
	env, noted, ok, err := b.start(t)
	if !ok {
		return
	}
	want := []string{
		"image " + strings.Join(homeArgs, " ") + " --web-addr 127.0.0.1:3001",
		"wget http://127.0.0.1:3001/control/install/get_addresses",
		"wget http://127.0.0.1:3001/control/install/configure",
	}
	// It asks once a second until the setup answers.
	got := slices.DeleteFunc(slices.Clone(noted), func(line string) bool { return line == "sleep 1" })
	if err != nil || !slices.Equal(got, want) || env["IMAGE"] != "["+strings.Join(homeArgs, "][")+"]" {
		t.Errorf("AdGuard Home's first start runs %q and then %q: %v", noted, env["IMAGE"], err)
	}
	raw, _, _ := b.read(t, "/posted")
	var posted, setup map[string]any
	if err := json.Unmarshal([]byte(raw), &posted); err != nil {
		t.Errorf("AdGuard Home is set up with %q: %v", raw, err)
	}
	if err := json.Unmarshal([]byte(`{"web": {"ip": "0.0.0.0", "port": 3000}, "dns": {"ip": "0.0.0.0", "port": 53}, "username": "admin", "password": "Lanterns7Harbour"}`), &setup); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(posted, setup) {
		t.Errorf("AdGuard Home is set up with %v, not %v", posted, setup)
	}
	if _, noted, _, err := b.start(t); err != nil || len(noted) != 0 {
		t.Errorf("a start again of AdGuard Home runs %q: %v", noted, err)
	}
	// It doesn't start for good when its setup is refused.
	b = newHomeBox(t, c, nil)
	b.fakes["image"], b.fakes["wget"], b.fakes["sleeps"] = image, "[ -e \"$BOX/listens\" ] || exit 4\ncase \"$*\" in *configure) exit 8 ;; esac\n", "exec "+homeQuote(sleep)+" \"$@\"\n"
	if env, _, _, err := b.start(t); err == nil {
		t.Errorf("AdGuard Home starts without its administrator: %v", env["IMAGE"])
	}
	if _, _, there := b.read(t, conf); there {
		t.Errorf("the test leaves %s behind", conf)
	}
}
