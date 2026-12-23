package backups

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Kinds' defaults and validation read other resources, so they are
// attached once the kinds exist.
func init() {
	Destination.WithValidator(validateDestination)
	Policy.WithDefaults(defaultPolicy).WithValidator(validatePolicy)
	Schedule.WithDefaults(defaultSchedule).WithValidator(validateSchedule)
	Key.WithValidator(validateKey)
	Restore.WithValidator(validateRestore)
	Archive.WithDefaults(defaultArchive).WithValidator(validateArchive)
	Replication.WithDefaults(defaultReplication).WithValidator(validateReplication)
}

var namePattern = lazyregexp.New(`^[a-z][a-z0-9-]{0,39}$`)

func bad(path, reason string) i18n.FieldError {
	return i18n.Field(path, i18n.ErrBadValue, "reason", reason)
}

// invalid sorts field errors and returns them, or nil when there are none.
func invalid(fields []i18n.FieldError) error {
	if len(fields) == 0 {
		return nil
	}
	slices.SortFunc(fields, func(a, b i18n.FieldError) int { return strings.Compare(a.Path, b.Path) })
	return i18n.Invalid(fields...)
}

func validateDestination(ctx context.Context, obj, old *store.Object[DestinationSpec, DestinationStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if !namePattern.MatchString(s.Name) {
		fields = append(fields, bad("spec.name", "use lowercase letters, digits and hyphens, starting with a letter, up to 40"))
	}
	blocks := map[string]bool{TypeLocal: s.Local != nil, TypeS3: s.S3 != nil, TypeSFTP: s.SFTP != nil, TypeREST: s.REST != nil, TypeB2: s.B2 != nil, TypeProvider: s.Provider != nil}
	for t, set := range blocks {
		if set && t != s.Type {
			fields = append(fields, bad("spec."+t, "a destination of type "+s.Type+" has no "+t+" settings"))
		}
	}
	switch s.Type {
	case TypeLocal:
		if l := s.Local; l != nil {
			switch {
			case l.Path != "" && l.Pool != "":
				fields = append(fields, bad("spec.local.path", "choose a pool or a directory, not both"))
			case l.Path != "":
				if checkPlainPath(l.Path) != nil || !underAny(l.Path, localRoots) || slices.Contains(localRoots, l.Path) {
					fields = append(fields, bad("spec.local.path", "use a directory of its own on a data disk under /mnt/racksail, or under /srv/racksail/backups"))
				}
			}
			if l.Quota != 0 && l.Pool == "" {
				fields = append(fields, bad("spec.local.quotaBytes", "only a repository on a pool has a quota"))
			}
		}
	case TypeS3:
		t := s.S3
		if t == nil {
			fields = append(fields, bad("spec.s3", "give the bucket and its credentials"))
			break
		}
		if err := checkS3Endpoint(t.Endpoint); err != nil {
			fields = append(fields, bad("spec.s3.endpoint", "use the storage's host name, such as s3.amazonaws.com"))
		}
		if !bucketPattern.MatchString(t.Bucket) {
			fields = append(fields, bad("spec.s3.bucket", "use the bucket's name: lowercase letters, digits, dots and hyphens"))
		}
		if t.Prefix != "" && !prefixPattern.MatchString(t.Prefix) {
			fields = append(fields, bad("spec.s3.prefix", "use folder names of letters, digits, dots, hyphens and underscores, separated by /"))
		}
		if t.Region != "" && !regionPattern.MatchString(t.Region) {
			fields = append(fields, bad("spec.s3.region", "use the region's code, such as eu-central-1"))
		}
		if t.AccessKeyID == "" || len(t.AccessKeyID) > 128 || !printable(t.AccessKeyID) {
			fields = append(fields, bad("spec.s3.accessKeyId", "give the access key's ID"))
		}
	case TypeSFTP:
		t := s.SFTP
		if t == nil {
			fields = append(fields, bad("spec.sftp", "give the server, the directory and the keys"))
			break
		}
		if !validHost(t.Host) {
			fields = append(fields, bad("spec.sftp.host", "use the server's name or address"))
		}
		if !userPattern.MatchString(t.User) {
			fields = append(fields, bad("spec.sftp.user", "use the user's name on that server"))
		}
		if checkPlainPath(t.Path) != nil {
			fields = append(fields, bad("spec.sftp.path", "use an absolute path without spaces, quotes or colons"))
		}
		if !hostKeyPattern.MatchString(strings.TrimSpace(t.HostKey)) {
			fields = append(fields, bad("spec.sftp.hostKey", "paste one of the server's SSH public keys, such as ssh-ed25519 AAAA..."))
		}
	case TypeREST:
		t := s.REST
		if t == nil {
			fields = append(fields, bad("spec.rest", "give the rest-server's address"))
			break
		}
		if u, err := url.Parse(t.URL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			fields = append(fields, bad("spec.rest.url", "use the server's https address with the repository's path, without credentials"))
		}
		if t.Username != "" && !userPattern.MatchString(t.Username) {
			fields = append(fields, bad("spec.rest.username", "use letters, digits, dots, hyphens and underscores"))
		}
	case TypeB2:
		t := s.B2
		if t == nil {
			fields = append(fields, bad("spec.b2", "give the bucket and the application key"))
			break
		}
		if !bucketPattern.MatchString(t.Bucket) {
			fields = append(fields, bad("spec.b2.bucket", "use the bucket's name"))
		}
		if t.Prefix != "" && !prefixPattern.MatchString(t.Prefix) {
			fields = append(fields, bad("spec.b2.prefix", "use folder names of letters, digits, dots, hyphens and underscores, separated by /"))
		}
		if t.AccountID == "" || len(t.AccountID) > 128 || !printable(t.AccountID) {
			fields = append(fields, bad("spec.b2.accountId", "give the application key's ID"))
		}
	case TypeProvider:
		p := s.Provider
		if p == nil || !namePattern.MatchString(p.Name) {
			fields = append(fields, bad("spec.provider.name", "choose a provider an add-on offers"))
		}
		if p != nil {
			if _, ok := p.Settings["secret"]; ok {
				fields = append(fields, bad("spec.provider.settings", "give the secret as the provider's secret, which is kept apart"))
			}
			if raw, err := json.Marshal(p.Settings); err != nil || len(raw) > 64<<10 {
				fields = append(fields, bad("spec.provider.settings", "keep the settings under 64 KiB"))
			}
		}
	}
	if old != nil {
		if old.Spec.Name != s.Name {
			fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
		}
		if old.Spec.Type != s.Type {
			fields = append(fields, i18n.Field("spec.type", i18n.ErrImmutable))
		}
		if s.Type == TypeLocal && old.Spec.Local != nil && s.Local != nil && (old.Spec.Local.Path != s.Local.Path || old.Spec.Local.Pool != s.Local.Pool) {
			fields = append(fields, i18n.Field("spec.local", i18n.ErrImmutable))
		}
	}
	if err := invalid(fields); err != nil {
		return err
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok || old != nil {
		return nil
	}
	keys, _, err := Key.List(ctx, rd, store.Query{Limit: 1})
	if err != nil {
		return err
	}
	if len(keys) == 0 || keys[0].Deleted() {
		return ErrNoKey.New()
	}
	return nil
}

// checkTarget checks what a policy, schedule or replication takes.
func checkTarget(ctx context.Context, field string, t Target, what string) []i18n.FieldError {
	var fields []i18n.FieldError
	if emptyTarget(t) {
		return []i18n.FieldError{ErrNothing.New("what", what).At(field)}
	}
	var own []string
	if rd, ok := store.ReaderFrom(ctx); ok && len(t.Paths) > 0 {
		if dests, err := listAll(ctx, rd, Destination.Name(), nil); err == nil {
			for _, res := range dests {
				if d, err := Destination.Decode(res); err == nil && !d.Deleted() {
					if dir := plainLocalDir(d.Spec); dir != "" {
						own = append(own, dir)
					}
				}
			}
		}
	}
	if err := checkTargetPaths(t.Paths, own); err != nil {
		fields = append(fields, i18n.From(err).At(field+".paths"))
	}
	if err := checkPatterns(t.Exclude); err != nil {
		fields = append(fields, bad(field+".exclude", "use patterns such as *.tmp, with a ] for each [ and no control characters"))
	}
	if t.AllAccounts && len(t.Accounts) > 0 {
		fields = append(fields, bad(field+".accounts", "every account is taken already"))
	}
	if t.AllAccounts && len(t.Plans) > 0 {
		fields = append(fields, bad(field+".plans", "every account is taken already"))
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return fields
	}
	for i, id := range t.Plans {
		if p, err := rd.Get(ctx, id); err != nil || p.Kind != capabilities.PlanKind || p.Deleted() {
			fields = append(fields, bad(field+".plans["+strconv.Itoa(i)+"]", "there's no hosting plan "+string(id)))
		}
	}
	for i, id := range t.Accounts {
		if a, err := rd.Get(ctx, id); err != nil || a.Kind != account.Kind.Name() || a.Deleted() {
			fields = append(fields, bad(field+".accounts["+strconv.Itoa(i)+"]", "there's no account "+string(id)))
		}
	}
	for i, id := range t.Resources {
		if r, err := rd.Get(ctx, id); err != nil || r.Deleted() {
			fields = append(fields, bad(field+".resources["+strconv.Itoa(i)+"]", "there's no resource "+string(id)))
		}
	}
	return fields
}

func defaultPolicy(ctx context.Context, obj *store.Object[PolicySpec, PolicyStatus]) error {
	if obj.Spec.Frequency == "" {
		obj.Spec.Frequency = FrequencyDaily
	}
	if obj.Spec.Keep.Empty() {
		switch obj.Spec.Frequency {
		case FrequencyHourly:
			obj.Spec.Keep = Retention{Hourly: 24, Daily: 7, Weekly: 4, Monthly: 6}
		case FrequencyWeekly:
			obj.Spec.Keep = Retention{Weekly: 8, Monthly: 12}
		default:
			obj.Spec.Keep = Retention{Daily: 7, Weekly: 4, Monthly: 6}
		}
	}
	return nil
}

func validatePolicy(ctx context.Context, obj, old *store.Object[PolicySpec, PolicyStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if !namePattern.MatchString(s.Name) {
		fields = append(fields, bad("spec.name", "use lowercase letters, digits and hyphens, starting with a letter, up to 40"))
	}
	if old != nil && old.Spec.Name != s.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	fields = append(fields, checkTarget(ctx, "spec.target", s.Target, "policy")...)
	if len(s.Destinations) == 0 {
		fields = append(fields, bad("spec.destinations", "choose at least one destination"))
	}
	if rd, ok := store.ReaderFrom(ctx); ok {
		for i, id := range s.Destinations {
			if d, err := Destination.Get(ctx, rd, id); err != nil || d.Deleted() {
				fields = append(fields, ErrDestination.New("destination", string(id)).At("spec.destinations["+strconv.Itoa(i)+"]"))
			}
		}
	}
	if len(dedupeIDs(s.Destinations)) != len(s.Destinations) {
		fields = append(fields, bad("spec.destinations", "name each destination once"))
	}
	return invalid(fields)
}

func defaultSchedule(ctx context.Context, obj *store.Object[ScheduleSpec, ScheduleStatus]) error {
	if obj.Spec.Every == 0 {
		obj.Spec.Every = 60
	}
	if obj.Spec.Keep.Empty() {
		obj.Spec.Keep = Retention{Hourly: 24, Daily: 7}
	}
	return nil
}

func validateSchedule(ctx context.Context, obj, old *store.Object[ScheduleSpec, ScheduleStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if !namePattern.MatchString(s.Name) {
		fields = append(fields, bad("spec.name", "use lowercase letters, digits and hyphens, starting with a letter, up to 40"))
	}
	if old != nil && old.Spec.Name != s.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	if s.Every < 5 || s.Every > 10080 {
		fields = append(fields, bad("spec.everyMinutes", "take a snapshot every 5 minutes to every week"))
	}
	if len(s.Target.Exclude) > 0 {
		fields = append(fields, bad("spec.target.exclude", "a snapshot takes subvolumes whole, so nothing can be left out"))
	}
	fields = append(fields, checkTarget(ctx, "spec.target", s.Target, "schedule")...)
	return invalid(fields)
}

func validateKey(ctx context.Context, obj, old *store.Object[KeySpec, KeyStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.Key == "" {
		fields = append(fields, bad("spec.key", "make the key with the key ceremony"))
	}
	if len(s.Fingerprint) != 9 || s.Fingerprint[4] != '-' {
		fields = append(fields, bad("spec.fingerprint", "the key ceremony sets it"))
	}
	if _, err := ageRecipient(s.Recipient); err != nil {
		fields = append(fields, bad("spec.recipient", "the key ceremony sets it"))
	}
	if s.Confirmed.IsZero() {
		fields = append(fields, bad("spec.confirmed", "the key ceremony sets it once the key is typed back"))
	}
	return invalid(fields)
}

// pointPattern is how restore points are named.
var pointPattern = lazyregexp.New(`^(backup:[a-z][a-z0-9_]{0,62}:[0-9a-f]{8,64}|snapshot:bksched_[a-z0-9_]{1,100}|request:bkreq_[a-z0-9_]{1,100}|change:[a-z][a-z0-9_]{0,62})$`)

func validateRestore(ctx context.Context, obj, old *store.Object[RestoreSpec, RestoreStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if !pointPattern.MatchString(s.Point) {
		fields = append(fields, bad("spec.point", "choose a restore point from the time browser"))
	}
	if len(s.Resources) == 0 && len(s.Paths) == 0 {
		fields = append(fields, ErrRestoreWhat.New().At("spec.paths"))
	}
	for i, p := range s.Paths {
		switch at := "spec.paths[" + strconv.Itoa(i) + "]"; {
		case !nameable(p):
			fields = append(fields, bad(at, "the name can't be read as text, so restore the folder it is in"))
		case checkPath(p) != nil:
			fields = append(fields, bad(at, "use the absolute path the file or folder had"))
		}
	}
	if s.To != "" {
		if checkPath(s.To) != nil || !underAny(s.To, restoreRoots) {
			fields = append(fields, ErrRestoreTo.New("reason", "use a directory under /srv/racksail or on a data disk under /mnt/racksail").At("spec.to"))
		} else if underAny(s.To, []string{LocalRepositories, ReplicasDir}) {
			fields = append(fields, ErrRestoreTo.New("reason", "the backups' own directories hold repositories and replicas").At("spec.to"))
		}
		if len(s.Paths) == 0 {
			fields = append(fields, ErrRestoreTo.New("reason", "only files and folders go to another directory; resources go into another resource").At("spec.to"))
		}
	}
	for i, r := range s.Resources {
		if !r.ID.Valid() || (r.Into != "" && !r.Into.Valid()) {
			fields = append(fields, bad("spec.resources["+strconv.Itoa(i)+"]", "name resources by their IDs"))
		}
	}
	if old != nil {
		before, after := old.Spec, s
		before.Description, after.Description = "", ""
		if !sameRestore(before, after) {
			fields = append(fields, i18n.Field("spec.point", i18n.ErrImmutable))
		}
	}
	if err := invalid(fields); err != nil {
		return err
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok || old != nil {
		return nil
	}
	// An account's restore puts data back in the account alone.
	for i, r := range s.Resources {
		into := r.Into
		if into == "" {
			into = r.ID
		}
		target, err := rd.Get(ctx, into)
		if err != nil || target.Deleted() {
			fields = append(fields, ErrRestoreTo.New("reason", "there's no resource "+string(into)).At("spec.resources["+strconv.Itoa(i)+"]"))
			continue
		}
		if obj.Scope.Level == store.ScopeAccount && target.Scope != obj.Scope {
			fields = append(fields, ErrRestoreTo.New("reason", "the resource belongs to another account").At("spec.resources["+strconv.Itoa(i)+"]"))
		}
		if r.Into != "" {
			if src, err := rd.Get(ctx, r.ID); err == nil && src.Kind != target.Kind {
				fields = append(fields, ErrRestoreTo.New("reason", "data goes into a resource of its own kind").At("spec.resources["+strconv.Itoa(i)+"].into"))
			}
		}
	}
	if s.To != "" && obj.Scope.Level == store.ScopeAccount {
		acct, err := account.Kind.Get(ctx, rd, obj.Scope.ID)
		if err != nil || !underAny(s.To, []string{accountHome(acct.Spec.Slug)}) {
			fields = append(fields, ErrRestoreTo.New("reason", "an account's files go under its own directory").At("spec.to"))
		}
	}
	return invalid(fields)
}

// accountHome is an account's directory.
func accountHome(slug string) string { return "/srv/racksail/accounts/" + slug }

func sameRestore(a, b RestoreSpec) bool {
	return a.Point == b.Point && slices.Equal(a.Paths, b.Paths) && slices.Equal(a.Resources, b.Resources) &&
		a.To == b.To && a.Replace == b.Replace && a.NoSnapshot == b.NoSnapshot && a.KeepPools == b.KeepPools
}

func defaultArchive(ctx context.Context, obj *store.Object[ArchiveSpec, ArchiveStatus]) error {
	if obj.Spec.Secrets == "" {
		obj.Spec.Secrets = SecretsEncrypted
	}
	return nil
}

func validateArchive(ctx context.Context, obj, old *store.Object[ArchiveSpec, ArchiveStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.Secrets != SecretsEncrypted && len(s.Recipients) > 0 {
		fields = append(fields, bad("spec.recipients", "only encrypted secrets have recipients"))
	}
	for i, r := range s.Recipients {
		if !validRecipient(r) {
			fields = append(fields, bad("spec.recipients["+strconv.Itoa(i)+"]", "use an age recipient, age1..., or an SSH public key, ssh-ed25519 or ssh-rsa"))
		}
	}
	if old != nil && (old.Spec.Secrets != s.Secrets || !slices.Equal(old.Spec.Recipients, s.Recipients)) {
		fields = append(fields, i18n.Field("spec.secrets", i18n.ErrImmutable))
	}
	return invalid(fields)
}

// validRecipient reports whether r is a recipient age encrypts to.
func validRecipient(r string) bool {
	_, err := recipientOf(r)
	return err == nil
}

func defaultReplication(ctx context.Context, obj *store.Object[ReplicationSpec, ReplicationStatus]) error {
	if obj.Spec.Every == 0 {
		obj.Spec.Every = 15
	}
	if obj.Spec.Keep == 0 {
		obj.Spec.Keep = 3
	}
	return nil
}

func validateReplication(ctx context.Context, obj, old *store.Object[ReplicationSpec, ReplicationStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if !namePattern.MatchString(s.Name) {
		fields = append(fields, bad("spec.name", "use lowercase letters, digits and hyphens, starting with a letter, up to 40"))
	}
	if old != nil && old.Spec.Name != s.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	// The standby keeps the copies it has; another standby takes a
	// replication of its own.
	if old != nil && old.Spec.To != s.To {
		fields = append(fields, i18n.Field("spec.to", i18n.ErrImmutable))
	}
	if !s.To.Valid() {
		fields = append(fields, bad("spec.to", "choose the server the copies go to"))
	}
	if len(s.Target.Exclude) > 0 {
		fields = append(fields, bad("spec.target.exclude", "a replica copies subvolumes whole, so nothing can be left out"))
	}
	fields = append(fields, checkTarget(ctx, "spec.target", s.Target, "replication")...)
	return invalid(fields)
}
