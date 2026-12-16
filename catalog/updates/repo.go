package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// repo is the checkout the command runs in.
type repo struct{ dir string }

// git runs git in the checkout and returns what it prints.
func (r repo) git(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, shorten(stderr.String(), 300))
	}
	return string(out), nil
}

// lines runs git and returns the lines it prints.
func (r repo) lines(ctx context.Context, args ...string) ([]string, error) {
	out, err := r.git(ctx, args...)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(c rune) bool { return c == '\n' }), nil
}

// export writes the files a folder has at a revision into dir.
func (r repo) export(ctx context.Context, revision, folder, dir string) error {
	names, err := r.lines(ctx, "ls-tree", "-r", "--name-only", revision, "--", folder+"/")
	if err != nil {
		return err
	}
	for _, name := range names {
		data, err := r.git(ctx, "show", revision+":"+name)
		if err != nil {
			return err
		}
		to := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(name, folder+"/")))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(to, []byte(data), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// recipePath is where an item's recipe is in the repository.
func recipePath(item string) string { return path.Join("catalog", item, recipeFile) }
