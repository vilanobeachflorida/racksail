package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

// Node.js publishes every release in one list, signed release by release
// through its checksums, so a Node line moves to new patch releases as
// they come out rather than only with Racksail's own pins. A release waits
// a few days before sites move to it, unless it fixes security problems.

// nodeIndexURL lists every Node.js release.
const nodeIndexURL = "https://nodejs.org/dist/index.json"

// maxNodeIndex bounds the list; it is about 300 KiB.
const maxNodeIndex = 8 << 20

// nodeCheckEvery is how often a Node line looks for new patch releases,
// and nodeRetryEvery how soon it tries again when nodejs.org didn't answer.
const (
	nodeCheckEvery = 24 * time.Hour
	nodeRetryEvery = time.Hour
)

// patchCooldown is how long a patch release waits before sites move to it,
// unless it fixes security problems.
const patchCooldown = 72 * time.Hour

// NodeReleasesInput names a Node.js line.
type NodeReleasesInput struct {
	Line string `json:"line" doc:"The release line, such as 24" example:"24"`
}

// Validate allows the lines Racksail offers.
func (in NodeReleasesInput) Validate() error {
	info, _ := runtimeInfo(RuntimeNode)
	if _, ok := info.line(in.Line); !ok {
		return fmt.Errorf("%q isn't a Node.js line Racksail offers", in.Line)
	}
	return nil
}

// NodeRelease is one release of a Node.js line.
type NodeRelease struct {
	Version  string `json:"version" doc:"The patch release" example:"24.22.1"`
	Date     string `json:"date" doc:"When it came out" example:"2026-10-14"`
	Security bool   `json:"security,omitempty" doc:"Whether it fixes security problems"`
}

// NodeReleaseList is what nodejs.org lists for a line.
type NodeReleaseList struct {
	Releases []NodeRelease `json:"releases" doc:"The line's releases, newest first, ten at most"`
	// Error says why the list couldn't be read. A check that fails is
	// tried again later rather than failing the runtime.
	Error string `json:"error,omitempty" doc:"Why nodejs.org's list couldn't be read"`
}

// NodeReleases reads nodejs.org's list of releases for one line.
var NodeReleases = agent.Register(agent.Def[NodeReleasesInput, NodeReleaseList]{
	Name:    "web.NodeReleases",
	Summary: "List a Node.js line's releases",
	Description: "Reads the list of releases nodejs.org publishes and returns those of one line, newest first, with when each came out " +
		"and whether it fixes security problems. It changes nothing; the releases are checked against their signed checksums when installed.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in NodeReleasesInput) (NodeReleaseList, error) {
		body, err := env.System.Packages.Fetch(ctx, nodeIndexURL)
		if err != nil {
			return NodeReleaseList{Releases: []NodeRelease{}, Error: err.Error()}, nil
		}
		defer body.Close()
		data, err := io.ReadAll(io.LimitReader(body, maxNodeIndex+1))
		switch {
		case err != nil:
			return NodeReleaseList{Releases: []NodeRelease{}, Error: err.Error()}, nil
		case len(data) > maxNodeIndex:
			return NodeReleaseList{Releases: []NodeRelease{}, Error: "nodejs.org's list of releases is larger than expected"}, nil
		}
		releases, err := parseNodeIndex(data, in.Line)
		if err != nil {
			return NodeReleaseList{Releases: []NodeRelease{}, Error: err.Error()}, nil
		}
		return NodeReleaseList{Releases: releases}, nil
	},
})

// parseNodeIndex reads nodejs.org's index.json and returns a line's
// releases, newest first, ten at most.
func parseNodeIndex(data []byte, line string) ([]NodeRelease, error) {
	var index []struct {
		Version  string `json:"version"`
		Date     string `json:"date"`
		Security bool   `json:"security"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("nodejs.org's list of releases can't be read: %w", err)
	}
	out := []NodeRelease{}
	for _, r := range index {
		v := strings.TrimPrefix(r.Version, "v")
		if !strings.HasPrefix(v, line+".") || !patchPattern(v) {
			continue
		}
		if _, err := time.Parse(time.DateOnly, r.Date); err != nil {
			continue
		}
		out = append(out, NodeRelease{Version: v, Date: r.Date, Security: r.Security})
	}
	// The list is newest first already, but its order isn't promised.
	sortReleases(out)
	if len(out) > 10 {
		out = out[:10]
	}
	return out, nil
}

// patchPattern reports whether v is major.minor.patch in digits.
func patchPattern(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if _, err := strconv.Atoi(p); err != nil || p == "" || len(p) > 6 {
			return false
		}
	}
	return true
}

// comparePatch orders patch releases by their numbers: negative when a
// comes before b. Anything that isn't a patch release comes first.
func comparePatch(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	if !patchPattern(a) || !patchPattern(b) {
		switch {
		case patchPattern(a):
			return 1
		case patchPattern(b):
			return -1
		}
		return strings.Compare(a, b)
	}
	for i := range 3 {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x - y
		}
	}
	return 0
}

func sortReleases(rs []NodeRelease) {
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0 && comparePatch(rs[j].Version, rs[j-1].Version) > 0; j-- {
			rs[j], rs[j-1] = rs[j-1], rs[j]
		}
	}
}

// eligiblePatch is the newest release sites may move to now: one that
// fixes security problems, or has been out for the cooldown.
func eligiblePatch(releases []NodeRelease, now time.Time) string {
	best := ""
	for _, r := range releases {
		day, err := time.Parse(time.DateOnly, r.Date)
		if err != nil || !r.Security && now.Sub(day) < patchCooldown {
			continue
		}
		if best == "" || comparePatch(r.Version, best) > 0 {
			best = r.Version
		}
	}
	return best
}

// nodeCheckDue reports whether a Node line should look for new releases.
func nodeCheckDue(st RuntimeStatusFull, now time.Time) bool {
	if st.CheckedAt == nil {
		return true
	}
	every := nodeCheckEvery
	if st.CheckError != "" {
		every = nodeRetryEvery
	}
	return now.Sub(*st.CheckedAt) >= every
}
