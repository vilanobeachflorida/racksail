package performance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The tools image optimization runs, from Debian's jpegoptim, optipng and
// webp packages, which the first run installs.
const (
	progJpegoptim  = "/usr/bin/jpegoptim"
	progOptipng    = "/usr/bin/optipng"
	progCwebp      = "/usr/bin/cwebp"
	progSystemdRun = "/usr/bin/systemd-run"
)

// imageToolsUpstream is the tools' entry in the manifest, whose Debian
// packages the first run installs.
const imageToolsUpstream = "image-tools"

// Limits of one run, so a site with very many images is done over several
// and no single run holds its files for long.
const (
	maxImagesPerRun = 5000
	maxWebPPerRun   = 500
	imageBatch      = 100
	minImageBytes   = 2 << 10
	maxImageBytes   = 64 << 20
	defaultQuality  = 82
	// Each batch runs in a unit of its own, within the account's slice.
	imageMemoryMB   = 512
	imageCPUPercent = 100
	imageTasks      = 16
	imageTimeout    = 30 * time.Minute
	// imageRunTime bounds a whole run, so it ends well within the job
	// that runs it; what is left waits for the next run.
	imageRunTime = 40 * time.Minute
)

// imageUnitPrefix starts the names of the units image runs start.
const imageUnitPrefix = "racksail-perf-images-"

// ImagesInput says which of a site's images to optimize, and how.
type ImagesInput struct {
	Account string `json:"account" doc:"The slug of the site's account, whose user the tools run as"`
	Site    string `json:"site" doc:"The site's name within its account"`
	// Paths are folders relative to the site's directory.
	Paths []string `json:"paths" doc:"Folders of the site's directory whose images are optimized"`
	// Since leaves out images that didn't change after it.
	Since   time.Time `json:"since,omitzero" doc:"Only images changed after this are optimized"`
	Lossy   bool      `json:"lossy,omitempty" doc:"Recompress JPEG images at the quality given"`
	Quality int       `json:"quality,omitempty" doc:"The JPEG quality lossy recompression and WebP copies keep"`
	WebP    bool      `json:"webp,omitempty" doc:"Write a WebP copy beside each image"`
	// MaxFiles caps the images one run looks at.
	MaxFiles int `json:"maxFiles,omitempty" doc:"The most images the run looks at"`
}

// Validate implements agent.Input.
func (in ImagesInput) Validate() error {
	if err := (PHPInput{Account: in.Account, Site: in.Site}).Validate(); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > 20 {
		return fmt.Errorf("a run optimizes 1 to 20 folders: %w", system.ErrInvalid)
	}
	for _, p := range in.Paths {
		if _, err := cleanSitePath(p); err != nil {
			return err
		}
	}
	if in.Quality < 0 || in.Quality > 100 || in.MaxFiles < 0 || in.MaxFiles > maxImagesPerRun {
		return fmt.Errorf("quality or limit: %w", system.ErrInvalid)
	}
	return nil
}

// cleanSitePath cleans a folder of a site's files: relative, inside the
// site, without control characters.
func cleanSitePath(p string) (string, error) {
	if p == "" || path.IsAbs(p) || strings.ContainsAny(p, "\x00\r\n") || len(p) > 500 {
		return "", fmt.Errorf("folder %q: %w", p, system.ErrInvalid)
	}
	c := path.Clean(p)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("folder %q climbs out of the site: %w", p, system.ErrInvalid)
	}
	return c, nil
}

// siteDirOf is where web hosting keeps a site's files.
func siteDirOf(account, site string) string {
	return path.Join(system.AccountDir(account), "sites", site)
}

// imageUnitArgs is systemd-run's argument vector for one batch of a tool:
// a unit of the account's own in its slice, with the sandbox of its sites
// and only the site's directory writable, at the lowest priority, which
// systemd-run waits for.
func imageUnitArgs(account, siteDir, unit string, argv []string) ([]string, error) {
	box := system.Sandbox{User: account, Group: account, BindPaths: []string{siteDir}}
	entries, err := box.Entries()
	if err != nil {
		return nil, err
	}
	args := []string{
		"--wait", "--pipe", "--collect", "--quiet", "--expand-environment=no", "--service-type=exec", "--unit=" + unit,
		"--uid=" + account, "--gid=" + account, "--working-directory=" + siteDir,
		"--slice=" + system.AccountSlice(account), "--nice=19",
	}
	for _, e := range entries {
		if e.Key == "User" || e.Key == "Group" {
			continue
		}
		args = append(args, "--property="+e.Key+"="+e.Value)
	}
	args = append(args,
		"--property=MemoryMax="+strconv.Itoa(imageMemoryMB)+"M", "--property=CPUQuota="+strconv.Itoa(imageCPUPercent)+"%",
		"--property=TasksMax="+strconv.Itoa(imageTasks), "--property=RuntimeMaxSec="+system.Seconds(imageTimeout),
		"--property=IOWeight=20", "--",
	)
	return append(args, argv...), nil
}

// imageUnit names a unit of an image run.
func imageUnit(account, site string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return imageUnitPrefix + account + "-" + site + "-" + hex.EncodeToString(b[:]) + ".service"
}

// toolArgs is what a tool is given for a batch of images. What changes how
// an image looks is kept: a JPEG's Exif data, which says which way up it
// is, and its color profile, and a PNG's color chunks; jpegoptim drops
// comments, IPTC and XMP, which don't.
func toolArgs(kind string, lossy bool, quality int, files []string) []string {
	switch kind {
	case "jpeg":
		argv := []string{progJpegoptim, "--quiet", "--preserve", "--strip-com", "--strip-iptc", "--strip-xmp", "--all-progressive"}
		if lossy {
			argv = append(argv, "--max="+strconv.Itoa(quality))
		}
		return append(append(argv, "--"), files...)
	case "png":
		return append([]string{progOptipng, "-quiet", "-o2", "-preserve", "--"}, files...)
	}
	return nil
}

// webpArgs is what cwebp is given for one image, whose name is absolute,
// so it can't be read as an option. The copy keeps the image's Exif data
// and color profile, as the image does.
func webpArgs(quality int, image string) []string {
	return []string{progCwebp, "-quiet", "-q", strconv.Itoa(quality), "-metadata", "exif,icc", image, "-o", image + ".webp"}
}

// OptimizeImages makes a site's images smaller, as the account's own user
// in its sandbox.
var OptimizeImages = agent.Register(agent.Def[ImagesInput, ImageRun]{
	Name:    "performance.OptimizeImages",
	Summary: "Make a site's images smaller",
	Description: "Walks folders of a site's directory without following links and runs jpegoptim on JPEG images and optipng on PNG " +
		"images changed since a time, in batches, as the account's user in its sites' sandbox and slice at the lowest priority, keeping " +
		"every pixel unless lossy recompression is asked for, and optionally writes a WebP copy beside each with cwebp. Images the " +
		"tools can't make smaller are left as they are.",
	Run: func(ctx context.Context, env *agent.Env, in ImagesInput) (ImageRun, error) {
		run := ImageRun{Started: time.Now().UTC()}
		u, err := env.System.Users.LookupUser(ctx, in.Account)
		if err != nil {
			return run, fmt.Errorf("the account's user %s: %w", in.Account, err)
		}
		if u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax {
			return run, fmt.Errorf("%s isn't an account's user: %w", in.Account, system.ErrInvalid)
		}
		dir := siteDirOf(in.Account, in.Site)
		files := env.System.Files.Beneath(dir)
		if _, err := files.Stat(ctx, dir); err != nil {
			return run, err
		}
		images, more, err := findImages(ctx, files, dir, in)
		if err != nil {
			return run, err
		}
		run.More = more
		if env.Check {
			run.Files = len(images)
			return run, nil
		}
		quality := orDefault(in.Quality, defaultQuality)
		sizes := map[string]int64{}
		byKind := map[string][]string{}
		for _, img := range images {
			sizes[img.Path] = img.Size
			byKind[imageKind(img.Path)] = append(byKind[imageKind(img.Path)], img.Path)
		}
		deadline := time.Now().Add(imageRunTime)
		for _, kind := range []string{"jpeg", "png"} {
			list := byKind[kind]
			for start := 0; start < len(list); start += imageBatch {
				if err := ctx.Err(); err != nil {
					return run, err
				}
				if time.Now().After(deadline) {
					run.More = true
					break
				}
				batch := list[start:min(start+imageBatch, len(list))]
				args, err := imageUnitArgs(in.Account, dir, imageUnit(in.Account, in.Site), toolArgs(kind, in.Lossy, quality, batch))
				if err != nil {
					return run, err
				}
				// A tool that couldn't make one image smaller exits with an
				// error for the batch; what each image is now tells.
				_, toolErr := env.System.Exec.Run(ctx, system.Command{Path: progSystemdRun, Args: args, Timeout: imageTimeout + time.Minute})
				if toolErr != nil && !isExit(toolErr) {
					return run, toolErr
				}
				run.Files += len(batch)
				for _, p := range batch {
					run.BytesBefore += sizes[p]
					st, err := files.Stat(ctx, p)
					switch {
					case err != nil || st.IsSymlink():
						run.Failed++
						run.BytesAfter += sizes[p]
					default:
						run.BytesAfter += st.Size
						if st.Size < sizes[p] {
							run.Optimized++
						}
						sizes[p] = st.Size
					}
				}
			}
		}
		if in.WebP {
			written := 0
			for _, img := range images {
				if err := ctx.Err(); err != nil {
					return run, err
				}
				if written >= maxWebPPerRun || time.Now().After(deadline) {
					run.More = true
					break
				}
				if st, err := files.Stat(ctx, img.Path+".webp"); err == nil && !st.ModTime.Before(img.ModTime) {
					continue
				}
				args, err := imageUnitArgs(in.Account, dir, imageUnit(in.Account, in.Site), webpArgs(quality, img.Path))
				if err != nil {
					return run, err
				}
				written++
				if _, err := env.System.Exec.Run(ctx, system.Command{Path: progSystemdRun, Args: args, Timeout: 5 * time.Minute}); err != nil {
					if !isExit(err) {
						return run, err
					}
					run.Failed++
					continue
				}
				run.WebP++
			}
		}
		run.Finished = time.Now().UTC()
		return run, nil
	},
})

// findImages lists the images of a run's folders changed since its time,
// at most its limit, without following links.
func findImages(ctx context.Context, files system.Files, dir string, in ImagesInput) ([]system.FileInfo, bool, error) {
	limit := orDefault(in.MaxFiles, maxImagesPerRun)
	var images []system.FileInfo
	more := false
	var walk func(string) error
	walk = func(p string) error {
		entries, err := files.ReadDir(ctx, p)
		if errors.Is(err, system.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			if len(images) >= limit {
				more = true
				return nil
			}
			switch {
			case e.IsSymlink():
			case e.IsDir():
				if err := walk(e.Path); err != nil {
					return err
				}
			case e.Mode.IsRegular() && imageKind(e.Path) != "" && e.Size >= minImageBytes && e.Size <= maxImageBytes && e.ModTime.After(in.Since):
				images = append(images, e)
			}
		}
		return nil
	}
	for _, p := range in.Paths {
		rel, err := cleanSitePath(p)
		if err != nil {
			return nil, false, err
		}
		if err := walk(path.Join(dir, rel)); err != nil {
			return nil, false, err
		}
	}
	slices.SortFunc(images, func(a, b system.FileInfo) int { return strings.Compare(a.Path, b.Path) })
	return images, more, nil
}

// isExit says a program ran and exited with an error, as opposed to not
// running at all.
func isExit(err error) bool {
	var exit *system.ExitError
	return errors.As(err, &exit)
}

// imageKind is jpeg or png for the images the tools take, by name.
func imageKind(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".jpg", ".jpeg":
		return "jpeg"
	case ".png":
		return "png"
	}
	return ""
}

// uploadsOf is the folder of a site's files an app keeps uploaded images
// in, or "." for the whole of them.
func uploadsOf(app string) string {
	switch app {
	case "wordpress", "woocommerce":
		return "wp-content/uploads"
	case "magento":
		return "pub/media"
	case "laravel":
		return "storage/app/public"
	}
	return "."
}

// imageFolders turns folders of a site's files into folders of its
// directory. A site edited in place keeps its files in files; a deployed
// one keeps what stays from one release to the next, uploads included, in
// shared, while every deploy replaces its releases.
func imageFolders(direct bool, app string, paths []string) []string {
	base := "shared"
	if direct {
		base = "files"
	}
	if len(paths) == 0 {
		paths = []string{uploadsOf(app)}
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, path.Join(base, p))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
