package databases

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Adminer runs as a small PHP service of its own on loopback, which the
// edge publishes at a host name of its own, so its pages never share an
// origin with the panel. It signs people in only with one-time tickets the
// panel leaves for it, so it has no password form anyone could try.
const (
	adminerOSUser  = "racksail-adminer"
	adminerUnit    = "racksail-adminer.service"
	adminerRoot    = dataRoot + "/adminer"
	adminerWWW     = adminerRoot + "/www"
	adminerTickets = adminerRoot + "/tickets"
	adminerSession = adminerRoot + "/sessions"
	adminerPort    = 8732
	adminerPHP     = "/usr/bin/php8.4"
	// ticketLifetime is how long a link from the panel can be used, once.
	ticketLifetime = 2 * time.Minute
	// sessionLifetime is how long an Adminer session lasts unused. Its
	// file holds the database password it signed in with, so PHP removes
	// it after that, and so does every new ticket.
	sessionLifetime = 30 * time.Minute
)

var hostPattern = lazyregexp.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// adminerEntry is Adminer's front page as the edge reaches it: it turns a
// fresh ticket into Adminer's own sign-in, refuses every other one, and
// keeps a session to the server and user its ticket named.
const adminerEntry = `<?php
// Managed by Racksail. Changes made here are overwritten.
//
// Adminer signs people in only with a one-time link from the Racksail
// panel. The link names a ticket the panel left here with the server and
// the user to sign in as; a ticket is used once and lasts two minutes.
declare(strict_types=1);

const RACKSAIL_TICKETS = '@TICKETS@';
const RACKSAIL_SESSION_HOURS = 8;

function racksail_refuse(string $message): void
{
    http_response_code(403);
    header('Content-Type: text/html; charset=utf-8');
    header("Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'");
    echo '<!doctype html><meta charset="utf-8"><title>Adminer</title>',
        '<p style="font-family:sans-serif;margin:3em auto;max-width:32em">',
        htmlspecialchars($message, ENT_QUOTES, 'UTF-8'), '</p>';
    exit;
}

function racksail_ticket(string $id): ?array
{
    if (!preg_match('/^[A-Za-z0-9_-]{43}$/', $id)) {
        return null;
    }
    $file = RACKSAIL_TICKETS . '/' . $id . '.json';
    $data = @file_get_contents($file);
    @unlink($file);
    if ($data === false) {
        return null;
    }
    $ticket = json_decode($data, true);
    if (!is_array($ticket) || (int) ($ticket['expires'] ?? 0) < time()) {
        return null;
    }
    foreach (['driver', 'server', 'username', 'password', 'db'] as $field) {
        if (!is_string($ticket[$field] ?? null)) {
            return null;
        }
    }
    return $ticket;
}

session_name('adminer_sid');
session_set_cookie_params(['lifetime' => 0, 'path' => '/', 'secure' => true, 'httponly' => true, 'samesite' => 'Strict']);
session_start();

if (isset($_GET['racksail-ticket'])) {
    $ticket = racksail_ticket((string) $_GET['racksail-ticket']);
    if ($ticket === null) {
        racksail_refuse('This link was used already or has expired. Open the database from the Racksail panel again.');
    }
    session_regenerate_id(true);
    $_SESSION['racksail'] = [
        'driver' => $ticket['driver'], 'server' => $ticket['server'], 'username' => $ticket['username'],
        'db' => $ticket['db'], 'until' => time() + RACKSAIL_SESSION_HOURS * 3600,
    ];
    $_GET = [];
    $_POST = ['auth' => [
        'driver' => $ticket['driver'], 'server' => $ticket['server'], 'username' => $ticket['username'],
        'password' => $ticket['password'], 'db' => $ticket['db'], 'permanent' => '',
    ]];
    $_SERVER['REQUEST_METHOD'] = 'POST';
    // Adminer sends the browser on to the database with the rest of the
    // address, which must not name the ticket just used.
    $_SERVER['REQUEST_URI'] = parse_url((string) ($_SERVER['REQUEST_URI'] ?? '/'), PHP_URL_PATH) ?: '/';
} else {
    $signed = $_SESSION['racksail'] ?? null;
    if (!is_array($signed) || $signed['until'] < time()) {
        racksail_refuse('Open databases in Adminer from the Racksail panel.');
    }
    if (isset($_POST['auth'])) {
        racksail_refuse('Adminer signs in through the Racksail panel only.');
    }
    $driver = $signed['driver'];
    if (!isset($_GET['username']) && !isset($_POST['logout'])) {
        header('Location: ?' . http_build_query([$driver => $signed['server'], 'username' => $signed['username'], 'db' => $signed['db']]));
        exit;
    }
    if (isset($_GET['username']) && ((string) $_GET['username'] !== $signed['username'] || (string) ($_GET[$driver] ?? '') !== $signed['server'])) {
        racksail_refuse('This session is for another server or user. Open the database from the Racksail panel again.');
    }
}

foreach (['/usr/share/adminer/adminer.php', '/usr/share/adminer/adminer/index.php'] as $adminer) {
    if (is_file($adminer)) {
        require $adminer;
        exit;
    }
}
racksail_refuse('Adminer is not installed on this server.');
`

// adminerRouter answers the edge's health check and sends everything else
// to the front page.
const adminerRouter = `<?php
// Managed by Racksail. Changes made here are overwritten.
if (parse_url($_SERVER['REQUEST_URI'] ?? '/', PHP_URL_PATH) === '/racksail-health') {
    header('Content-Type: text/plain');
    echo "ok\n";
    return true;
}
require __DIR__ . '/index.php';
`

// renderAdminerEntry renders Adminer's front page.
func renderAdminerEntry() []byte {
	return []byte(strings.ReplaceAll(adminerEntry, "@TICKETS@", adminerTickets))
}

// adminerUnitFile renders Adminer's unit: PHP's own web server on
// loopback, with a few workers, as its own user, able to write only its
// sessions and tickets.
func adminerUnitFile() ([]byte, error) {
	start, err := system.QuoteExec([]string{
		adminerPHP,
		"-d", "session.save_path=" + adminerSession, "-d", "session.use_strict_mode=1",
		"-d", "session.gc_probability=1", "-d", "session.gc_divisor=20",
		"-d", "session.gc_maxlifetime=" + strconv.Itoa(int(sessionLifetime.Seconds())),
		"-d", "upload_max_filesize=64M", "-d", "post_max_size=64M", "-d", "memory_limit=256M",
		"-d", "max_execution_time=300", "-d", "display_errors=0", "-d", "expose_php=0",
		"-S", "127.0.0.1:" + strconv.Itoa(adminerPort), "-t", adminerWWW, adminerWWW + "/router.php",
	})
	if err != nil {
		return nil, err
	}
	var u system.UnitFile
	u.Section("Unit").Add("Description", "Adminer for Racksail's databases").Add("After", "network.target")
	svc := u.Section("Service").Add("Type", "exec").Add("ExecStart", start).
		Add("Environment", `"PHP_CLI_SERVER_WORKERS=4"`).
		Add("User", adminerOSUser).Add("Group", adminerOSUser).
		Add("Restart", "on-failure").Add("RestartSec", "5s").Add("Slice", serversSlice).
		Add("SyslogIdentifier", "racksail-adminer")
	svc.AddEntries([]system.UnitEntry{
		{Key: "ProtectSystem", Value: "strict"},
		{Key: "ReadWritePaths", Value: adminerSession + " " + adminerTickets},
		{Key: "ProtectHome", Value: "yes"},
		{Key: "PrivateTmp", Value: "yes"},
		{Key: "PrivateDevices", Value: "yes"},
		{Key: "NoNewPrivileges", Value: "yes"},
		{Key: "ProtectKernelTunables", Value: "yes"},
		{Key: "ProtectKernelModules", Value: "yes"},
		{Key: "ProtectKernelLogs", Value: "yes"},
		{Key: "ProtectControlGroups", Value: "yes"},
		{Key: "ProtectClock", Value: "yes"},
		{Key: "ProtectHostname", Value: "yes"},
		{Key: "RestrictSUIDSGID", Value: "yes"},
		{Key: "RestrictRealtime", Value: "yes"},
		{Key: "RestrictNamespaces", Value: "yes"},
		{Key: "LockPersonality", Value: "yes"},
		{Key: "CapabilityBoundingSet", Value: ""},
		{Key: "SystemCallArchitectures", Value: "native"},
		{Key: "SystemCallFilter", Value: "@system-service"},
		{Key: "RestrictAddressFamilies", Value: "AF_UNIX AF_INET AF_INET6"},
		{Key: "InaccessiblePaths", Value: "-" + system.RunDir},
		{Key: "SocketBindDeny", Value: "any"},
		{Key: "SocketBindAllow", Value: "tcp:" + strconv.Itoa(adminerPort)},
		{Key: "UMask", Value: "0077"},
	}...)
	u.Section("Install").Add("WantedBy", "multi-user.target")
	return u.Render()
}

type adminerReconciler struct{ m *Module }

func (r *adminerReconciler) Plan(ctx context.Context, obj *store.Object[AdminerSpec, AdminerStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{
			agent.RemoveUnit.Titled("Remove Adminer's unit", agent.UnitInput{Name: adminerUnit}),
			agent.RemovePath.Titled("Remove Adminer's files", agent.RemovePathInput{Path: adminerRoot, Recursive: true}),
			agent.DeleteUser.Step(agent.DeleteUserInput{Name: adminerOSUser}),
			agent.DeleteGroup.Step(agent.NameInput{Name: adminerOSUser}),
		}}, nil
	}
	install, err := modules.InstallSteps(ctx, req.Read, r.m.Manifest(), "adminer", modules.Install{})
	if err != nil {
		return reconcile.Plan{}, err
	}
	unit, err := adminerUnitFile()
	if err != nil {
		return reconcile.Plan{}, err
	}
	owner := system.Owner{User: adminerOSUser, Group: adminerOSUser}
	steps := append(install,
		agent.EnsureUser.Titled("Make the user Adminer runs as", agent.EnsureUserInput{Name: adminerOSUser, System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail Adminer"}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: adminerRoot, Mode: 0o755, Parents: true}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: adminerWWW, Mode: 0o755}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: adminerSession, Mode: 0o700, Owner: owner}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: adminerTickets, Mode: 0o700, Owner: owner}),
		agent.WriteFile.Titled("Write Adminer's front page", agent.WriteFileInput{Path: adminerWWW + "/index.php", Content: renderAdminerEntry(), Mode: 0o644}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: adminerWWW + "/router.php", Content: []byte(adminerRouter), Mode: 0o644}),
	)
	if slice, err := sliceUnit(); err == nil {
		steps = append(steps, agent.EnsureUnit.Step(agent.EnsureUnitInput{Name: serversSlice, Content: slice}))
	}
	steps = append(steps,
		agent.EnsureUnit.Titled("Install Adminer's unit", agent.EnsureUnitInput{Name: adminerUnit, Content: unit}),
		agent.EnableUnits.Step(agent.UnitsInput{Names: []string{adminerUnit}}),
		agent.StartUnit.Titled("Start Adminer", agent.UnitInput{Name: adminerUnit}),
	)
	return reconcile.Plan{
		Steps:  steps,
		Checks: []reconcile.HealthCheck{{Name: "Adminer runs", Type: reconcile.CheckUnit, Target: adminerUnit}},
		Effects: []system.Effect{{
			Type: system.EffectProcess, Action: "run", Target: "Adminer", Detail: "PHP on 127.0.0.1:" + strconv.Itoa(adminerPort), MemoryBytes: 32 << 20,
		}},
	}, nil
}

func (r *adminerReconciler) Apply(ctx context.Context, obj *store.Object[AdminerSpec, AdminerStatus], plan reconcile.Plan, ex reconcile.Executor) (AdminerStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now())
	if err == nil && !obj.Deleted() {
		st.URL, st.Port, st.Access = r.m.adminerAt(ctx, obj.ID)
	}
	return st, err
}

// adminerAt is where the edge serves Adminer, at an address or, without a
// host name, at a port of the server, and who it lets through.
func (m *Module) adminerAt(ctx context.Context, id store.ID) (url string, port int, access string) {
	svc := m.services()
	if svc == nil {
		return "", 0, ""
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		return "", 0, ""
	}
	pubs, err := edge.Publications(ctx, svc.Store, id)
	if err != nil || len(pubs) == 0 {
		return "", 0, ""
	}
	access = "tickets"
	if pubs[0].Access == capabilities.EdgePanel {
		access = string(capabilities.EdgePanel)
	}
	if pubs[0].Port != 0 {
		return "", pubs[0].Port, access
	}
	return "https://" + pubs[0].Host + "/", 0, access
}

// adminerPublication is Adminer as the edge serves it: behind the panel's
// sign-in, which the edge can always ask now that the core provides it, on
// top of the one-time tickets Adminer itself takes.
func adminerPublication(spec AdminerSpec) capabilities.EdgePublication {
	return capabilities.EdgePublication{
		Name: "adminer", Host: spec.Host, Access: capabilities.EdgePanel, Permission: string(PermAdminer), HealthPath: "/racksail-health",
		Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:" + strconv.Itoa(adminerPort)},
	}
}

// TicketInput is a one-time sign-in to Adminer. It carries a database
// user's password, so the agent's audit trail keeps no hash of it.
type TicketInput struct {
	ID       string `json:"id" doc:"The ticket, as the link names it"`
	Driver   string `json:"driver" enum:"server,pgsql" doc:"Adminer's driver: server for MySQL-family engines, pgsql for PostgreSQL"`
	Server   string `json:"server" doc:"Where Adminer connects, as Adminer writes it"`
	Username string `json:"username" doc:"The user Adminer signs in as"`
	Password string `json:"password" doc:"The user's password"`
	Database string `json:"database" doc:"The database Adminer opens"`
	Expires  int64  `json:"expires" doc:"When the ticket can no longer be used, in seconds since 1970"`
}

var (
	ticketPattern        = lazyregexp.New(`^[A-Za-z0-9_-]{43}$`)
	adminerServerPattern = lazyregexp.New(`^(localhost:/run/racksail-db/[a-z][a-z0-9-]{1,19}/mysqld\.sock|/run/racksail-db/[a-z][a-z0-9-]{1,19}:[0-9]{2,5}|127\.0\.0\.1:[0-9]{2,5})$`)
)

// Validate implements agent.Input.
func (in TicketInput) Validate() error {
	switch {
	case !ticketPattern.MatchString(in.ID):
		return fmt.Errorf("ticket %q", in.ID)
	case in.Driver != "server" && in.Driver != "pgsql":
		return fmt.Errorf("driver %q", in.Driver)
	case !adminerServerPattern.MatchString(in.Server):
		return fmt.Errorf("server %q", in.Server)
	case !userNamePattern.MatchString(in.Username) || !databaseNamePattern.MatchString(in.Database):
		return fmt.Errorf("user %q or database %q", in.Username, in.Database)
	case in.Password == "" || len(in.Password) > 512:
		return fmt.Errorf("a ticket needs the user's password")
	case time.Until(time.Unix(in.Expires, 0)) > 2*ticketLifetime:
		return fmt.Errorf("a ticket lasts minutes, not until %s", time.Unix(in.Expires, 0).UTC())
	}
	return nil
}

// IssueAdminerTicket leaves a ticket for Adminer to sign someone in with,
// once, and clears the tickets nobody used.
var IssueAdminerTicket = agent.Register(agent.Def[TicketInput, agent.Result]{
	Name:      "databases.IssueAdminerTicket",
	Summary:   "Leave a one-time sign-in for Adminer",
	Sensitive: true,
	Description: "Writes a ticket only Adminer reads, naming the server, user and database it signs someone in to, which Adminer uses once " +
		"and refuses after two minutes. Tickets nobody used, and sessions unused for half an hour, are removed.",
	Effects: func(in TicketInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: adminerTickets + "/" + in.ID + ".json"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in TicketInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: adminerTickets + "/" + in.ID + ".json"}
		if env.Check {
			return agent.Changed(effect), nil
		}
		for dir, lifetime := range map[string]time.Duration{adminerTickets: 2 * ticketLifetime, adminerSession: sessionLifetime} {
			files := env.System.Files.Beneath(dir)
			if old, err := files.ReadDir(ctx, dir); err == nil {
				for _, f := range old {
					if time.Since(f.ModTime) > lifetime {
						_ = files.Remove(ctx, f.Path)
					}
				}
			}
		}
		files := env.System.Files.Beneath(adminerTickets)
		data, err := json.Marshal(map[string]any{
			"driver": in.Driver, "server": in.Server, "username": in.Username, "password": in.Password, "db": in.Database, "expires": in.Expires,
		})
		if err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.WriteFile(ctx, effect.Target, data, 0o600, system.Owner{User: adminerOSUser, Group: adminerOSUser})
	},
})

// adminerServer is how Adminer reaches a server: over its socket, or over
// the loopback address for a server an account runs, whose socket only the
// account can reach.
func adminerServer(ref ServerRef) (driver, server string) {
	driver = "pgsql"
	if ref.engine().mysqlFamily() {
		driver = "server"
	}
	switch {
	case ref.Account != "":
		return driver, "127.0.0.1:" + strconv.Itoa(ref.Port)
	case driver == "server":
		return driver, "localhost:" + ref.Socket()
	}
	return driver, ref.Socket() + ":" + strconv.Itoa(ref.postgresPort())
}
