package updates

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/semver"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A server that runs from a USB stick gets Debian's updates as a new system
// image, which the stick tries at the next start. Every release has one.
// When Debian fixes something in between, the release workflow makes a
// release with nothing but a new image of the same Racksail, whose tag has
// the day after a plus, such as v1.2.3+20261222. Nothing here concerns
// servers that were installed to a disk, which pass such releases over.

// SystemImage is an image a server's stick could get.
type SystemImage struct {
	Tag      string    `json:"tag" doc:"The tag on GitHub of the release that has the image, such as v1.2.3+20261222"`
	Version  string    `json:"version" doc:"The image's version: Racksail's and the day its Debian system was built" example:"1.2.3+20261222"`
	Racksail string    `json:"racksail" doc:"The version of Racksail in the image" example:"1.2.3"`
	Channel  Channel   `json:"channel" enum:"stable,beta,nightly" doc:"The channel the release is on"`
	Built    time.Time `json:"built" doc:"When the image's Debian system was built"`
	NotesURL string    `json:"notesUrl,omitempty" doc:"The release notes"`
	// DownloadBytes leaves out what the running image has too.
	DownloadBytes int64 `json:"downloadBytes" doc:"How much of the image there is to download, in bytes"`
	CompilesZFS   bool  `json:"compilesZfs,omitempty" doc:"Whether the server compiles ZFS for the image before it writes it to the stick, which takes a few minutes and downloads the compiler from Debian"`
}

// imageRelease is a release that may have an image.
type imageRelease struct {
	tag     string
	version Version
	channel Channel
	// day is set for a release of nothing but a newer image.
	day string
}

var (
	imageDay  = lazyregexp.New(`^20[0-9]{6}$`)
	imageArch = lazyregexp.New(`^(amd64|arm64)$`)
)

// imageTag reads the tag of a release that may have an image.
func imageTag(tag string) (imageRelease, error) {
	v, err := ParseVersion(tag)
	if err != nil {
		return imageRelease{}, err
	}
	r := imageRelease{tag: tag, day: v.Build}
	if r.day != "" && !imageDay.MatchString(r.day) {
		return r, fmt.Errorf("%q isn't a release tag", tag)
	}
	v.Build = ""
	r.version = v
	if r.channel, err = ChannelOf(v.String()); err != nil || tag != r.name() {
		return r, fmt.Errorf("%q isn't a release tag", tag)
	}
	return r, nil
}

func (r imageRelease) name() string {
	if r.day != "" {
		return "v" + r.version.String() + "+" + r.day
	}
	return "v" + r.version.String()
}

// identity is who signs the release's files. One of nothing but an image is
// made on main, long after its Racksail was released.
func (r imageRelease) identity() (sigstore.Identity, error) {
	if r.day != "" {
		return sigstore.Identity{Subject: Workflow + "@refs/heads/main", Issuer: Issuer}, nil
	}
	return Identity(r.tag)
}

// compareImages orders images by their Racksail, then by their Debian
// system.
func compareImages(a, b Version, dayA, dayB string) int {
	if c := a.Compare(b); c != 0 {
		return c
	}
	return strings.Compare(dayA, dayB)
}

// imageReleases lists the releases on a channel that may have an image, the
// newest first.
func (c *Client) imageReleases(ctx context.Context, ch Channel) ([]imageRelease, error) {
	list, err := c.list(ctx)
	if err != nil {
		return nil, err
	}
	var out []imageRelease
	for _, r := range list {
		if rel, err := imageTag(r.TagName); err == nil && !r.Draft && ch.Accepts(rel.channel) {
			out = append(out, rel)
		}
	}
	slices.SortFunc(out, func(a, b imageRelease) int { return compareImages(b.version, a.version, b.day, a.day) })
	return out, nil
}

// image fetches the description of a release's image and checks that the
// release workflow signed it. A release without one is errNotThere.
func (c *Client) image(ctx context.Context, root *sigstore.TrustedRoot, r imageRelease, name string) (usb.Image, error) {
	data, err := c.fetch(ctx, c.releaseURLs(r.tag, name), maxSmall)
	if err != nil {
		return usb.Image{}, err
	}
	bundle, err := c.fetch(ctx, c.releaseURLs(r.tag, name+BundleSuffix), maxSmall)
	if err != nil {
		return usb.Image{}, fmt.Errorf("fetching the signature of the image in %s: %w", r.tag, err)
	}
	return readImage(root, r, data, bundle)
}

// readImage reads the description of a release's image once its signature
// holds.
func readImage(root *sigstore.TrustedRoot, r imageRelease, data, bundle []byte) (usb.Image, error) {
	id, err := r.identity()
	if err != nil {
		return usb.Image{}, err
	}
	sum := sha256.Sum256(data)
	if _, err := sigstore.Verify(root, bundle, sum[:], id); err != nil {
		return usb.Image{}, fmt.Errorf("the image in %s isn't signed by Racksail's release workflow: %w", r.tag, err)
	}
	i, err := usb.ParseImage(data)
	if err != nil {
		return usb.Image{}, fmt.Errorf("reading the image in %s: %w", r.tag, err)
	}
	if usb.RacksailVersion(i.Version) != r.version.String() || r.day != "" && usb.DebianDate(i.Version) != r.day {
		return usb.Image{}, fmt.Errorf("the image fetched for %s is %s", r.tag, i.Version)
	}
	return i, nil
}

// imageTries is how many releases without an image are passed over, such
// as one whose image couldn't be built.
const imageTries = 5

// FindImage returns the newest image on the channel with a newer Debian
// system, or a newer Racksail, than the one the server runs or will try at
// its next start; nil when there is none.
func (u *Updater) FindImage(ctx context.Context, st agent.StickState) (*SystemImage, error) {
	if u.dev() {
		return nil, ErrDevBuild.New()
	}
	s, err := u.Settings(ctx)
	if err != nil || s == nil {
		return nil, fmt.Errorf("updates: reading the settings: %w", err)
	}
	running, err := ParseVersion(u.opts.Build.Version)
	if err != nil {
		return nil, err
	}
	have, day := running, usb.DebianDate(st.Image)
	if st.Next != "" {
		day = usb.DebianDate(st.Next)
		if next, err := ParseVersion(usb.RacksailVersion(st.Next)); err == nil && next.Compare(have) > 0 {
			have = next
		}
	}
	c := u.client(s.Spec)
	releases, err := c.imageReleases(ctx, s.Spec.Channel)
	if err != nil {
		return nil, err
	}
	root, _, err := c.TrustedRoot(ctx, filepath.Join(u.opts.StateDir, "updates"))
	if err != nil {
		return nil, err
	}
	name := usb.ReleaseImage(u.opts.Arch, st.Has(usb.LayerFirmware))
	for tries, r := range releases {
		if tries == imageTries || r.version.Compare(have) < 0 || r.day != "" && compareImages(r.version, have, r.day, day) <= 0 {
			break
		}
		i, err := c.image(ctx, root, r, name)
		if errors.Is(err, errNotThere) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if compareImages(r.version, have, usb.DebianDate(i.Version), day) <= 0 {
			break
		}
		return &SystemImage{
			Tag: r.tag, Version: i.Version, Racksail: r.version.String(), Channel: r.channel, Built: i.Built,
			NotesURL: "https://github.com/" + Repository + "/releases/tag/" + r.tag, DownloadBytes: toDownload(i, st.Layers), CompilesZFS: usb.CompilesZFS(st.State, i),
		}, nil
	}
	return nil, nil
}

// toDownload is how much of an image a server lacks that runs one of the
// layers given. The kernel and its start files change with the Debian
// system.
func toDownload(i usb.Image, layers []string) int64 {
	n := i.Size()
	for _, l := range i.Layers {
		if !slices.Contains(layers, l.Name()) {
			continue
		}
		n -= l.Size
		if l.Kind == usb.LayerDebian {
			for _, f := range i.Boot {
				n -= f.Size
			}
		}
	}
	return n
}

// installImageInput is what the agent is asked to do for an image.
func (u *Updater) installImageInput(spec SettingsSpec, i SystemImage, keepRacksail bool) InstallImageInput {
	c := u.client(spec)
	return InstallImageInput{
		Tag: i.Tag, Image: i.Version, Arch: u.opts.Arch, KeepRacksail: keepRacksail,
		Folders: c.releaseFolders(i.Tag), TrustedRootURLs: c.TrustedRootURLs(), DownloadBytes: i.DownloadBytes, CompileZFS: i.CompilesZFS,
	}
}

// PlanImage says what putting an image on the stick does.
func (u *Updater) PlanImage(ctx context.Context, i SystemImage, keepRacksail bool) ([]system.Effect, error) {
	s, err := u.Settings(ctx)
	if err != nil || s == nil {
		return nil, fmt.Errorf("updates: reading the settings: %w", err)
	}
	return installImageEffects(u.installImageInput(s.Spec, i, keepRacksail)), nil
}

// InstallImage has the agent put an image on the stick, for the next start
// to try, and schedules that start when the settings allow one. With
// keepRacksail the image gets the Racksail the server runs in the place of
// its own.
func (u *Updater) InstallImage(ctx context.Context, i SystemImage, keepRacksail bool, opts agent.CallOptions) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := u.busy(); err != nil {
		return err
	}
	s, err := u.Settings(ctx)
	if err != nil || s == nil {
		return fmt.Errorf("updates: reading the settings: %w", err)
	}
	if _, err := InstallImage.Call(ctx, u.opts.Agent, u.installImageInput(s.Spec, i, keepRacksail), opts); err != nil {
		return ErrUpdateFailed.Wrap(err, "reason", i18n.From(err).Message)
	}
	if os := u.afterUpgrade(ctx, s, u.opts.Now().UTC()); os != nil {
		return u.setStatus(ctx, func(st *SettingsStatus) { st.OS = os })
	}
	return nil
}

// ImagePolicy is what the settings have a server do with new images by
// itself.
type ImagePolicy struct {
	// Install has it put them on the stick now: they bring Debian's
	// security updates, so they come with those, in the window.
	Install bool
	// Racksail lets them bring a newer Racksail than the one in Running,
	// but not the one that was RolledBack last.
	Racksail   bool
	Running    string
	RolledBack string
}

// ImagePolicy reads it.
func (u *Updater) ImagePolicy(ctx context.Context) (ImagePolicy, error) {
	s, err := u.Settings(ctx)
	if err != nil || s == nil {
		return ImagePolicy{}, err
	}
	return ImagePolicy{
		Install: s.Spec.packages().Security && s.Spec.Window.Open(u.opts.Now()), Racksail: s.Spec.Automatic,
		Running: u.opts.Build.Version, RolledBack: rolledBack(s.Status.Last),
	}, nil
}

// InstallImageInput names the system image to put on the server's stick.
type InstallImageInput struct {
	Tag string `json:"tag" doc:"The release's tag, such as v1.2.3 or v1.2.3+20261222"`
	// Image is the version the panel saw.
	Image string `json:"image" doc:"The image's version, such as 1.2.3+20261222"`
	Arch  string `json:"arch" doc:"The server's architecture, such as amd64"`
	// KeepRacksail takes only the Debian system of the image.
	KeepRacksail bool `json:"keepRacksail,omitempty" doc:"Put the Racksail that runs in the place of the image's own, so that only Debian changes"`
	// Folders are tried in order for each file.
	Folders         []string `json:"folders" doc:"The folders the release's files can be downloaded from, mirrors first"`
	TrustedRootURLs []string `json:"trustedRootUrls" doc:"Where Sigstore's trusted root, which the agent pins, can be downloaded"`
	DownloadBytes   int64    `json:"downloadBytes,omitempty" doc:"About how much there is to download, for the preview"`
	CompileZFS      bool     `json:"compileZfs,omitempty" doc:"Whether ZFS has to be compiled for the image, for the preview"`
}

// Validate implements agent.Input.
func (in InstallImageInput) Validate() error {
	if _, err := imageTag(in.Tag); err != nil {
		return err
	}
	if !system.ValidImageVersion(in.Image) {
		return fmt.Errorf("%q isn't an image's version", in.Image)
	}
	if !imageArch.MatchString(in.Arch) {
		return fmt.Errorf("there are no images for %q", in.Arch)
	}
	if err := checkURLs("folders", in.Folders); err != nil {
		return err
	}
	return checkURLs("trusted root URLs", in.TrustedRootURLs)
}

func installImageEffects(in InstallImageInput) []system.Effect {
	effects := []system.Effect{{Type: system.EffectDownload, Action: "download", Target: usb.Downloads + "/" + in.Image, Source: firstOf(in.Folders), DownloadBytes: in.DownloadBytes}}
	if in.CompileZFS {
		effects = append(effects, system.Effect{Type: system.EffectDownload, Action: "compile", Target: system.ZFSModulePackage, Source: "Debian"})
	}
	return append(effects, system.Effect{Type: system.EffectStorage, Action: "put-image", Target: "usb stick", Detail: in.Image})
}

// InstallImage puts a release's system image on the stick the server runs
// from.
var InstallImage = agent.Register(agent.Def[InstallImageInput, agent.Result]{
	Name:    "InstallImage",
	Summary: "Put a new system image on the USB stick",
	Description: "On a server that runs from a USB stick, downloads what its stick lacks of a release's system image, checks it against the image's description and " +
		"that against its Sigstore signature by Racksail's release workflow, and writes it beside the images the stick has. The next start tries it, and goes back to the one " +
		"before unless it proves itself within fifteen minutes. A server that uses ZFS compiles it for an image with another Debian system first. The running system stays as it is.",
	Effects: installImageEffects,
	Run: func(ctx context.Context, env *agent.Env, in InstallImageInput) (agent.Result, error) {
		sys, effects := env.System, installImageEffects(in)
		st, stick, err := usb.ReadState(ctx, sys.Files)
		if err != nil {
			return agent.Result{}, err
		}
		if !stick {
			return agent.Result{}, errors.New("this server runs from a disk, so it has no stick to put an image on")
		}
		if err := stickReady(ctx, sys.Files); err != nil {
			return agent.Result{}, err
		}
		rel, err := imageTag(in.Tag)
		if err != nil {
			return agent.Result{}, err
		}
		running, err := semver.Parse(Build().Version)
		racksail := rel.version
		if in.KeepRacksail {
			racksail = running
		}
		if err == nil && compareImages(racksail, running, usb.DebianDate(in.Image), usb.DebianDate(st.Image)) <= 0 {
			return agent.Result{}, fmt.Errorf("the image %s is no newer than what the server runs", in.Image)
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		rootJSON, err := fetchSmall(ctx, sys, in.TrustedRootURLs)
		if err != nil {
			return agent.Result{}, fmt.Errorf("fetching Sigstore's trusted root: %w", err)
		}
		root, err := PinnedRoot(rootJSON)
		if err != nil {
			return agent.Result{}, err
		}
		name := usb.ReleaseImage(in.Arch, st.Has(usb.LayerFirmware))
		data, err := fetchSmall(ctx, sys, inFolders(in.Folders, name))
		if err != nil {
			return agent.Result{}, fmt.Errorf("fetching the image's description: %w", err)
		}
		bundle, err := fetchSmall(ctx, sys, inFolders(in.Folders, name+BundleSuffix))
		if err != nil {
			return agent.Result{}, fmt.Errorf("fetching the image's signature: %w", err)
		}
		image, err := readImage(root, rel, data, bundle)
		if err != nil {
			return agent.Result{}, err
		}
		if image.Version != in.Image {
			return agent.Result{}, fmt.Errorf("%s has the image %s, not %s", in.Tag, image.Version, in.Image)
		}
		say := func(line string) {
			if env.Log != nil {
				env.Log.Info(line)
			}
		}
		return agent.Changed(effects...), putImage(ctx, sys, st, image, in, say)
	},
})

func inFolders(folders []string, name string) []string {
	out := make([]string, 0, len(folders))
	for _, f := range folders {
		out = append(out, strings.TrimSuffix(f, "/")+"/"+name)
	}
	return out
}

// putImage downloads what the stick lacks of an image to the data pool and
// writes the image to the stick from there.
func putImage(ctx context.Context, sys *system.Backend, st usb.State, image usb.Image, in InstallImageInput, say func(string)) error {
	stick, err := usb.Open(sys, st.Stick)
	if err != nil {
		return err
	}
	on, err := stick.Read(ctx)
	if err != nil {
		return err
	}
	if in.KeepRacksail {
		if image, err = withRacksail(image, Build().Version, on.Images); err != nil {
			return err
		}
	}
	dir := path.Join(usb.Downloads, image.Version)
	clean := func() error {
		if err := sys.Files.RemoveAll(context.WithoutCancel(ctx), usb.Downloads); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		return nil
	}
	if err := errors.Join(clean(), mkdirAll(ctx, sys.Files, dir)); err != nil {
		return err
	}
	defer func() { _ = clean() }()
	for _, f := range on.Lacks(image) {
		if err := download(ctx, sys, inFolders(in.Folders, usb.ReleaseFile(in.Arch, f)), path.Join(dir, f.Name), f.Size, f.SHA256); err != nil {
			return fmt.Errorf("downloading %s of the image %s: %w", f.Name, image.Version, err)
		}
	}
	return usb.Offer(ctx, sys, image, dir, say)
}

// withRacksail is an image with a version of Racksail in the place of its
// own, from one of the images that have it.
func withRacksail(i usb.Image, version string, have []usb.Image) (usb.Image, error) {
	for _, h := range have {
		if l, ok := h.Layer(usb.LayerRacksail); ok && usb.RacksailVersion(h.Version) == version {
			day := usb.DebianDate(i.Version)
			i = i.With(l)
			i.Version = version + "+" + day
			return i, nil
		}
	}
	return i, fmt.Errorf("the stick doesn't have Racksail %s yet, which the server runs; it gets it within a few minutes", version)
}
