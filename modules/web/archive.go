package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An app's release, such as WordPress's zip, is downloaded into the site's
// directory, checked against the checksum and size its settings pin, and
// unpacked there as the account, through a view of the directory that
// follows no link the account planted. Catalog apps install this way.

// downloadsDir is where releases wait to be unpacked, within a site's
// directory.
const downloadsDir = ".racksail/downloads"

// FetchReleaseInput says which release to unpack where.
type FetchReleaseInput struct {
	Site    SiteDir       `json:"site" doc:"The site"`
	Archive ArchiveSource `json:"archive" doc:"The release, with the checksum and size it must have"`
	// Dest is a release's directory, or the files of a site edited in
	// place.
	Dest string `json:"dest" doc:"Where to unpack it within the site's directory: releases/<release>, or files"`
	// OnlyIfEmpty leaves files people already have alone.
	OnlyIfEmpty bool `json:"onlyIfEmpty,omitempty" doc:"Unpack only when the destination is empty or missing, leaving files already there alone"`
}

// Validate checks the site, the release and where it goes.
func (in FetchReleaseInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if err := in.Archive.check(); err != nil {
		return fmt.Errorf("the release: %w", err)
	}
	if in.Dest != "files" {
		dir, release := path.Split(in.Dest)
		if dir != "releases/" || !releasePattern.MatchString(release) {
			return fmt.Errorf("%q isn't a release's directory or the site's files", in.Dest)
		}
	}
	return nil
}

// FetchedRelease says whether a release was unpacked.
type FetchedRelease struct {
	agent.Result
	// Kept says the destination had files, which were left alone.
	Kept bool `json:"kept,omitempty" doc:"Whether files were already there and were left alone"`
}

// FetchRelease downloads an app's release and unpacks it in a site's
// directory.
var FetchRelease = agent.Register(agent.Def[FetchReleaseInput, FetchedRelease]{
	Name:    "web.FetchRelease",
	Summary: "Unpack an app's release into a site",
	Description: "Downloads an app's release over HTTPS, checks it against the SHA-256 checksum and size the site's settings pin, and unpacks it " +
		"into a release of the site or its files, as the site's account. A release that doesn't match is refused before anything is unpacked.",
	Effects: func(in FetchReleaseInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectDownload, Action: "download", Target: in.Archive.URL, DownloadBytes: in.Archive.Size},
			{Type: system.EffectFile, Action: "unpack", Target: path.Join(in.Site.Path(), in.Dest)},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in FetchReleaseInput) (FetchedRelease, error) {
		effects := []system.Effect{
			{Type: system.EffectDownload, Action: "download", Target: in.Archive.URL, DownloadBytes: in.Archive.Size},
			{Type: system.EffectFile, Action: "unpack", Target: path.Join(in.Site.Path(), in.Dest)},
		}
		tree, err := env.System.Files.OpenTree(ctx, in.Site.Path())
		if errors.Is(err, system.ErrNotFound) && env.Check {
			// A preview of a new site: its directory comes first.
			return FetchedRelease{Result: agent.Changed(effects...)}, nil
		}
		if err != nil {
			return FetchedRelease{}, err
		}
		defer tree.Close()
		if entries, err := tree.ReadDir(in.Dest); err == nil && len(entries) > 0 {
			if in.OnlyIfEmpty {
				return FetchedRelease{Result: agent.Unchanged(), Kept: true}, nil
			}
			return FetchedRelease{}, fmt.Errorf("%s isn't empty: %w", in.Dest, system.ErrNotEmpty)
		} else if err != nil && !errors.Is(err, system.ErrNotFound) {
			return FetchedRelease{}, err
		}
		if env.Check {
			return FetchedRelease{Result: agent.Changed(effects...)}, nil
		}
		if err := checkAccountUser(ctx, env, in.Site.Account); err != nil {
			return FetchedRelease{}, err
		}
		format := in.Archive.archiveFormat()
		name := path.Join(downloadsDir, in.Archive.SHA256+"."+format)
		owner := in.Site.owner()
		if err := mkdirTree(tree, downloadsDir, owner); err != nil {
			return FetchedRelease{}, err
		}
		defer tree.Remove(name)
		if err := download(ctx, env, tree, name, in.Archive, owner); err != nil {
			return FetchedRelease{}, err
		}
		stats, err := system.Unpack(ctx, tree, system.UnpackSpec{
			Archive: name, Dest: in.Dest, Format: system.ArchiveFormat(format), StripComponents: in.Archive.Strip, Owner: owner,
		})
		if err != nil {
			return FetchedRelease{}, fmt.Errorf("unpacking %s: %w", in.Archive.URL, err)
		}
		effects[1].DiskBytes = stats.Bytes
		return FetchedRelease{Result: agent.Changed(effects...)}, nil
	},
})

// mkdirTree makes a directory and its parents within a tree.
func mkdirTree(tree system.Tree, dir string, owner system.Owner) error {
	if dir == "." || dir == "" {
		return nil
	}
	if info, err := tree.Lstat(dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s isn't a directory: %w", dir, system.ErrInvalid)
		}
		return nil
	}
	if err := mkdirTree(tree, path.Dir(dir), owner); err != nil {
		return err
	}
	if err := tree.Mkdir(dir, 0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// download fetches a release into the tree, refusing what isn't the size
// and checksum it should be.
func download(ctx context.Context, env *agent.Env, tree system.Tree, name string, a ArchiveSource, owner system.Owner) error {
	body, err := env.System.Packages.Fetch(ctx, a.URL)
	if err != nil {
		return err
	}
	defer body.Close()
	sum := sha256.New()
	n, err := tree.Create(name, io.TeeReader(io.LimitReader(body, a.Size+1), sum), 0o600, owner)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", a.URL, err)
	}
	switch {
	case n != a.Size:
		return fmt.Errorf("%s is %d bytes, not the %d the site's settings say: %w", a.URL, n, a.Size, system.ErrInvalid)
	case hex.EncodeToString(sum.Sum(nil)) != a.SHA256:
		return fmt.Errorf("%s doesn't match the checksum the site's settings pin: %w", a.URL, system.ErrInvalid)
	}
	return nil
}
