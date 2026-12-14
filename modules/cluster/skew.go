package cluster

import (
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

// Skew values: how a server's release stands to the panel's.
const (
	SkewSame        = "same"
	SkewBehind      = "behind"
	SkewAhead       = "ahead"
	SkewUnsupported = "unsupported"
)

// The version-skew policy. The panel is upgraded first and then the servers
// one at a time, so for the length of a rolling upgrade a server may run the
// minor release before the panel's. Within a major version the agent
// protocol only adds operations and optional fields, which cmd/racksail's
// tests hold it to, and where a server's agent of an earlier minor version
// lacks an operation the panel calls, the panel falls back to what that
// agent has, as uploads do. A server whose agent speaks another major
// version of the protocol, whatever its release, which could refuse or read
// differently what the panel asks, and servers further behind, of another
// major release, or newer than the panel are unsupported: placement passes
// them over, the panel makes no calls to them but the upgrade, and asks for
// them to be upgraded.

// version is a release's major, minor and patch numbers.
type version struct {
	major, minor, patch int
	ok                  bool
}

// parseVersion reads v1.2.3, 1.2.3 or v1.2.3-rc.1; anything else, such as
// a development build's "dev", isn't a release.
func parseVersion(s string) version {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return version{}
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return version{}
		}
		n[i] = v
	}
	return version{major: n[0], minor: n[1], patch: n[2], ok: true}
}

// SkewOf says how a server's release stands to the panel's, and why when the
// two can't work together. protocol is the version of the agent protocol
// the server's agent speaks, when it said; one of another major version
// than the panel's can't work with it, whatever the releases are.
func SkewOf(panel, server, protocol string) (skew, reason string) {
	return skewOf(panel, agent.ProtocolVersion, server, protocol)
}

func skewOf(panel, panelProtocol, server, protocol string) (skew, reason string) {
	if server == "" {
		return "", ""
	}
	if p, s := parseVersion(panelProtocol), parseVersion(protocol); p.ok && s.ok && p.major != s.major {
		return SkewUnsupported, "its agent speaks version " + protocol + " of the agent protocol, a major version apart from the panel's " + panelProtocol
	}
	p, s := parseVersion(panel), parseVersion(server)
	if !p.ok || !s.ok {
		// Development builds work only with themselves.
		if strings.TrimPrefix(panel, "v") == strings.TrimPrefix(server, "v") {
			return SkewSame, ""
		}
		return SkewUnsupported, "a development build works only with the same build"
	}
	switch {
	case p.major != s.major:
		return SkewUnsupported, "it is another major release"
	case s.minor == p.minor:
		return SkewSame, ""
	case s.minor == p.minor-1:
		return SkewBehind, ""
	case s.minor > p.minor:
		return SkewAhead, "it is newer than the panel; upgrade the panel first"
	}
	return SkewUnsupported, "it is more than one minor release behind"
}

// Placeable reports whether placement may put new resources on a server of
// this skew: the same release or one behind.
func Placeable(skew string) bool {
	return skew == "" || skew == SkewSame || skew == SkewBehind
}
