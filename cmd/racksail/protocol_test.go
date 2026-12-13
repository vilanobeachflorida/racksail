package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

var updateProtocol = flag.Bool("update", false, "record the agent protocol at its current version in testdata/agent-protocol.lock")

const protocolLock = "testdata/agent-protocol.lock"

// protocolSurface is what a panel relies on when it calls the agent: per
// path, the fields it may send, those it must send marked with !, and the
// fields it reads back.
type protocolSurface map[string][]string

// agentSurface reads the surface from the agent protocol's description.
func agentSurface(t *testing.T) protocolSurface {
	t.Helper()
	out, err := run(t, "openapi", "--agent")
	if err != nil {
		t.Fatal(err)
	}
	return surfaceOf(t, []byte(out))
}

func surfaceOf(t *testing.T, spec []byte) protocolSurface {
	t.Helper()
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	var walk func(s map[string]any, prefix string, seen []string, out *[]string)
	walk = func(s map[string]any, prefix string, seen []string, out *[]string) {
		if ref, ok := s["$ref"].(string); ok {
			name := ref[strings.LastIndexByte(ref, '/')+1:]
			if !slices.Contains(seen, name) {
				walk(doc.Components.Schemas[name], prefix, append(seen, name), out)
			}
			return
		}
		for _, k := range []string{"oneOf", "anyOf", "allOf"} {
			alts, _ := s[k].([]any)
			for _, alt := range alts {
				if m, ok := alt.(map[string]any); ok {
					walk(m, prefix, seen, out)
				}
			}
		}
		required, _ := s["required"].([]any)
		props, _ := s["properties"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(props)) {
			field := prefix + fieldEscaper.Replace(name)
			if slices.Contains(required, any(name)) {
				*out = append(*out, field+"!")
			} else {
				*out = append(*out, field)
			}
			if m, ok := props[name].(map[string]any); ok {
				walk(m, field+".", seen, out)
			}
		}
		if items, ok := s["items"].(map[string]any); ok {
			walk(items, strings.TrimSuffix(prefix, ".")+"[].", seen, out)
		}
		if values, ok := s["additionalProperties"].(map[string]any); ok {
			walk(values, strings.TrimSuffix(prefix, ".")+"{}.", seen, out)
		}
	}
	surface := protocolSurface{}
	for path, item := range doc.Paths {
		for method, raw := range item {
			var op struct {
				Parameters []struct {
					Name     string `json:"name"`
					Required bool   `json:"required"`
				} `json:"parameters"`
				RequestBody struct {
					Content map[string]struct {
						Schema map[string]any `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
				Responses map[string]struct {
					Content map[string]struct {
						Schema map[string]any `json:"schema"`
					} `json:"content"`
				} `json:"responses"`
			}
			if !slices.Contains([]string{"get", "put", "post", "delete", "patch"}, method) {
				continue
			}
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatal(err)
			}
			in, out := []string{}, []string{}
			for _, p := range op.Parameters {
				if p.Required {
					in = append(in, "?"+p.Name+"!")
				} else {
					in = append(in, "?"+p.Name)
				}
			}
			for _, c := range op.RequestBody.Content {
				walk(c.Schema, "", nil, &in)
			}
			for _, c := range op.Responses["200"].Content {
				walk(c.Schema, "", nil, &out)
			}
			key := strings.ToUpper(method) + " " + path
			surface[key+" in"] = compactFields(in)
			surface[key+" out"] = compactFields(out)
		}
	}
	return surface
}

// fieldEscaper keeps each field one word in the lock, as some, such as
// PHP-FPM's "accepted conn", have spaces.
var fieldEscaper = strings.NewReplacer("%", "%25", " ", "%20", "\t", "%09", "\n", "%0A")

func compactFields(fields []string) []string {
	slices.Sort(fields)
	return slices.Compact(fields)
}

func (s protocolSurface) String(version string) string {
	var b strings.Builder
	b.WriteString("# The agent protocol as a panel calls it, recorded at its version by\n")
	b.WriteString("# go test ./cmd/racksail -run TestAgentProtocolVersion -update\n")
	fmt.Fprintf(&b, "version %s\n", version)
	for _, key := range slices.Sorted(maps.Keys(s)) {
		b.WriteString(strings.TrimSpace(key + " " + strings.Join(s[key], " ")))
		b.WriteByte('\n')
	}
	return b.String()
}

func readProtocolLock(t *testing.T) (string, protocolSurface) {
	t.Helper()
	f, err := os.Open(protocolLock)
	if err != nil {
		t.Fatalf("%v (record the protocol with -update)", err)
	}
	defer f.Close()
	var version string
	surface := protocolSurface{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		switch {
		case len(f) == 0 || strings.HasPrefix(f[0], "#"):
		case f[0] == "version" && len(f) == 2:
			version = f[1]
		case len(f) >= 3:
			surface[f[0]+" "+f[1]+" "+f[2]] = f[3:]
		default:
			t.Fatalf("%s: %q", protocolLock, sc.Text())
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return version, surface
}

// protocolChanges sorts what changed between two surfaces into what an
// earlier panel can no longer do and what it may now do besides.
func protocolChanges(old, cur protocolSurface) (breaking, added []string) {
	// An operation that is gone or new is said once, by its input.
	op := func(key string) string { return strings.TrimSuffix(strings.TrimSuffix(key, " in"), " out") }
	for _, key := range slices.Sorted(maps.Keys(old)) {
		was, now := old[key], cur[key]
		if _, ok := cur[key]; !ok {
			if _, in := old[op(key)+" in"]; !in || strings.HasSuffix(key, " in") {
				breaking = append(breaking, op(key)+" is gone")
			}
			continue
		}
		input := strings.HasSuffix(key, " in")
		for _, f := range was {
			name := strings.TrimSuffix(f, "!")
			switch {
			case !slices.Contains(now, name) && !slices.Contains(now, name+"!"):
				// The agent refuses fields it doesn't know.
				breaking = append(breaking, key+": "+name+" is gone")
			case input && !strings.HasSuffix(f, "!") && slices.Contains(now, name+"!"):
				breaking = append(breaking, key+": "+name+" must be sent now")
			case input && strings.HasSuffix(f, "!") && slices.Contains(now, name):
				added = append(added, key+": "+name+" may be left out now")
			}
		}
		for _, f := range now {
			name := strings.TrimSuffix(f, "!")
			if slices.Contains(was, name) || slices.Contains(was, name+"!") {
				continue
			}
			if input && strings.HasSuffix(f, "!") {
				breaking = append(breaking, key+": "+name+" is new and must be sent")
			} else {
				added = append(added, key+": "+name+" is new")
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(cur)) {
		if _, ok := old[key]; !ok {
			if _, in := cur[op(key)+" in"]; !in || strings.HasSuffix(key, " in") {
				added = append(added, op(key)+" is new")
			}
		}
	}
	return breaking, added
}

func semver(t *testing.T, v string) [3]int {
	t.Helper()
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		t.Fatalf("version %q isn't major.minor.patch", v)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			t.Fatalf("version %q isn't major.minor.patch", v)
		}
		out[i] = n
	}
	return out
}

// A panel part way through an upgrade, or on another server of a cluster,
// tells from the agent's protocol version why a call was refused, so the
// version follows what the protocol takes and gives: its major version
// when an earlier panel can no longer call an operation as it did, such as
// one that is gone, a field that is gone or one it must now send, and its
// minor version when operations or fields are added. The lock records the
// protocol at its version; what can't be read from the description, such
// as stricter checks, is left to whoever changes them.
func TestAgentProtocolVersionFollowsItsOperations(t *testing.T) {
	cur := agentSurface(t)
	version, old := readProtocolLock(t)
	breaking, added := protocolChanges(old, cur)
	was, now := semver(t, version), semver(t, agent.ProtocolVersion)
	switch {
	case now[0] < was[0] || now[0] == was[0] && (now[1] < was[1] || now[1] == was[1] && now[2] < was[2]):
		t.Fatalf("the protocol's version went back from %s to %s", version, agent.ProtocolVersion)
	case len(breaking) > 0 && now[0] == was[0]:
		t.Fatalf("an earlier panel can no longer call the agent as it did, so raise the major version of ProtocolVersion, %s:\n%s",
			agent.ProtocolVersion, strings.Join(breaking, "\n"))
	case len(added) > 0 && now[0] == was[0] && now[1] == was[1]:
		t.Fatalf("the protocol has more than at %s, so raise the minor version of ProtocolVersion, %s:\n%s",
			version, agent.ProtocolVersion, strings.Join(added, "\n"))
	}
	want := cur.String(agent.ProtocolVersion)
	if got, err := os.ReadFile(protocolLock); err == nil && string(got) == want {
		return
	}
	if *updateProtocol {
		if err := os.MkdirAll(filepath.Dir(protocolLock), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(protocolLock, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Errorf("%s records the protocol at %s; record it at %s with -update", protocolLock, version, agent.ProtocolVersion)
}

// The comparison itself: each kind of change asks for the version it
// should.
func TestProtocolChanges(t *testing.T) {
	old := protocolSurface{
		"POST /v1/ops/A in":  {"mode!", "owner", "path!"},
		"POST /v1/ops/A out": {"changed"},
		"POST /v1/ops/B in":  {},
		"POST /v1/ops/B out": {},
	}
	for name, c := range map[string]struct {
		cur             protocolSurface
		breaking, added int
	}{
		"nothing changed": {old, 0, 0},
		"an operation is gone": {protocolSurface{
			"POST /v1/ops/A in": {"mode!", "owner", "path!"}, "POST /v1/ops/A out": {"changed"},
		}, 1, 0},
		"an operation is new": {protocolSurface{
			"POST /v1/ops/A in": {"mode!", "owner", "path!"}, "POST /v1/ops/A out": {"changed"},
			"POST /v1/ops/B in": {}, "POST /v1/ops/B out": {}, "POST /v1/ops/C in": {"x"}, "POST /v1/ops/C out": {},
		}, 0, 1},
		"a field must be sent now": {protocolSurface{
			"POST /v1/ops/A in": {"mode!", "owner!", "path!"}, "POST /v1/ops/A out": {"changed"},
			"POST /v1/ops/B in": {}, "POST /v1/ops/B out": {},
		}, 1, 0},
		"a field that must be sent is new": {protocolSurface{
			"POST /v1/ops/A in": {"mode!", "owner", "path!", "user!"}, "POST /v1/ops/A out": {"changed"},
			"POST /v1/ops/B in": {}, "POST /v1/ops/B out": {},
		}, 1, 0},
		"an optional field is new, and one may be left out": {protocolSurface{
			"POST /v1/ops/A in": {"mode", "owner", "path!", "user"}, "POST /v1/ops/A out": {"changed", "effects"},
			"POST /v1/ops/B in": {}, "POST /v1/ops/B out": {},
		}, 0, 3},
		"a field is gone": {protocolSurface{
			"POST /v1/ops/A in": {"mode!", "path!"}, "POST /v1/ops/A out": {},
			"POST /v1/ops/B in": {}, "POST /v1/ops/B out": {},
		}, 2, 0},
	} {
		breaking, added := protocolChanges(old, c.cur)
		if len(breaking) != c.breaking || len(added) != c.added {
			t.Errorf("%s: breaking %q, added %q", name, breaking, added)
		}
	}
}
