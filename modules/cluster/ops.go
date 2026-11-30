package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The cluster's own agent operations. Everything else it does goes through
// the agent's built-in operations, on whichever server's agent it is.

// PlaceCopyInput puts back what a standby's or a move's copy holds.
type PlaceCopyInput struct {
	// From is inside a copy this server received from another one.
	From string `json:"from" doc:"A file or directory inside a copy this server received for a standby pair or a move, under the cluster's directory"`
	To   string `json:"to" doc:"Where it goes on this server; made when missing"`
}

// Validate implements agent.Input.
func (in PlaceCopyInput) Validate() error {
	if !path.IsAbs(in.From) || path.Clean(in.From) != in.From || !strings.HasPrefix(in.From, DataDir+"/standby/") && !strings.HasPrefix(in.From, DataDir+"/moves/") {
		return fmt.Errorf("what is placed comes from a copy under %s/standby or %s/moves", DataDir, DataDir)
	}
	if err := agent.CheckRead(in.From); err != nil {
		return err
	}
	if !path.IsAbs(in.To) || path.Clean(in.To) != in.To || in.To == "/" || strings.HasPrefix(in.To, DataDir+"/") || in.To == DataDir {
		return fmt.Errorf("%q must be an absolute, clean path outside the cluster's own directory", in.To)
	}
	return agent.CheckWrite(in.To)
}

// PlaceCopyResult is what placing a copy did.
type PlaceCopyResult struct {
	agent.Result
	Files   int64 `json:"files" doc:"Files placed"`
	Bytes   int64 `json:"bytes" doc:"Bytes placed"`
	Skipped int64 `json:"skipped,omitempty" doc:"Links that would have pointed outside where they were placed, which were left out"`
}

// PlaceCopy copies what a copy holds into place on the server that
// received it, as a failover does with the last copy of the primary's
// files and a cutover with the last copy of a moving account's.
var PlaceCopy = agent.Register(agent.Def[PlaceCopyInput, PlaceCopyResult]{
	Name:    "cluster.PlaceCopy",
	Summary: "Put a copy's files in place",
	Description: "Copies a file or directory out of a copy this server received from another server, for a standby pair or a move, into where it belongs here, replacing what is there, " +
		"with the modes and owners the files had. Symbolic links are copied as links, never followed, and those that would point outside are left out.",
	Effects: func(in PlaceCopyInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "restore", Target: in.To, Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PlaceCopyInput) (PlaceCopyResult, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "restore", Target: in.To, Destructive: true}
		src, err := agent.Beneath(env, in.From, true)
		if err != nil {
			return PlaceCopyResult{}, err
		}
		info, err := src.Stat(ctx, in.From)
		if err != nil {
			return PlaceCopyResult{}, err
		}
		if env.Check {
			return PlaceCopyResult{Result: agent.Changed(effect)}, nil
		}
		dst, err := agent.Beneath(env, in.To, false)
		if err != nil {
			return PlaceCopyResult{}, err
		}
		var res PlaceCopyResult
		owner := system.Owner{User: info.Owner, Group: info.Group}
		if err := ensureDirs(ctx, dst, path.Dir(in.To)); err != nil {
			return PlaceCopyResult{}, err
		}
		if !info.IsDir() {
			if info.IsSymlink() || !info.Mode.IsRegular() {
				return PlaceCopyResult{}, fmt.Errorf("%s isn't a file or a directory: %w", in.From, system.ErrInvalid)
			}
			r, err := src.Open(ctx, in.From)
			if err != nil {
				return PlaceCopyResult{}, err
			}
			defer r.Close()
			c := &counter{r: r}
			if err := dst.WriteFrom(ctx, in.To, c, info.Perm(), owner); err != nil {
				return PlaceCopyResult{}, err
			}
			res.Files, res.Bytes = 1, c.n
			effect.DiskBytes = c.n
			res.Result = agent.Changed(effect)
			return res, nil
		}
		if err := dst.Mkdir(ctx, in.To, info.Perm(), owner); err != nil && !errors.Is(err, system.ErrExists) {
			return PlaceCopyResult{}, err
		}
		from, err := src.OpenTree(ctx, in.From)
		if err != nil {
			return PlaceCopyResult{}, err
		}
		defer from.Close()
		to, err := dst.OpenTree(ctx, in.To)
		if err != nil {
			return PlaceCopyResult{}, err
		}
		defer to.Close()
		if err := placeTree(ctx, from, to, ".", &res); err != nil {
			return res, err
		}
		effect.DiskBytes = res.Bytes
		res.Result = agent.Changed(effect)
		return res, nil
	},
})

// ReachInput names the addresses of another server whose websites this
// one tries to reach.
type ReachInput struct {
	Addresses []netip.Addr `json:"addresses" minItems:"1" maxItems:"8" doc:"The other server's addresses, those visitors reach it at"`
}

// Validate implements agent.Input.
func (in ReachInput) Validate() error {
	if len(in.Addresses) == 0 || len(in.Addresses) > maxReach {
		return fmt.Errorf("give from 1 to %d addresses", maxReach)
	}
	for _, a := range in.Addresses {
		if !a.IsValid() || a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() {
			return fmt.Errorf("%s isn't another server's address", a)
		}
	}
	return nil
}

// ReachResult says whether the websites answered.
type ReachResult struct {
	// Reached is the first address and port that took the connection, in
	// the order asked; empty when none did.
	Reached string `json:"reached,omitempty" doc:"The first address and port that took the connection, in the order given; empty when none did"`
}

const (
	// maxReach is how many addresses one call tries.
	maxReach = 8
	// reachTimeout is how long each connection may take.
	reachTimeout = 5 * time.Second
)

// reachPorts are the websites' ports a call tries on each address.
var reachPorts = []string{"443", "80"}

// Reach has the standby of a pair try the websites of its primary when the
// panel doesn't reach the primary: one that still takes their connections
// serves its visitors, so the pair doesn't fail over on its own.
var Reach = agent.Register(agent.Def[ReachInput, ReachResult]{
	Name:     "cluster.Reach",
	Summary:  "Try to reach another server's websites",
	ReadOnly: true,
	Description: "Connects to ports 443 and 80 of each address given, all at once, and says the first, in the order given, that took the connection within five seconds. " +
		"Nothing is sent: the standby of a pair asks it of its primary when the panel doesn't reach the primary.",
	Run: func(ctx context.Context, env *agent.Env, in ReachInput) (ReachResult, error) {
		var targets []string
		for _, a := range in.Addresses {
			for _, port := range reachPorts {
				targets = append(targets, net.JoinHostPort(a.Unmap().String(), port))
			}
		}
		took := make([]bool, len(targets))
		done := make(chan struct{}, len(targets))
		for i, target := range targets {
			go func() {
				defer func() { done <- struct{}{} }()
				res, err := env.System.Probe.Dial(ctx, system.DialRequest{Address: target, Timeout: reachTimeout})
				took[i] = err == nil && res.Connected
			}()
		}
		for range targets {
			<-done
		}
		for i, target := range targets {
			if took[i] {
				return ReachResult{Reached: target}, nil
			}
		}
		return ReachResult{}, nil
	},
})

// ensureDirs makes dir and what is missing above it, owned by root.
func ensureDirs(ctx context.Context, files system.Files, dir string) error {
	if info, err := files.Stat(ctx, dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s isn't a directory: %w", dir, system.ErrExists)
		}
		return nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if parent := path.Dir(dir); parent != dir {
		if err := ensureDirs(ctx, files, parent); err != nil {
			return err
		}
	}
	if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// placeTree copies the directory name of from into to, replacing what is
// there.
func placeTree(ctx context.Context, from, to system.Tree, name string, res *PlaceCopyResult) error {
	entries, err := from.ReadDir(name)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		child := path.Join(name, path.Base(e.Path))
		owner := system.Owner{User: e.Owner, Group: e.Group}
		existing, statErr := to.Lstat(child)
		switch {
		case e.IsDir():
			if statErr == nil && !existing.IsDir() {
				if err := to.Remove(child); err != nil {
					return err
				}
			}
			if err := to.Mkdir(child, e.Perm(), owner); err != nil && !errors.Is(err, system.ErrExists) {
				return err
			}
			if err := placeTree(ctx, from, to, child, res); err != nil {
				return err
			}
		case e.IsSymlink():
			if !system.LinkStaysInside(child, e.Target) {
				res.Skipped++
				continue
			}
			if statErr == nil {
				if err := to.Remove(child); err != nil {
					return err
				}
			}
			if err := to.Symlink(e.Target, child, owner); err != nil {
				return err
			}
			res.Files++
		case e.Mode.IsRegular():
			if statErr == nil && existing.IsDir() {
				// A directory where the copy has a file stays; the copy's
				// file can't replace a tree that may hold newer work.
				continue
			}
			r, err := from.Open(child)
			if err != nil {
				return err
			}
			n, err := to.Create(child, r, e.Perm(), owner)
			r.Close()
			if err != nil {
				return err
			}
			res.Files++
			res.Bytes += n
		}
	}
	return nil
}

var _ io.Reader = (*counter)(nil)
