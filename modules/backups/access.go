package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"filippo.io/age"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// backupKey is the backup key as the panel has it: the key and those it
// replaced, which repositories move from and older secrets open with.
type backupKey struct {
	ID  store.ID
	Key string
	// Previous is the key this one replaced; Retired are all the keys it
	// and those before it replaced, Previous first.
	Previous    string
	Retired     []string
	Fingerprint string
	Recipient   string
	// Counted are the destinations the key's status counts as opening
	// with it, once the key was reconciled since it last changed.
	Counted []store.ID
}

// retired lists the references to the keys a key replaced, the previous
// one first, each once.
func (s KeySpec) retired() []string {
	out := make([]string, 0, 1+len(s.Older))
	for _, ref := range append([]string{s.Previous}, s.Older...) {
		if ref != "" && ref != s.Key && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// replaced returns the replaced key with a fingerprint, which a
// repository that hasn't moved yet opens with.
func (k backupKey) replaced(fingerprint string) (string, bool) {
	for _, r := range k.Retired {
		if keyFingerprint(r) == fingerprint {
			return r, true
		}
	}
	return "", false
}

// identities are the age identities of the key and of every key it
// replaced: the secrets in a backup or an archive are sealed to the key
// of the day they were made.
func (k backupKey) identities() []age.Identity {
	var ids []age.Identity
	for _, v := range append([]string{k.Key}, k.Retired...) {
		if id, err := keyIdentity(v); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// currentKey reads the backup key, answering backups.no_key until the key
// ceremony made one.
func currentKey(ctx context.Context, rd store.Reader, sec secrets.Reader) (backupKey, error) {
	keys, _, err := Key.List(ctx, rd, store.Query{Limit: 1})
	if err != nil {
		return backupKey{}, err
	}
	if len(keys) == 0 || keys[0].Deleted() || keys[0].Spec.Key == "" {
		return backupKey{}, ErrNoKey.New()
	}
	if sec == nil {
		return backupKey{}, errors.New("the panel's secrets can't be read here")
	}
	k := keys[0]
	value, err := sec.Get(ctx, secrets.Ref(k.Spec.Key))
	if err != nil {
		return backupKey{}, fmt.Errorf("reading the backup key: %w", err)
	}
	out := backupKey{ID: k.ID, Key: string(value), Fingerprint: k.Spec.Fingerprint, Recipient: k.Spec.Recipient}
	if k.Status.ObservedGeneration == k.Generation {
		out.Counted = k.Status.Destinations
	}
	// A replaced key that doesn't read is left out; a repository still
	// on it then fails to move, which its status shows.
	for _, ref := range k.Spec.retired() {
		v, err := sec.Get(ctx, secrets.Ref(ref))
		if err != nil {
			continue
		}
		if ref == k.Spec.Previous {
			out.Previous = string(v)
		}
		out.Retired = append(out.Retired, string(v))
	}
	return out, nil
}

// secretOf resolves one of a destination's secret fields.
func secretOf(ctx context.Context, sec secrets.Reader, ref, what string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("the destination has no %s", what)
	}
	if sec == nil {
		return "", errors.New("the panel's secrets can't be read here")
	}
	v, err := sec.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return "", fmt.Errorf("reading the destination's %s: %w", what, err)
	}
	return strings.TrimSpace(string(v)), nil
}

// access is how the module reaches what destinations need beside their
// own settings: the store, secrets, add-ons' providers and storage pools.
type access struct {
	rd    store.Reader
	sec   secrets.Reader
	hooks *hooks.Registry
	caps  *capabilities.Registry
}

// location is where a destination's repository is, as restic names it,
// with the credentials restic reads from its environment.
func (a access) location(ctx context.Context, d *store.Object[DestinationSpec, DestinationStatus]) (Repo, error) {
	s := d.Spec
	r := Repo{Name: s.Name, UploadKiB: s.UploadKiB, DownloadKiB: s.DownloadKiB, Compression: s.Compression, Env: map[string]string{}}
	switch s.Type {
	case TypeLocal:
		dir, err := a.localDir(ctx, d)
		if err != nil {
			return Repo{}, err
		}
		r.Location = dir
	case TypeS3:
		t := s.S3
		loc := "s3:https://" + t.Endpoint + "/" + t.Bucket
		if t.Prefix != "" {
			loc += "/" + t.Prefix
		}
		secret, err := secretOf(ctx, a.sec, t.SecretAccessKey, "access key secret")
		if err != nil {
			return Repo{}, err
		}
		r.Location = loc
		r.Env["AWS_ACCESS_KEY_ID"], r.Env["AWS_SECRET_ACCESS_KEY"] = t.AccessKeyID, secret
		if t.Region != "" {
			r.Env["AWS_DEFAULT_REGION"] = t.Region
		}
	case TypeSFTP:
		t := s.SFTP
		key, err := secretOf(ctx, a.sec, t.PrivateKey, "private key")
		if err != nil {
			return Repo{}, err
		}
		port := t.Port
		if port == 0 {
			port = 22
		}
		r.Location = "sftp:" + t.User + "@" + t.Host + ":" + t.Path
		r.SSH = &SSHAccess{Host: t.Host, Port: port, User: t.User, PrivateKey: key, HostKey: strings.TrimSpace(t.HostKey)}
	case TypeREST:
		t := s.REST
		r.Location = "rest:" + t.URL
		if t.Username != "" {
			pw, err := secretOf(ctx, a.sec, t.Password, "password")
			if err != nil {
				return Repo{}, err
			}
			r.Env["RESTIC_REST_USERNAME"], r.Env["RESTIC_REST_PASSWORD"] = t.Username, pw
		}
	case TypeB2:
		t := s.B2
		key, err := secretOf(ctx, a.sec, t.AccountKey, "application key")
		if err != nil {
			return Repo{}, err
		}
		r.Location = "b2:" + t.Bucket + ":" + t.Prefix
		r.Env["B2_ACCOUNT_ID"], r.Env["B2_ACCOUNT_KEY"] = t.AccountID, key
	case TypeProvider:
		loc, env, err := a.provided(ctx, d)
		if err != nil {
			return Repo{}, err
		}
		r.Location, r.Env = loc, env
	default:
		return Repo{}, fmt.Errorf("destination type %q", s.Type)
	}
	return r, nil
}

// display is where a destination's repository is, for people, without
// asking anything that needs its secrets.
func display(s DestinationSpec) string {
	switch s.Type {
	case TypeLocal:
		if s.Local != nil && s.Local.Path != "" {
			return s.Local.Path
		}
		if s.Local != nil && s.Local.Pool != "" {
			return "pool " + string(s.Local.Pool)
		}
		return localRepository(s.Name)
	case TypeS3:
		if s.S3 != nil {
			return "s3:" + s.S3.Endpoint + "/" + path.Join(s.S3.Bucket, s.S3.Prefix)
		}
	case TypeSFTP:
		if s.SFTP != nil {
			return "sftp:" + s.SFTP.User + "@" + s.SFTP.Host + ":" + s.SFTP.Path
		}
	case TypeREST:
		if s.REST != nil {
			return "rest:" + s.REST.URL
		}
	case TypeB2:
		if s.B2 != nil {
			return "b2:" + s.B2.Bucket + ":" + s.B2.Prefix
		}
	case TypeProvider:
		if s.Provider != nil {
			return "provider:" + s.Provider.Name
		}
	}
	return s.Type
}

// localDir is a local destination's directory: the one it names, its
// volume on a storage pool, or its own under /srv/racksail/backups.
func (a access) localDir(ctx context.Context, d *store.Object[DestinationSpec, DestinationStatus]) (string, error) {
	l := d.Spec.Local
	switch {
	case l != nil && l.Path != "":
		return l.Path, nil
	case l != nil && l.Pool != "":
		st, err := capabilities.Storage.Get(a.caps)
		if err != nil {
			return "", ErrStorageNeeded.New("reason", reasonOf(err))
		}
		// The volume's path is known up front: the one the destination's
		// change made, or makes.
		plan, err := st.Allocate(ctx, a.rd, volumeRequest(d.ID, d.Scope, d.Spec))
		if err != nil {
			return "", err
		}
		return plan.Volume.Path, nil
	}
	return localRepository(d.Spec.Name), nil
}

// volumeName names a local destination's volume on its pool.
const volumeName = "repository"

// volumeRequest asks for the volume a local destination on a storage pool
// keeps its repository in, with the destination's quota.
func volumeRequest(id store.ID, scope store.Scope, s DestinationSpec) capabilities.VolumeRequest {
	req := capabilities.VolumeRequest{
		Owner: capabilities.Owner{ID: id, Kind: Destination.Name(), Scope: scope},
		Name:  volumeName, Purpose: capabilities.VolumeBackup, Mode: 0o700,
	}
	if s.Local != nil {
		req.Pool, req.QuotaBytes = s.Local.Pool, s.Local.Quota
	}
	return req
}

// onPool reports whether a destination keeps its repository in a volume
// of a storage pool.
func onPool(s DestinationSpec) bool {
	return s.Type == TypeLocal && s.Local != nil && s.Local.Pool != ""
}

// reasonOf says why a capability can't be had, in a few words.
func reasonOf(err error) string {
	if e := i18n.From(err); e != nil && e.Message != "" {
		return strings.TrimSuffix(e.Message, ".")
	}
	return "it isn't available"
}

// repo is how restic reaches a destination's repository with the backup
// key, or with the key it is moving from when previous is set.
func (a access) repo(ctx context.Context, d *store.Object[DestinationSpec, DestinationStatus], previous bool) (Repo, backupKey, error) {
	key, err := currentKey(ctx, a.rd, a.sec)
	if err != nil {
		return Repo{}, key, err
	}
	r, err := a.location(ctx, d)
	if err != nil {
		return Repo{}, key, err
	}
	r.Password = key.Key
	if previous {
		if key.Previous == "" {
			return Repo{}, key, fmt.Errorf("the backup key replaced no other")
		}
		r.Password = key.Previous
	}
	if err := r.Validate(); err != nil {
		return Repo{}, key, err
	}
	return r, key, nil
}

// BackupTarget is what providers at provide.backup-target implement: a
// place for restic repositories that Racksail doesn't reach itself, such
// as a storage service an add-on knows. The repository is still restic's,
// encrypted with the backup key; the provider only says where it is and
// with which credentials.
type BackupTarget interface {
	// Repository says where the repository is, as restic names it, and the
	// credentials restic reads from its environment for it.
	Repository(ctx context.Context) (TargetRepository, error)
}

// TargetRepository is where a provider's repository is.
type TargetRepository struct {
	Location string            `json:"location" doc:"The repository as restic names it, such as s3:https://host/bucket or azure:container:/path"`
	Env      map[string]string `json:"env,omitempty" doc:"The credentials restic reads from its environment, by the names restic gives them"`
}

// MethodRepository is the method add-ons answer at
// POST /provide/backup-target/repository, taking nothing and answering
// with a TargetRepository.
const MethodRepository = "repository"

// remoteTarget is an add-on's provider, reached over its socket.
type remoteTarget struct{ caller auth.Caller }

// Repository implements BackupTarget.
func (r remoteTarget) Repository(ctx context.Context) (TargetRepository, error) {
	var out TargetRepository
	err := r.caller.Call(ctx, MethodRepository, struct{}{}, &out)
	return out, err
}

// provided asks a destination's provider where its repository is, and
// holds the answer to what restic is given from Racksail's own
// destinations: an add-on is trusted no further than its answers check.
func (a access) provided(ctx context.Context, d *store.Object[DestinationSpec, DestinationStatus]) (string, map[string]string, error) {
	p := d.Spec.Provider
	if a.hooks == nil {
		return "", nil, ErrProvider.New("provider", p.Name, "reason", "providers can't be reached here")
	}
	given := map[string]any{}
	for k, v := range p.Settings {
		given[k] = v
	}
	if p.Secret != "" {
		v, err := secretOf(ctx, a.sec, p.Secret, "secret")
		if err != nil {
			return "", nil, err
		}
		given["secret"] = v
	}
	settings, err := json.Marshal(given)
	if err != nil {
		return "", nil, err
	}
	reg, ok := a.hooks.Provider(hooks.ProvideBackupTarget, p.Name)
	if !ok {
		return "", nil, hooks.ErrUnknownProvider.New("capability", string(hooks.ProvideBackupTarget), "provider", p.Name)
	}
	impl, err := reg.Provider.Open(ctx, settings)
	if err != nil {
		return "", nil, err
	}
	var target BackupTarget
	switch v := impl.(type) {
	case BackupTarget:
		target = v
	case auth.Caller:
		target = remoteTarget{caller: v}
	default:
		return "", nil, ErrProvider.New("provider", p.Name, "reason", fmt.Sprintf("it provides %T", impl))
	}
	repo, err := target.Repository(ctx)
	if err != nil {
		return "", nil, err
	}
	if err := checkLocation(repo.Location); err != nil || path.IsAbs(repo.Location) {
		reason := "a repository on this server isn't a provider's"
		if err != nil {
			reason = err.Error()
		}
		return "", nil, ErrProvider.New("provider", p.Name, "reason", reason)
	}
	probe := Repo{Name: d.Spec.Name, Location: repo.Location, Password: strings.Repeat("k", 16), Env: repo.Env}
	if strings.HasPrefix(repo.Location, "sftp:") {
		return "", nil, ErrProvider.New("provider", p.Name, "reason", "SFTP destinations are Racksail's own, with their host key pinned")
	}
	if err := probe.Validate(); err != nil {
		return "", nil, ErrProvider.New("provider", p.Name, "reason", err.Error())
	}
	return repo.Location, repo.Env, nil
}

// checkS3Endpoint checks an S3 endpoint: a host, with a port when it has
// one, which restic reaches over https.
func checkS3Endpoint(e string) error {
	u, err := url.Parse("https://" + e)
	if err != nil || u.Host != e || u.Path != "" {
		return fmt.Errorf("%q isn't a host name with an optional port", e)
	}
	host := u.Hostname()
	if !validHost(host) {
		return fmt.Errorf("%q isn't a host name", host)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("port %q", p)
		}
	}
	return nil
}
