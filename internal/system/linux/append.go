package linux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// AppendFrom implements system.Appender. Unlike WriteFile it writes in
// place, so what it added stays when the reader fails, which is what lets
// a download resume.
func (f *files) AppendFrom(ctx context.Context, p string, r io.Reader, perm fs.FileMode, owner system.Owner) (int64, error) {
	if err := checkPath(p); err != nil {
		return 0, err
	}
	uid, gid, err := f.h.lookupIDs(owner)
	if err != nil {
		return 0, err
	}
	file, err := os.OpenFile(f.h.path(p), os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, perm.Perm())
	switch {
	case errors.Is(err, syscall.ELOOP):
		// O_NOFOLLOW refuses a final symbolic link, which could point
		// anywhere the agent may write.
		return 0, fmt.Errorf("%s is a symbolic link: %w", p, system.ErrInvalid)
	case errors.Is(err, syscall.EISDIR):
		return 0, fmt.Errorf("%s isn't a regular file: %w", p, system.ErrInvalid)
	case err != nil:
		return 0, mapErr("append", p, err)
	}
	fi, err := file.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s isn't a regular file: %w", p, system.ErrInvalid)
	}
	if err != nil {
		file.Close()
		return 0, mapErr("append", p, err)
	}
	if fi.Size() == 0 {
		if err := chownIfNeeded(file, uid, gid); err != nil {
			file.Close()
			return 0, mapErr("append", p, err)
		}
	}
	n, copyErr := io.Copy(file, appendReader{ctx: ctx, r: r})
	syncErr := file.Sync()
	closeErr := file.Close()
	for _, err := range []error{copyErr, syncErr, closeErr} {
		if err != nil {
			return n, mapErr("append", p, err)
		}
	}
	return n, nil
}

// appendReader stops reading once its context ends.
type appendReader struct {
	ctx context.Context
	r   io.Reader
}

func (a appendReader) Read(p []byte) (int, error) {
	if err := a.ctx.Err(); err != nil {
		return 0, err
	}
	return a.r.Read(p)
}
