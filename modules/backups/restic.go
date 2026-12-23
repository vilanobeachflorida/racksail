package backups

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Repo is how restic reaches a destination's repository, with the
// credentials it needs. It goes to the agent in the input of the
// module's restic operations, which are sensitive: the audit trail keeps
// no hash of it, and it is never logged.
type Repo struct {
	// Name is the destination's, for messages and unit names.
	Name string `json:"name" doc:"The destination's name"`
	// Location is the repository as restic names it: a directory, or
	// sftp:, s3:, rest:, b2: and the other backends restic knows.
	Location string `json:"location" doc:"The repository as restic names it"`
	Password string `json:"password" doc:"The backup key, which opens the repository"`
	// Env are the further variables restic reads credentials from, such
	// as an S3 secret, by the names restic gives them.
	Env map[string]string `json:"env,omitempty" doc:"Credentials restic reads from its environment, by the names restic gives them"`
	// SSH is how an SFTP repository's server is reached.
	SSH         *SSHAccess `json:"ssh,omitempty" doc:"The key and pinned host key of an SFTP repository's server"`
	UploadKiB   int        `json:"uploadKiB,omitempty" doc:"The most restic sends, in KiB per second"`
	DownloadKiB int        `json:"downloadKiB,omitempty" doc:"The most restic reads, in KiB per second"`
	Compression string     `json:"compression,omitempty" doc:"auto, max or off"`
}

// SSHAccess is how restic signs in to an SFTP repository's server.
type SSHAccess struct {
	Host       string `json:"host" doc:"The server's name or address"`
	Port       int    `json:"port" doc:"The SSH port"`
	User       string `json:"user" doc:"The user restic signs in as"`
	PrivateKey string `json:"privateKey" doc:"The private key it signs in with, in OpenSSH's format"`
	// HostKey is the server's public key, the only one ssh accepts.
	HostKey string `json:"hostKey" doc:"The server's public key, the only one the connection accepts"`
}

var (
	destinationNamePattern = lazyregexp.New(`^[a-z][a-z0-9-]{0,39}$`)
	hostPattern            = lazyregexp.New(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)
	userPattern            = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)
	bucketPattern          = lazyregexp.New(`^[a-z0-9][a-z0-9.-]{1,62}$`)
	prefixPattern          = lazyregexp.New(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
	regionPattern          = lazyregexp.New(`^[a-z0-9-]{1,40}$`)
	hostKeyPattern         = lazyregexp.New(`^(ssh-ed25519|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|ecdsa-sha2-nistp521|ssh-rsa) [A-Za-z0-9+/]+={0,3}$`)
	snapshotIDPattern      = lazyregexp.New(`^[0-9a-f]{8,64}$`)
	tagPattern             = lazyregexp.New(`^[a-z][a-z0-9]*:[A-Za-z0-9_.-]{1,80}$|^racksail$`)
)

// restic reads credentials only from these, so a destination can't set
// what changes how restic runs, such as where it caches or what it runs.
var credentialEnv = []string{
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION", "AWS_SESSION_TOKEN",
	"B2_ACCOUNT_ID", "B2_ACCOUNT_KEY", "RESTIC_REST_USERNAME", "RESTIC_REST_PASSWORD",
	"AZURE_ACCOUNT_NAME", "AZURE_ACCOUNT_KEY", "AZURE_ACCOUNT_SAS", "AZURE_ENDPOINT_SUFFIX",
	"GOOGLE_PROJECT_ID", "GOOGLE_ACCESS_TOKEN",
	"OS_AUTH_URL", "OS_REGION_NAME", "OS_USERNAME", "OS_USER_ID", "OS_PASSWORD", "OS_TENANT_ID", "OS_TENANT_NAME",
	"OS_USER_DOMAIN_NAME", "OS_PROJECT_NAME", "OS_PROJECT_DOMAIN_NAME", "OS_APPLICATION_CREDENTIAL_ID",
	"OS_APPLICATION_CREDENTIAL_NAME", "OS_APPLICATION_CREDENTIAL_SECRET", "OS_STORAGE_URL", "OS_AUTH_TOKEN",
}

// localRoots are where a local repository may be: on a data disk, or in
// the directory local destinations without a pool get.
var localRoots = []string{system.DataDisksDir, LocalRepositories}

// Validate checks every field before restic is given any of it.
func (r Repo) Validate() error {
	if !destinationNamePattern.MatchString(r.Name) {
		return fmt.Errorf("destination name %q", r.Name)
	}
	if len(r.Password) < 16 || len(r.Password) > 256 || !printable(r.Password) {
		return fmt.Errorf("the repository's key must be 16 to 256 printable characters")
	}
	if err := checkLocation(r.Location); err != nil {
		return err
	}
	for k, v := range r.Env {
		if !slices.Contains(credentialEnv, k) {
			return fmt.Errorf("restic reads no credential from %s", k)
		}
		if len(v) > 4096 || !printable(v) {
			return fmt.Errorf("the value of %s must be printable characters on one line", k)
		}
	}
	if r.UploadKiB < 0 || r.DownloadKiB < 0 || r.UploadKiB > 10<<20 || r.DownloadKiB > 10<<20 {
		return fmt.Errorf("bandwidth limits must be between 0 and 10 GiB per second")
	}
	switch r.Compression {
	case "", "auto", "max", "off":
	default:
		return fmt.Errorf("compression %q", r.Compression)
	}
	if strings.HasPrefix(r.Location, "sftp:") != (r.SSH != nil) {
		return fmt.Errorf("an SFTP repository, and only one, needs how its server is reached")
	}
	if r.SSH != nil {
		return r.SSH.Validate()
	}
	return nil
}

// Validate checks how an SFTP server is reached.
func (s SSHAccess) Validate() error {
	switch {
	case !validHost(s.Host):
		return fmt.Errorf("host %q", s.Host)
	case s.Port < 1 || s.Port > 65535:
		return fmt.Errorf("port %d", s.Port)
	case !userPattern.MatchString(s.User):
		return fmt.Errorf("user %q", s.User)
	case !hostKeyPattern.MatchString(s.HostKey):
		return fmt.Errorf("the host key must be one key as ssh-keyscan prints it, such as ssh-ed25519 AAAA")
	case !strings.Contains(s.PrivateKey, "PRIVATE KEY-----") || len(s.PrivateKey) > 16<<10:
		return fmt.Errorf("the private key must be in OpenSSH's or PEM format")
	}
	return nil
}

// validHost reports whether h is a host name or an address.
func validHost(h string) bool {
	if net.ParseIP(h) != nil {
		return true
	}
	return hostPattern.MatchString(h) && !strings.Contains(h, "..") && !strings.HasSuffix(h, "-")
}

// printable reports whether s is printable ASCII without line breaks.
func printable(s string) bool {
	for _, c := range s {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

// checkLocation checks a repository's location by its backend.
func checkLocation(loc string) error {
	if !printable(loc) || len(loc) > 1024 {
		return fmt.Errorf("repository location %q", loc)
	}
	scheme, rest, ok := strings.Cut(loc, ":")
	if !ok || strings.HasPrefix(loc, "/") {
		if !path.IsAbs(loc) || path.Clean(loc) != loc || !underAny(loc, localRoots) || loc == system.DataDisksDir || loc == LocalRepositories {
			return fmt.Errorf("a local repository goes in a directory of its own under %s or %s", system.DataDisksDir, LocalRepositories)
		}
		return nil
	}
	switch scheme {
	case "sftp":
		user, hostPath, ok := strings.Cut(rest, "@")
		host, dir, ok2 := strings.Cut(hostPath, ":")
		if !ok || !ok2 || !userPattern.MatchString(user) || !validHost(host) || !path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, " '\"\\") {
			return fmt.Errorf("an SFTP location is sftp:user@host:/absolute/path")
		}
	case "s3", "rest":
		u, err := url.Parse(rest)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("an %s location is %s:https://host/path, with its credentials kept apart", scheme, scheme)
		}
	case "b2":
		bucket, prefix, _ := strings.Cut(rest, ":")
		if !bucketPattern.MatchString(bucket) || (prefix != "" && !prefixPattern.MatchString(prefix)) {
			return fmt.Errorf("a B2 location is b2:bucket:prefix")
		}
	case "azure", "gs", "swift":
		container, prefix, _ := strings.Cut(rest, ":")
		if !bucketPattern.MatchString(container) || (prefix != "" && !prefixPattern.MatchString(strings.TrimPrefix(prefix, "/"))) {
			return fmt.Errorf("a %s location is %s:container:/prefix", scheme, scheme)
		}
	default:
		return fmt.Errorf("restic has no backend %q that Racksail uses", scheme)
	}
	return nil
}

// LocalDir is the directory of a local repository, which restic writes.
func (r Repo) LocalDir() string {
	if path.IsAbs(r.Location) {
		return r.Location
	}
	return ""
}

// Display is where the repository is, without credentials, for people.
func (r Repo) Display() string { return r.Location }

// envFile renders the environment restic runs with, for systemd's
// EnvironmentFile=: the repository, its key and its credentials. Values
// are quoted so systemd takes them as they are.
func (r Repo) envFile() ([]byte, error) {
	vars := map[string]string{"RESTIC_REPOSITORY": r.Location, "RESTIC_PASSWORD": r.Password}
	maps.Copy(vars, r.Env)
	var b bytes.Buffer
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		q, err := envQuote(vars[k])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		fmt.Fprintf(&b, "%s=%s\n", k, q)
	}
	return b.Bytes(), nil
}

// envQuote quotes a value for an environment file: in single quotes,
// which systemd takes literally, or in double quotes for a value with a
// single quote in it.
func envQuote(v string) (string, error) {
	if !printable(v) {
		return "", fmt.Errorf("the value isn't printable on one line")
	}
	if !strings.Contains(v, "'") {
		return "'" + v + "'", nil
	}
	if strings.ContainsAny(v, "$`") {
		return "", fmt.Errorf("a value can't hold both a quote and $ or a backtick")
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`, nil
}

// knownHosts is the known_hosts line that pins an SFTP server's key.
func (s SSHAccess) knownHosts() string {
	host := s.Host
	if s.Port != 22 {
		host = "[" + s.Host + "]:" + strconv.Itoa(s.Port)
	}
	return host + " " + s.HostKey + "\n"
}

// sftpCommand is the ssh command restic connects with: no configuration
// but this, the key given and the host key pinned, never asking anything.
func (s SSHAccess) sftpCommand(dir string) string {
	return strings.Join([]string{
		"/usr/bin/ssh", "-F", "/dev/null", "-i", dir + "/key", "-p", strconv.Itoa(s.Port),
		"-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + dir + "/known_hosts",
		"-o", "BatchMode=yes", "-o", "ServerAliveInterval=60", s.User + "@" + s.Host, "-s", "sftp",
	}, " ")
}

// resticFlags are the flags every run of restic gets.
func (r Repo) resticFlags(sshDir string) []string {
	flags := []string{"--cache-dir=" + CacheDir, "--json"}
	if r.UploadKiB > 0 {
		flags = append(flags, "--limit-upload="+strconv.Itoa(r.UploadKiB))
	}
	if r.DownloadKiB > 0 {
		flags = append(flags, "--limit-download="+strconv.Itoa(r.DownloadKiB))
	}
	if r.Compression != "" {
		flags = append(flags, "--compression="+r.Compression)
	}
	if r.SSH != nil {
		flags = append(flags, "--option=sftp.command="+r.SSH.sftpCommand(sshDir))
	}
	return flags
}

// Priorities a restic unit runs at.
const (
	// priorityIdle is for what runs on its own: backups, checks and
	// tests take only what nothing else wants of the CPU and the disks.
	priorityIdle = "idle"
	// priorityRestore is for restores someone waits for: still below
	// sites and services, but not starved by them.
	priorityRestore = "restore"
)

// unitRun is one run of restic as a transient unit, which writes restic's
// cache and a repository on the server.
type unitRun struct {
	Unit        string
	Description string
	Repo        Repo
	// Args are restic's subcommand and its arguments.
	Args []string
	// Binds are read-only snapshots shown over the subvolumes they were
	// taken of, so restic reads data as it was when they were taken while
	// keeping the paths it has.
	Binds []agent.Snapshot
	// Writable are what else the run writes.
	Writable []string
	// Into is a directory the run restores to, which it finds at into().
	// Others may be allowed to write where that directory is, and could put
	// another in its place just before systemd shows it to the run. So
	// restic only starts once the run finds the file called Mark in it, a
	// name that only root can know.
	Into, Mark string
	Priority   string
	Timeout    time.Duration
}

// dir is the run's own directory, where its credentials are.
func (u unitRun) dir() string { return RunDir + "/" + u.Unit }

// into is where the run finds the directory it restores to.
func (u unitRun) into() string { return u.dir() + "/into" }

// tells reports whether restic says how far the run is while it goes, which
// is read as it comes (runOutput).
func (u unitRun) tells() bool { return len(u.Args) > 0 && u.Args[0] == "restore" }

// startMarked is what the shell does for a run that restores into a directory
// shown to it, before it starts restic.
const startMarked = `[ -f "$1/$RACKSAIL_MARK" ] || { echo "$1 isn't the directory it was" >&2; exit 1; }; shift; exec "$@"`

// repository is where the run finds its repository. One on the server may be
// in a subvolume that a snapshot is shown in the place of. The run would see
// the snapshot's copy of it there, which nothing can be written to, so it is
// shown the repository in its own directory instead.
func (u unitRun) repository() string {
	if dir := u.Repo.LocalDir(); dir != "" && shownAt(dir, u.Binds) != dir {
		return u.dir() + "/repository"
	}
	return u.Repo.Location
}

// Command renders the systemd-run command that runs restic: a transient
// unit in the backups' slice, which systemd-run waits for and whose
// output it passes back, sandboxed to write only what the run needs.
func (u unitRun) Command() system.Command {
	args := []string{
		// Paths and patterns such as $RECYCLE.BIN reach restic as they are.
		"--wait", "--pipe", "--collect", "--quiet", "--expand-environment=no", "--service-type=exec",
		"--unit=" + u.Unit, "--description=" + u.Description, "--slice=" + backupSlice,
		"--property=EnvironmentFile=" + u.dir() + "/env",
	}
	writable, shown := []string{CacheDir}, []string(nil)
	if dir := u.Repo.LocalDir(); dir != "" && u.repository() != dir {
		shown = append(shown, "BindPaths="+dir+":"+u.repository())
	} else if dir != "" {
		writable = append(writable, dir)
	}
	command := append([]string{resticBinary()}, u.Repo.resticFlags(u.dir())...)
	command = append(command, u.Args...)
	if u.Into != "" {
		shown = append(shown, "BindPaths="+u.Into+":"+u.into())
		command = append([]string{"/bin/sh", "-c", startMarked, "restic", u.into()}, command...)
	}
	props := []string{
		"ProtectSystem=strict", "PrivateTmp=yes", "PrivateDevices=yes", "NoNewPrivileges=yes", "ProtectHome=read-only",
		"ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectKernelLogs=yes", "ProtectControlGroups=yes",
		"ProtectClock=yes", "ProtectHostname=yes", "RestrictRealtime=yes", "LockPersonality=yes", "UMask=0077",
		"ReadWritePaths=" + strings.Join(append(writable, u.Writable...), " "),
	}
	switch u.Priority {
	case priorityRestore:
		props = append(props, "Nice=10", "IOSchedulingClass=best-effort", "IOSchedulingPriority=7", "CPUWeight=50", "IOWeight=50")
	default:
		props = append(props, "Nice=19", "CPUSchedulingPolicy=idle", "IOSchedulingClass=idle", "CPUWeight=idle", "IOWeight=1")
	}
	if u.Timeout > 0 {
		props = append(props, "RuntimeMaxSec="+strconv.FormatInt(int64(u.Timeout/time.Second), 10))
	}
	for _, b := range u.Binds {
		props = append(props, "BindReadOnlyPaths="+b.Path+":"+b.Source)
	}
	for _, p := range append(props, shown...) {
		args = append(args, "--property="+p)
	}
	args = append(append(args, "--"), command...)
	timeout := u.Timeout
	if timeout == 0 {
		timeout = longestJob
	}
	return system.Command{Path: programSystemdRun, Args: args, Timeout: timeout + 5*time.Minute, MaxOutput: 64 << 20}
}

const programSystemdRun = "/usr/bin/systemd-run"

// Exit codes restic gives.
const (
	exitIncomplete  = 3
	exitNoRepo      = 10
	exitLocked      = 11
	exitWrongKey    = 12
	exitInterrupted = 130
)

// ResticSnapshot is one backup in a repository, as restic lists it.
type ResticSnapshot struct {
	ID       string    `json:"id" doc:"The snapshot's ID"`
	ShortID  string    `json:"short_id,omitempty" doc:"The first characters of its ID"`
	Time     time.Time `json:"time" doc:"When it was taken"`
	Hostname string    `json:"hostname,omitempty" doc:"The server it was taken on"`
	Paths    []string  `json:"paths,omitempty" doc:"What it holds"`
	Tags     []string  `json:"tags,omitempty" doc:"Its tags"`
	Parent   string    `json:"parent,omitempty" doc:"The snapshot it was taken after"`
	// Summary is what restic recorded about taking it, in 0.17 and later.
	Summary *ResticSummary `json:"summary,omitempty" doc:"What restic recorded about taking it"`
}

// ResticSummary is what restic says of a backup it took.
type ResticSummary struct {
	FilesNew            int64   `json:"files_new" doc:"Files it hadn't seen before"`
	FilesChanged        int64   `json:"files_changed" doc:"Files that changed since the last backup"`
	FilesUnmodified     int64   `json:"files_unmodified" doc:"Files that didn't change"`
	DataAdded           int64   `json:"data_added" doc:"New data, in bytes, before compression"`
	DataAddedPacked     int64   `json:"data_added_packed,omitempty" doc:"New data as stored, in bytes"`
	TotalFilesProcessed int64   `json:"total_files_processed" doc:"Files read"`
	TotalBytesProcessed int64   `json:"total_bytes_processed" doc:"Bytes read"`
	TotalDuration       float64 `json:"total_duration,omitempty" doc:"How long it took, in seconds"`
	SnapshotID          string  `json:"snapshot_id,omitempty" doc:"The snapshot it made"`
}

// patternEscaper puts a backslash before the characters restic's patterns
// read as more than themselves.
var patternEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// patternOf is the pattern that matches a path and what is below it, and
// nothing else. restic's --include and --exclude take patterns, so a file
// called Film.[1080p].mkv, given as it is, matches Film.1.mkv and not itself.
func patternOf(p string) string { return patternEscaper.Replace(p) }

// wellFormed reports whether restic can read a pattern: it matches each
// part between slashes by itself, after the ! that takes back what another
// pattern leaves out.
func wellFormed(pattern string) bool {
	for _, part := range strings.Split(strings.TrimPrefix(pattern, "!"), "/") {
		if _, err := path.Match(part, part); err != nil {
			return false
		}
	}
	return true
}

// tag is one of the tags Racksail gives its backups.
func tag(name, value string) string { return name + ":" + value }

// tagValue returns the value of a snapshot's tag of a name.
func (s ResticSnapshot) tagValue(name string) string {
	for _, t := range s.Tags {
		if v, ok := strings.CutPrefix(t, name+":"); ok {
			return v
		}
	}
	return ""
}

// jsonLines calls fn with each line of out that is a JSON object.
func jsonLines(out []byte, fn func(line []byte) error) error {
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		if err := fn(line); err != nil {
			return err
		}
	}
	return sc.Err()
}

// message is a line of restic's JSON output, by its type.
type message struct {
	MessageType string `json:"message_type"`
	StructType  string `json:"struct_type"`
}

// parseBackup reads the summary of restic backup --json, and the errors
// it met on the way, which restic reports and goes on past.
func parseBackup(out, errOut []byte) (ResticSummary, []string, error) {
	var sum ResticSummary
	found := false
	var problems []string
	read := func(line []byte) error {
		var m message
		if json.Unmarshal(line, &m) != nil {
			return nil
		}
		switch m.MessageType {
		case "summary":
			found = true
			return json.Unmarshal(line, &sum)
		case "error":
			var e struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
				During string `json:"during"`
				Item   string `json:"item"`
			}
			if json.Unmarshal(line, &e) == nil && len(problems) < 50 {
				problems = append(problems, strings.TrimSpace(e.Item+": "+e.Error.Message))
			}
		}
		return nil
	}
	if err := jsonLines(out, read); err != nil {
		return sum, problems, err
	}
	if err := jsonLines(errOut, read); err != nil {
		return sum, problems, err
	}
	if !found || !snapshotIDPattern.MatchString(sum.SnapshotID) {
		return sum, problems, fmt.Errorf("restic gave no summary of the backup")
	}
	return sum, problems, nil
}

// RestoreSummary is what restic says of a restore.
type RestoreSummary struct {
	TotalFiles    int64 `json:"total_files" doc:"Files in what was restored"`
	FilesRestored int64 `json:"files_restored" doc:"Files written"`
	FilesSkipped  int64 `json:"files_skipped,omitempty" doc:"Files that were there already as they should be"`
	TotalBytes    int64 `json:"total_bytes" doc:"Bytes in what was restored"`
	BytesRestored int64 `json:"bytes_restored" doc:"Bytes written"`
}

// add counts another restore in.
func (s *RestoreSummary) add(o RestoreSummary) {
	s.TotalFiles += o.TotalFiles
	s.FilesRestored += o.FilesRestored
	s.FilesSkipped += o.FilesSkipped
	s.TotalBytes += o.TotalBytes
	s.BytesRestored += o.BytesRestored
}

// parseRestore reads the summary of restic restore --json.
func parseRestore(out []byte) (RestoreSummary, error) {
	var sum RestoreSummary
	found := false
	err := jsonLines(out, func(line []byte) error {
		var m message
		if json.Unmarshal(line, &m) == nil && m.MessageType == "summary" {
			found = true
			return json.Unmarshal(line, &sum)
		}
		return nil
	})
	if err == nil && !found {
		err = fmt.Errorf("restic gave no summary of the restore")
	}
	return sum, err
}

// FileEntry is a file or directory in a backup.
type FileEntry struct {
	Name  string    `json:"name" doc:"The file's name"`
	Type  string    `json:"type" enum:"file,dir,symlink,dev,chardev,fifo,socket,irregular" doc:"What it is"`
	Path  string    `json:"path" doc:"Its path, as it was on the server"`
	Size  int64     `json:"size,omitempty" doc:"Its size, in bytes"`
	Mode  uint32    `json:"mode,omitempty" doc:"Its type and permission bits"`
	MTime time.Time `json:"mtime,omitzero" doc:"When it last changed"`
	UID   int       `json:"uid,omitempty" doc:"Its owner's ID"`
	GID   int       `json:"gid,omitempty" doc:"Its group's ID"`
}

// parseLs reads restic ls --json: the snapshot, then its nodes.
func parseLs(out []byte, limit int) ([]FileEntry, bool, error) {
	var entries []FileEntry
	truncated := false
	err := jsonLines(out, func(line []byte) error {
		var m message
		if json.Unmarshal(line, &m) != nil {
			return nil
		}
		if m.StructType != "node" && m.MessageType != "node" {
			return nil
		}
		if len(entries) >= limit {
			truncated = true
			return nil
		}
		var e FileEntry
		if err := json.Unmarshal(line, &e); err != nil {
			return err
		}
		entries = append(entries, e)
		return nil
	})
	return entries, truncated, err
}

// ForgetGroup is a set of backups kept by one retention: those whose tags
// include all of Tags, and, when Scopes are given, the tag of one of
// those scopes. restic groups them further by server and tags, so each
// account's backups keep their own newest.
type ForgetGroup struct {
	Tags   []string  `json:"tags" doc:"The tags every backup of the group has"`
	Scopes []string  `json:"scopes,omitempty" doc:"The accounts, or server, whose backups the group keeps to, by their scope tags' values; all of them when left out"`
	Keep   Retention `json:"keep" doc:"How many of them are kept"`
}

// forgetArgs renders restic forget for a group. Each --tag names the
// backups that have all of its tags, and restic takes those any of them
// names.
func forgetArgs(g ForgetGroup, prune bool) []string {
	args := []string{"forget", "--group-by=host,tags"}
	if len(g.Scopes) == 0 {
		args = append(args, "--tag="+strings.Join(g.Tags, ","))
	}
	for _, s := range g.Scopes {
		args = append(args, "--tag="+strings.Join(append(slices.Clone(g.Tags), tag("scope", s)), ","))
	}
	k := g.Keep
	for _, f := range []struct {
		flag string
		n    int
	}{{"--keep-last", k.Last}, {"--keep-hourly", k.Hourly}, {"--keep-daily", k.Daily}, {"--keep-weekly", k.Weekly}, {"--keep-monthly", k.Monthly}, {"--keep-yearly", k.Yearly}} {
		if f.n > 0 {
			args = append(args, f.flag+"="+strconv.Itoa(f.n))
		}
	}
	if k.Empty() {
		// A group with nothing to keep keeps its newest, so a mistake in
		// a policy never empties a repository.
		args = append(args, "--keep-last=1")
	}
	if prune {
		args = append(args, "--prune")
	}
	return args
}

// parseForget reads restic forget --json: the backups each group kept, and
// the IDs of those it removed.
func parseForget(out []byte) (kept []ResticSnapshot, removed []string, err error) {
	var groups []struct {
		Keep   []ResticSnapshot `json:"keep"`
		Remove []ResticSnapshot `json:"remove"`
	}
	start := bytes.IndexByte(out, '[')
	if start < 0 {
		return nil, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(out[start:]))
	if err := dec.Decode(&groups); err != nil {
		return nil, nil, fmt.Errorf("reading what restic forgot: %w", err)
	}
	for _, g := range groups {
		kept = append(kept, g.Keep...)
		for _, s := range g.Remove {
			removed = append(removed, s.ID)
		}
	}
	return kept, removed, nil
}
