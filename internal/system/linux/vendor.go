package linux

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// installPauses are the waits before a file to install is asked for again,
// when its server answers with an error of its own. PECL's does so every
// now and then, and a build of PHP with it would fail for nothing else.
var installPauses = []time.Duration{2 * time.Second, 10 * time.Second}

func (p *packages) InstallArchive(ctx context.Context, a system.Archive) error {
	if err := a.Validate(); err != nil {
		return err
	}
	dest := p.h.path(a.Dest)
	if _, err := os.Lstat(dest); err == nil {
		return nil
	}
	parentDir := path.Dir(a.Dest)
	parent := p.h.path(parentDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return mapErr("install archive", a.Dest, err)
	}
	download, err := os.CreateTemp(parent, system.TreeTempPrefix+"download-*")
	if err != nil {
		return mapErr("install archive", a.Dest, err)
	}
	defer os.Remove(download.Name())
	defer download.Close()
	sum, err := p.fetch(ctx, a.URL, a.Size, download)
	if err != nil {
		return err
	}
	var signature, checksums []byte
	if s := a.Signature; s != nil {
		if signature, err = p.get(ctx, s.URL, system.MaxSignatureBytes); err != nil {
			return err
		}
		if s.Checksums != "" {
			if checksums, err = p.get(ctx, s.Checksums, system.MaxChecksumsBytes); err != nil {
				return err
			}
		}
	}
	open := func() (io.ReadCloser, error) { return os.Open(download.Name()) }
	if err := a.Verify(sum, open, signature, checksums); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, system.TreeTempPrefix+"unpack-*")
	if err != nil {
		return mapErr("install archive", a.Dest, err)
	}
	defer os.RemoveAll(staging)
	if err := p.unpack(ctx, a, parentDir, filepath.Base(download.Name()), filepath.Base(staging)); err != nil {
		return fmt.Errorf("unpacking %s: %w", a.URL, err)
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		return err
	}
	err = os.Rename(staging, dest)
	if _, there := os.Lstat(dest); err != nil && there == nil {
		// Something else installed the same archive meanwhile.
		return nil
	}
	return mapErr("install archive", a.Dest, err)
}

// unpack unpacks the downloaded archive into the staging directory, both
// named inside parent. xz has no decoder in the standard library, so tar
// handles those archives; every other format goes through a Tree. A file
// download is moved in as it is, and a compressed one decompressed.
func (p *packages) unpack(ctx context.Context, a system.Archive, parent, archive, staging string) error {
	to := p.h.path(path.Join(parent, staging, a.FileName()))
	switch a.Format {
	case system.FormatFile:
		if err := os.Rename(p.h.path(path.Join(parent, archive)), to); err != nil {
			return err
		}
		return os.Chmod(to, a.FileMode())
	case system.FormatFileBzip2:
		src, err := os.Open(p.h.path(path.Join(parent, archive)))
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := a.CopyFile(dst, src); err != nil {
			dst.Close()
			return err
		}
		if err := dst.Close(); err != nil {
			return err
		}
		return os.Chmod(to, a.FileMode())
	}
	if a.Format == "tar.xz" {
		_, err := p.h.exec(ctx, progTar, "--extract", "--xz", "--file", p.h.path(path.Join(parent, archive)),
			"--directory", p.h.path(path.Join(parent, staging)),
			"--strip-components="+strconv.Itoa(a.StripComponents), "--no-same-owner", "--no-same-permissions")
		if err != nil {
			return err
		}
		return readableByAll(p.h.path(path.Join(parent, staging)))
	}
	t, err := (&files{p.h}).OpenTree(ctx, parent)
	if err != nil {
		return err
	}
	defer t.Close()
	_, err = system.Unpack(ctx, t, system.UnpackSpec{
		Archive: archive, Dest: staging, Format: system.ArchiveFormat(a.Format), StripComponents: a.StripComponents,
	})
	if err != nil {
		return err
	}
	return readableByAll(p.h.path(path.Join(parent, staging)))
}

// readableByAll lets everyone read what an archive unpacked, as with any
// installed software. Some releases ship files only their owner may read,
// such as PHP's generated parsers, and builds read their sources as an
// account of their own. Links are left alone.
func readableByAll(dir string) error {
	return filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		want := mode | 0o444
		if d.IsDir() || mode&0o100 != 0 {
			want |= 0o111
		}
		if want == mode {
			return nil
		}
		return os.Chmod(name, want)
	})
}

// fetch downloads url into w, refusing anything bigger than size, and
// returns the SHA-256 of what it got.
func (p *packages) fetch(ctx context.Context, url string, size int64, w io.WriteSeeker) (string, error) {
	resp, err := p.request(ctx, url, installPauses...)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, sum), io.LimitReader(resp.Body, size+1))
	if err != nil {
		return "", fmt.Errorf("downloading %s: %w", url, err)
	}
	if n > size {
		return "", fmt.Errorf("%s is larger than the expected %d bytes: %w", url, size, system.ErrTooLarge)
	}
	if _, err := w.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// get downloads a small file, such as a signature, into memory.
func (p *packages) get(ctx context.Context, url string, max int64) ([]byte, error) {
	resp, err := p.request(ctx, url, installPauses...)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes: %w", url, max, system.ErrTooLarge)
	}
	return data, nil
}

// Fetch implements system.Packages.
func (p *packages) Fetch(ctx context.Context, url string) (io.ReadCloser, error) {
	if err := system.CheckFetchURL(url); err != nil {
		return nil, err
	}
	resp, err := p.request(ctx, url)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// FetchSize implements system.FetchSizer with a HEAD request.
func (p *packages) FetchSize(ctx context.Context, url string) (int64, error) {
	if err := system.CheckFetchURL(url); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := p.h.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("asking about %s: %w", url, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 {
		return 0, fmt.Errorf("%s doesn't say how large it is (%s): %w", url, resp.Status, system.ErrNotFound)
	}
	return resp.ContentLength, nil
}

// request asks for a file, and after each pause once more when the server
// says that the fault is its own.
func (p *packages) request(ctx context.Context, url string, pauses ...time.Duration) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for {
		resp, err := p.h.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("downloading %s: %w", url, err)
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		resp.Body.Close()
		if resp.StatusCode < http.StatusInternalServerError || len(pauses) == 0 {
			return nil, fmt.Errorf("downloading %s: %s", url, resp.Status)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("downloading %s: %w", url, ctx.Err())
		case <-time.After(pauses[0]):
		}
		pauses = pauses[1:]
	}
}
