//go:build !linux

package installer

import "context"

// watchDir has nothing to watch with outside Linux, where the console and
// the panel look for each other's files on a timer instead.
func watchDir(context.Context, string) (<-chan struct{}, error) { return nil, nil }
