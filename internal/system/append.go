package system

import (
	"context"
	"io"
	"io/fs"
)

// Appender is implemented by Files that add to the end of a file, as a
// download that picks up where it stopped does. AppendFrom creates the
// file with perm and owner when it doesn't exist, and returns how many
// bytes it added, which it keeps even when reading r fails part way.
type Appender interface {
	AppendFrom(ctx context.Context, path string, r io.Reader, perm fs.FileMode, owner Owner) (int64, error)
}
