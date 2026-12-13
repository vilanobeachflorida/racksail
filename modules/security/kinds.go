package security

import (
	"context"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's errors.
var (
	ErrScanNameTaken = i18n.Define("security.scan_name_taken", http.StatusConflict, "There is already a scan named {name}.")
	ErrNoEngine      = i18n.Define("security.no_engine", http.StatusUnprocessableEntity, "A scan looks for web shells, malware or both. Choose at least one.")
	ErrBadPath       = i18n.Define("security.bad_path", http.StatusUnprocessableEntity, "{path} isn't a folder within an account's files.")
	ErrBadFilePath   = i18n.Define("security.bad_file_path", http.StatusUnprocessableEntity, "{path} isn't a file's path within the account's files.")
	ErrBadSystemPath = i18n.Define("security.bad_system_path", http.StatusUnprocessableEntity, "{path} isn't one of the system folders integrity monitoring can watch.")
	ErrBadExclude    = i18n.Define("security.bad_exclude_pattern", http.StatusUnprocessableEntity, "{pattern} isn't a pattern integrity monitoring can match paths with. Use * for any characters within a name, ? for any one and [abc] for one of those listed, with its closing bracket.")
	ErrAccountsOnly  = i18n.Define("security.accounts_only", http.StatusUnprocessableEntity, "An account's scan covers its own files. Leave the accounts out.")
	ErrWebShell      = i18n.Define("security.web_shell", http.StatusUnprocessableEntity, "The deploy holds a known web shell: {file} matches \"{rule}\". Remove it and deploy again, or mark its finding as safe if you know it is.")
	ErrUnchecked     = i18n.Define("security.deploy_unchecked", http.StatusServiceUnavailable, "The new files of {site} couldn't be checked for web shells, so they didn't go live. Try again in a moment.")
	ErrCheckerAway   = i18n.Define("security.deploy_checker_away", http.StatusServiceUnavailable, "The new files of {site} couldn't be checked for web shells, so they didn't go live: {server}, where they are, can't be reached. Try again once it can.")
	ErrUncheckable   = i18n.Define("security.deploy_uncheckable", http.StatusUnprocessableEntity, "The new files of {site} can't be checked for web shells, so they didn't go live. If they must go live as they are, have an admin turn off blocking deploys in the security scanning settings while they deploy.")
	ErrUnreadFormat  = i18n.Define("security.deploy_format", http.StatusUnprocessableEntity, "The new files of {site} are a {format} archive, which the check for web shells doesn't read, so they didn't go live. Upload them as a zip, tar or tar.gz archive, or have an admin turn off blocking deploys in the security scanning settings while they deploy.")
	ErrCheckSlow     = i18n.Define("security.deploy_check_slow", http.StatusServiceUnavailable, "Reading the PHP files of {site} for web shells took longer than the {seconds} seconds a change may wait, so they didn't go live. Images and other files not named as PHP don't hold a deploy up: what isn't read in time is read before a new release goes live, or once live on a site edited in place. The server reads files faster once it has read them, so trying again may fit; if it doesn't, leave out code the site doesn't need, or have an admin turn off blocking deploys in the security scanning settings while it deploys.")
	ErrReleaseUnread = i18n.Define("security.release_unchecked", http.StatusServiceUnavailable, "Release {release} of {site} couldn't be checked for web shells, so it didn't go live. Try again in a moment.")
	ErrArchiveSlow   = i18n.Define("security.deploy_archive_slow", http.StatusServiceUnavailable, "Reading the upload of {site} for web shells took longer than the {seconds} seconds a change may wait, so it didn't go live. A tar or tar.gz archive is read through to its end to find its PHP files, its images and other media included, so a large one takes longer than its PHP alone. Upload the same files as a zip archive, whose PHP files are read on their own, leave out what the site doesn't need, or have an admin turn off blocking deploys in the security scanning settings while it deploys.")
	ErrTooLarge      = i18n.Define("security.deploy_too_large", http.StatusUnprocessableEntity, "The new files of {site} hold more PHP than one check reads before they go live, more than {files} files named as PHP or 1 GiB of them, so they didn't go live. Images and other files not named as PHP don't count. Leave out code the site doesn't need, or have an admin turn off blocking deploys in the security scanning settings while it deploys.")
	ErrNotFound      = i18n.Define("security.not_found", http.StatusNotFound, "{what} isn't there any more.")
	ErrInArchive     = i18n.Define("security.in_archive", http.StatusConflict, "{file} is inside the upload {path}, which can't be quarantined file by file. Delete the upload instead.")
	ErrFindingState  = i18n.Define("security.finding_state", http.StatusConflict, "The finding is {state} already.")
	ErrFileMoved     = i18n.Define("security.file_moved", http.StatusConflict, "{path} isn't there as it was found: it was moved, deleted or changed since. Scan it again to see what is there now.")
	ErrRestoreTaken  = i18n.Define("security.restore_taken", http.StatusConflict, "There is a file at {path} now. Move it away first, or put the quarantined file back under another name.")
	ErrRestoreMoved  = i18n.Define("security.restore_moved", http.StatusConflict, "The quarantined copy of {path} is kept on {server}, where its account ran, and the account runs on another server now, so it can't be put back.")
	ErrMovedOffPanel = i18n.Define("security.restore_moved_off_panel", http.StatusConflict, "The quarantined copy of {path} is kept on the panel's own server, where its account ran, and the account runs on another server now, so it can't be put back.")
	ErrClamAVOff     = i18n.Define("security.clamav_off", http.StatusConflict, "ClamAV isn't in use. Turn on malware scanning in a scan first.")
	ErrNoFiles       = i18n.Define("security.no_files", http.StatusConflict, "Scans read accounts' files through Files and terminal, which is off. Turn it on to scan.")
	ErrClamAVMissing = i18n.Define("security.clamav_missing", http.StatusServiceUnavailable, "A scan looks for malware, but ClamAV isn't installed. Allow ClamAV in the module's settings.")
	ErrClamAVUpdater = i18n.Define("security.clamav_updater", http.StatusServiceUnavailable, "ClamAV's signature updater is {state}, so its signatures go out of date.")
	ErrCheckFailed   = i18n.Define("security.check_failed", http.StatusServiceUnavailable, "The last check of the system files failed: {reason}")
)

// The module's permissions beyond those of its kinds.
var (
	PermFindingRead     = auth.RegisterPermission("security.finding.read", "See what scans found in the files one may read, and the scans' runs.", store.ScopeServer, store.ScopeAccount)
	PermFindingManage   = auth.RegisterPermission("security.finding.manage", "Quarantine, ignore or mark as resolved what scans found.", store.ScopeServer, store.ScopeAccount)
	PermQuarantineRead  = auth.RegisterPermission("security.quarantine.read", "See the files held in quarantine.", store.ScopeServer, store.ScopeAccount)
	PermQuarantine      = auth.RegisterPermission("security.quarantine.manage", "Put quarantined files back where they were, or delete them for good.", store.ScopeServer, store.ScopeAccount)
	PermIntegrityRead   = auth.RegisterPermission("security.integrity.read", "See the system files that changed since the integrity baseline.", store.ScopeServer)
	PermSignatureUpdate = auth.RegisterPermission("security.signatures.update", "Have ClamAV check for new malware signatures now.", store.ScopeServer)
)

// Schedule says how often something runs.
type Schedule string

// Schedules.
const (
	ScheduleOff    Schedule = "off"
	ScheduleHourly Schedule = "hourly"
	ScheduleDaily  Schedule = "daily"
	ScheduleWeekly Schedule = "weekly"
)

// due returns when something on the schedule runs next after last, at
// hour (UTC) for daily and weekly schedules; the zero time for off.
func (s Schedule) due(last time.Time, hour int, now time.Time) time.Time {
	at := func(day time.Time) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, time.UTC)
	}
	switch s {
	case ScheduleHourly:
		if last.IsZero() {
			return now
		}
		return last.Add(time.Hour)
	case ScheduleDaily, ScheduleWeekly:
		step := 24 * time.Hour
		if s == ScheduleWeekly {
			step = 7 * 24 * time.Hour
		}
		if last.IsZero() {
			next := at(now)
			if next.After(now) {
				return next
			}
			return now
		}
		next := at(last.Add(step))
		if s == ScheduleDaily && !next.After(last) {
			next = next.Add(24 * time.Hour)
		}
		return next
	}
	return time.Time{}
}

// ScanSpec is a scan: whose files it reads, what it looks for and when.
type ScanSpec struct {
	Name string `json:"name" minLength:"1" maxLength:"63" pattern:"^[a-z0-9][a-z0-9-]*$" doc:"The scan's name" example:"nightly"`
	// Accounts narrows a scan of the server to some accounts; an
	// account's scan reads its own files.
	Accounts []store.ID `json:"accounts,omitempty" maxItems:"500" doc:"For a scan of the server, the accounts whose files it reads; every account when left out"`
	// Paths narrows what the scan reads within each account's files.
	Paths []string `json:"paths,omitempty" maxItems:"50" doc:"Folders within each account's files to read; all of its files when left out" example:"sites"`
	// WebShells runs the web-shell rules, Malware ClamAV.
	WebShells bool `json:"webShells" default:"true" doc:"Look for web shells with Racksail's rules for PHP"`
	Malware   bool `json:"malware,omitempty" doc:"Look for malware with ClamAV, which is installed the first time a scan asks for it once an admin has allowed it"`
	// Schedule and Hour say when it runs on its own.
	Schedule Schedule `json:"schedule" enum:"off,hourly,daily,weekly" default:"daily" doc:"How often the scan runs on its own"`
	Hour     int      `json:"hour,omitempty" minimum:"0" maximum:"23" doc:"The hour, in UTC, daily and weekly scans start at"`
	// OnUpload scans files as they are uploaded, and as the file manager
	// puts them in place otherwise.
	OnUpload bool `json:"onUpload" default:"true" doc:"Also scan files as they are uploaded, saved, extracted, compressed, copied, moved, renamed or brought back from the trash in the file manager, and sites' new releases as they are deployed"`
	// Quarantine moves what is found out of the account's reach at once.
	Quarantine bool `json:"quarantine,omitempty" doc:"Move what the scan finds into quarantine at once, out of the account's reach; otherwise it is only reported"`
}

// RunSummary is how a scan's run went.
type RunSummary struct {
	Run      string    `json:"run" doc:"The run"`
	Started  time.Time `json:"started" doc:"When it started"`
	Finished time.Time `json:"finished,omitempty" doc:"When it ended"`
	// Outcome is ok, found or failed.
	Outcome     string `json:"outcome" enum:"ok,found,failed" doc:"ok when it found nothing, found when it found something, failed when it couldn't finish"`
	Files       int64  `json:"files" doc:"How many files it read"`
	Bytes       int64  `json:"bytes" doc:"How many bytes it read"`
	Skipped     int64  `json:"skipped,omitempty" doc:"Files too large to scan"`
	Found       int    `json:"found" doc:"How many files it found something in"`
	Quarantined int    `json:"quarantined,omitempty" doc:"How many of those went into quarantine"`
	Message     string `json:"message,omitempty" doc:"What went wrong, for a run that failed"`
}

// ScanStatus is what the module last saw of a scan.
type ScanStatus struct {
	store.Status
	Last *RunSummary `json:"last,omitempty" doc:"How the scan last ran"`
	Next *time.Time  `json:"next,omitempty" doc:"When it runs next on its own"`
	Open int         `json:"open" doc:"Findings of the scan nobody has dealt with yet"`
	// ClamAV is the scanner's version once malware scanning is in use.
	ClamAV string `json:"clamav,omitempty" doc:"The ClamAV version that scans for malware, once it is installed"`
	// ClamAVReady says ClamAV was set up for the scan, so later plans leave
	// a scanner a scan may be using running.
	ClamAVReady bool `json:"clamavReady,omitempty" doc:"Whether ClamAV was set up for the scan's malware scanning"`
	// Waiting says why the scan can't run now: files while Files and
	// terminal is off.
	Waiting string `json:"waiting,omitempty" enum:"files" doc:"Why the scan can't run now: files while Files and terminal, which it reads files through, is off"`
}

// IntegritySpec is system file integrity monitoring: which system
// folders it watches, and when it checks them.
type IntegritySpec struct {
	Paths    []string `json:"paths" minItems:"1" maxItems:"30" doc:"The system folders whose files are watched" example:"/etc"`
	Exclude  []string `json:"exclude,omitempty" maxItems:"100" doc:"Patterns of paths to leave out, matched against each path below a watched folder, such as *.log"`
	Schedule Schedule `json:"schedule" enum:"off,hourly,daily,weekly" default:"daily" doc:"How often the files are checked against the baseline"`
	Hour     int      `json:"hour,omitempty" minimum:"0" maximum:"23" doc:"The hour, in UTC, daily and weekly checks start at"`
}

// BaselineSummary describes the baseline the files are checked against.
type BaselineSummary struct {
	Taken time.Time `json:"taken" doc:"When it was recorded"`
	Files int       `json:"files" doc:"How many files it holds"`
	By    string    `json:"by,omitempty" doc:"Who recorded it; empty for the first one"`
}

// CheckSummary is how the last check against the baseline went.
type CheckSummary struct {
	At       time.Time `json:"at" doc:"When it ran"`
	Files    int       `json:"files" doc:"How many files it read"`
	Changed  int       `json:"changed" doc:"Files whose contents, permissions or owner changed"`
	Added    int       `json:"added" doc:"Files that weren't there"`
	Removed  int       `json:"removed" doc:"Files that went"`
	Failed   bool      `json:"failed,omitempty" doc:"Whether the check couldn't finish"`
	Message  string    `json:"message,omitempty" doc:"What went wrong, when it failed"`
	Accepted bool      `json:"accepted,omitempty" doc:"Whether the changes were accepted into a new baseline since"`
	// Rekeyed says the key files are hashed with isn't the baseline's, so
	// contents went uncompared until a new baseline is accepted.
	Rekeyed bool `json:"rekeyed,omitempty" doc:"Whether the key files are hashed with changed since the baseline, so their contents couldn't be compared until a new baseline is accepted"`
	// Digest names the changes themselves, so changes that differ are told
	// apart even when they count the same.
	Digest string `json:"digest,omitempty" doc:"A digest of the changes found, which differs whenever they do"`
}

// IntegrityStatus is what the module last saw of the watched files.
type IntegrityStatus struct {
	store.Status
	Baseline *BaselineSummary `json:"baseline,omitempty" doc:"The baseline the files are checked against"`
	Last     *CheckSummary    `json:"last,omitempty" doc:"How the last check went"`
	Next     *time.Time       `json:"next,omitempty" doc:"When the files are checked next on their own"`
}

// AcceptInput says why the changes are accepted.
type AcceptInput struct {
	Note string `json:"note,omitempty" maxLength:"500" doc:"Why the changes are expected, such as the package upgrade that made them"`
}

// RunOutput names the job a scan or a check runs as.
type RunOutput struct {
	Job store.ID `json:"job" doc:"The job the work runs as, whose log shows its progress"`
}

// defaultIntegrityPaths are the folders watched unless the admin says
// otherwise: what starts and configures the server and its programs.
var defaultIntegrityPaths = []string{"/etc", "/usr/bin", "/usr/sbin", "/usr/local/bin", "/usr/local/sbin", "/usr/lib/systemd/system", "/boot", "/root/.ssh"}

// defaultIntegrityExclude leaves out what changes in normal use.
var defaultIntegrityExclude = []string{"*.log", "*.swp", "*~", "adjtime", "ld.so.cache", "mtab", "resolv.conf", "machine-id", "*.lock"}

// integrityRoots are the folders integrity monitoring may watch: the
// system's own, never accounts' files or Racksail's state, which change
// all the time and belong to others.
var integrityRoots = []string{"/etc", "/usr", "/boot", "/root", "/opt/racksail", "/var/spool/cron", "/lib", "/bin", "/sbin"}

// systemPathAllowed reports whether a folder may be watched.
func systemPathAllowed(p string) bool {
	if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) {
		return false
	}
	for _, r := range integrityRoots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// Scan is security.scan.
var Scan = store.Define[ScanSpec, ScanStatus](store.KindInfo{
	Name: "security.scan", Prefix: "secscan", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Scan", Plural: "scans",
	Description: "A scan of accounts' files for web shells, with Racksail's rules for PHP, and for malware, with ClamAV. It runs on " +
		"a schedule, on files as they are uploaded and on sites' new releases, and reports what it finds in the attention inbox, " +
		"or moves it into quarantine at once. A scan of the server reads every account's files, or those of the accounts it names; " +
		"an account's scan reads its own.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, PerScope: true, Fold: true, Conflict: ErrScanNameTaken}},
	Actions: []store.Action{{
		Name: "run", Title: "Scan now", ChangeTitle: "Run a scan", Summary: "Scan the files now", Past: "started",
		Description: "Starts the scan now, beside its schedule, as a job whose log shows each file it finds something in.",
		Risk:        store.RiskLow, Output: RunOutput{},
	}},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "shield-check", TitleField: "name",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.schedule", Format: "badge"}, {Field: "status.last.finished", Format: "date"}, {Field: "status.open"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "reads", Fields: []string{"accounts", "paths"}},
			{Name: "looks", Fields: []string{"webShells", "malware", "quarantine"}},
			{Name: "when", Fields: []string{"schedule", "hour", "onUpload"}},
		},
		Fields: map[string]store.FieldHint{
			"accounts": {Widget: "resource", Kind: "core.account"},
			"name":     {CreateOnly: true},
		},
	},
	Backup: store.Backup{Exclude: true, Reason: "A scan is only settings, which the panel's own backups keep, and what it found is about files as they were; quarantined files stay out of every backup on purpose, so a restore never brings malware back."},
}).WithDefaults(func(ctx context.Context, obj *store.Object[ScanSpec, ScanStatus]) error {
	if obj.Spec.Schedule == "" {
		obj.Spec.Schedule = ScheduleDaily
	}
	return nil
}).WithValidator(validateScan)

// Integrity is security.integrity.
var Integrity = store.Define[IntegritySpec, IntegrityStatus](store.KindInfo{
	Name: "security.integrity", Prefix: "secint", Scope: store.ScopeServer, Singleton: true,
	Title: "File integrity", Plural: "integrity",
	Description: "System file integrity monitoring: a baseline of the hashes, permissions and owners of the files in system folders " +
		"such as /etc and /usr/bin, which the files are checked against on a schedule. Files that changed, appeared or went since " +
		"the baseline show in the attention inbox until someone accepts them into a new baseline.",
	Actions: []store.Action{
		{
			Name: "check", Title: "Check now", ChangeTitle: "Check file integrity", Summary: "Check the files against the baseline now", Past: "checked",
			Description: "Compares the watched files with the baseline now, as a job, and reports what changed.",
			Risk:        store.RiskLow, Output: RunOutput{},
		},
		{
			Name: "accept", Title: "Accept changes", ChangeTitle: "Accept changed files", Summary: "Record a new baseline from the files as they are now", Past: "accepted",
			Description: "Records the watched files as they are now as the new baseline, so the changes found so far stop showing. " +
				"Only accept changes you expect, such as those of a package upgrade.",
			Risk: store.RiskMedium, Input: AcceptInput{}, Output: RunOutput{},
		},
	},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "file-check", TitleField: "schedule",
		Fields: map[string]store.FieldHint{"exclude": {Advanced: true}},
	},
	Backup: store.Backup{Exclude: true, Reason: "A baseline describes the system files of one server as they were, keyed with a key only that server's agent holds; after a restore the checks say the key changed and compare everything but contents until someone accepts a new baseline."},
}).WithDefaults(func(ctx context.Context, obj *store.Object[IntegritySpec, IntegrityStatus]) error {
	s := &obj.Spec
	if len(s.Paths) == 0 {
		s.Paths = slices.Clone(defaultIntegrityPaths)
		if len(s.Exclude) == 0 {
			s.Exclude = slices.Clone(defaultIntegrityExclude)
		}
	}
	if s.Schedule == "" {
		s.Schedule = ScheduleDaily
	}
	return nil
}).WithValidator(validateIntegrity)

var kinds = []store.Kind{Scan, Integrity}

// validateScan checks a scan's settings.
func validateScan(ctx context.Context, obj, _ *store.Object[ScanSpec, ScanStatus]) error {
	var fields []i18n.FieldError
	s := obj.Spec
	if !s.WebShells && !s.Malware {
		fields = append(fields, i18n.Field("spec.webShells", ErrNoEngine))
	}
	if obj.Scope.Level == store.ScopeAccount && len(s.Accounts) > 0 {
		fields = append(fields, i18n.Field("spec.accounts", ErrAccountsOnly))
	}
	for i, p := range s.Paths {
		if clean, ok := cleanScanPath(p); !ok || clean == "" {
			fields = append(fields, i18n.Field(fieldIndex("spec.paths", i), ErrBadPath, "path", p))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// validateIntegrity checks what integrity monitoring watches.
func validateIntegrity(ctx context.Context, obj, _ *store.Object[IntegritySpec, IntegrityStatus]) error {
	var fields []i18n.FieldError
	for i, p := range obj.Spec.Paths {
		if !systemPathAllowed(p) {
			fields = append(fields, i18n.Field(fieldIndex("spec.paths", i), ErrBadSystemPath, "path", p))
		}
	}
	for i, p := range obj.Spec.Exclude {
		if _, err := path.Match(p, "x"); err != nil || strings.ContainsRune(p, 0) {
			fields = append(fields, i18n.Field(fieldIndex("spec.exclude", i), ErrBadExclude, "pattern", p))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// cleanScanPath cleans a folder within an account's files.
func cleanScanPath(p string) (string, bool) {
	if strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) {
		return "", false
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	if clean == "." {
		return "", true
	}
	return clean, true
}

func fieldIndex(field string, i int) string {
	return field + "[" + strconv.Itoa(i) + "]"
}
