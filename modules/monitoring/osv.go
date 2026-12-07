package monitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Known vulnerabilities come from osv.dev, which gathers the advisories of
// the ecosystems runtimes are published in. Each runtime sites use is
// asked about by the package and ecosystem osv.dev knows it by, at the
// version installed: Debian's own packages in Debian:13, PHP, Node.js and
// Python in Bitnami's database, which tracks the interpreters themselves,
// and the tools in the registries they are published to.

// defaultOSV is osv.dev's API.
const defaultOSV = "https://api.osv.dev"

// Limits of asking osv.dev.
const (
	maxOSVAnswer  = 32 << 20
	maxOSVDetails = 200
	osvTimeout    = 30 * time.Second
	runtimeKind   = "web.runtime"
)

// osvPackage is how osv.dev knows a runtime: its package's name and its
// ecosystem.
type osvPackage struct {
	Name      string
	Ecosystem string
	// Debian says the version is a Debian package's, asked as it is; the
	// others are asked by their upstream version.
	Debian bool
}

// osvPackages are how osv.dev knows each runtime. Runtimes from Debian are
// asked by their source package.
var osvPackages = map[string]osvPackage{
	"php":      {Name: "php", Ecosystem: "Bitnami"},
	"node":     {Name: "node", Ecosystem: "Bitnami"},
	"python":   {Name: "python", Ecosystem: "Bitnami"},
	"ruby":     {Name: "ruby3.3", Ecosystem: "Debian:13", Debian: true},
	"deno":     {Name: "deno", Ecosystem: "crates.io"},
	"apache":   {Name: "apache2", Ecosystem: "Debian:13", Debian: true},
	"uv":       {Name: "uv", Ecosystem: "PyPI"},
	"composer": {Name: "composer/composer", Ecosystem: "Packagist"},
	"wp-cli":   {Name: "wp-cli/wp-cli", Ecosystem: "Packagist"},
	"git":      {Name: "git", Ecosystem: "Debian:13", Debian: true},
	"hugo":     {Name: "hugo", Ecosystem: "Debian:13", Debian: true},
	"podman":   {Name: "libpod", Ecosystem: "Debian:13", Debian: true},
}

// RuntimeInfo is a runtime sites use, as osv.dev is asked about it.
type RuntimeInfo struct {
	Ref       string `json:"ref" doc:"The runtime, by its name and line, such as php/8.4"`
	Name      string `json:"name" doc:"The runtime's name" example:"php"`
	Version   string `json:"version,omitempty" doc:"The version installed"`
	Package   string `json:"package,omitempty" doc:"The package osv.dev knows it by"`
	Ecosystem string `json:"ecosystem,omitempty" doc:"Where osv.dev knows the package from"`
	// Reason says why it isn't asked about.
	Reason string `json:"reason,omitempty" doc:"Why osv.dev isn't asked about it, when it isn't"`
}

// runtimeSpec and runtimeStatus are the parts of web.runtime the module
// reads.
type runtimeSpec struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Build   string `json:"build"`
	Ref     string `json:"ref"`
}

type runtimeStatus struct {
	Patch     string   `json:"patch"`
	Packages  []string `json:"packages"`
	Installed bool     `json:"installed"`
}

// runtimeInventory lists the runtimes installed for sites, with the
// versions installed: archives by their patch release, Debian packages by
// what dpkg says.
func (m *Module) runtimeInventory(ctx context.Context) ([]RuntimeInfo, error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	if svc.Kinds != nil {
		if _, ok := svc.Kinds.Get(runtimeKind); !ok {
			return []RuntimeInfo{}, nil
		}
	}
	var runtimes []*store.Resource
	q := store.Query{Kind: runtimeKind, Limit: store.MaxLimit}
	for {
		page, err := svc.Store.List(ctx, q)
		if err != nil {
			return nil, err
		}
		runtimes = append(runtimes, page.Items...)
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	out := []RuntimeInfo{}
	var debs []string
	type pending struct {
		i    int
		pkgs []string
	}
	var lookups []pending
	for _, r := range runtimes {
		if r.Deleted() {
			continue
		}
		var spec runtimeSpec
		var st runtimeStatus
		if json.Unmarshal(r.Spec, &spec) != nil {
			continue
		}
		_ = json.Unmarshal(r.Status, &st)
		info := RuntimeInfo{Ref: spec.Ref, Name: spec.Name, Version: st.Patch}
		if info.Ref == "" {
			info.Ref = spec.Name + "/" + spec.Version
		}
		pkg, known := osvPackages[spec.Name]
		switch {
		case spec.Build != "":
			info.Reason = "custom builds aren't known to osv.dev"
		case !known:
			info.Reason = "osv.dev doesn't track it"
		case !st.Installed:
			info.Reason = "it isn't installed yet"
		default:
			info.Package, info.Ecosystem = pkg.Name, pkg.Ecosystem
		}
		if info.Reason == "" && (pkg.Debian || info.Version == "") && len(st.Packages) > 0 {
			lookups = append(lookups, pending{i: len(out), pkgs: st.Packages})
			debs = append(debs, st.Packages...)
		}
		out = append(out, info)
	}
	if len(debs) > 0 && svc.Agent != nil {
		slices.Sort(debs)
		debs = slices.Compact(debs)
		q, err := agent.QueryPackages.Call(ctx, svc.Agent, agent.QueryPackagesInput{Names: debs, InstalledOnly: true}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		versions := map[string]string{}
		for _, p := range q.Installed {
			versions[p.Name] = p.Version
		}
		for _, l := range lookups {
			info := &out[l.i]
			for _, p := range l.pkgs {
				if v := versions[p]; v != "" {
					if osvPackages[info.Name].Debian {
						info.Version = v
					} else {
						info.Version = upstreamVersion(v)
					}
					break
				}
			}
		}
	}
	for i := range out {
		if out[i].Reason == "" && out[i].Version == "" {
			out[i].Reason = "the version installed isn't known"
		}
	}
	slices.SortFunc(out, func(a, b RuntimeInfo) int { return strings.Compare(a.Ref, b.Ref) })
	return out, nil
}

// upstreamVersion is the upstream part of a Debian version: no epoch and
// no Debian revision, such as 8.4.13 of 8.4.13-1+0~20251001.31+debian13~1.
func upstreamVersion(v string) string {
	if _, rest, ok := strings.Cut(v, ":"); ok {
		v = rest
	}
	if i := strings.Index(v, "-"); i > 0 {
		v = v[:i]
	}
	if i := strings.IndexAny(v, "+~"); i > 0 {
		v = v[:i]
	}
	return v
}

// osvQuery and the types after it are osv.dev's API's.
type osvQuery struct {
	Package struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	} `json:"package"`
	Version string `json:"version"`
}

type osvBatchAnswer struct {
	Results []struct {
		Vulns []struct {
			ID string `json:"id"`
		} `json:"vulns"`
	} `json:"results"`
}

type osvVuln struct {
	ID       string   `json:"id"`
	Summary  string   `json:"summary"`
	Details  string   `json:"details"`
	Aliases  []string `json:"aliases"`
	Severity []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	Affected []struct {
		Package struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
		} `json:"package"`
		Ranges []struct {
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
		DatabaseSpecific struct {
			Severity string `json:"severity"`
		} `json:"database_specific"`
	} `json:"affected"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
}

// httpClient is the client the module reaches the world with.
func (m *Module) httpClient() *http.Client {
	if m.client != nil {
		return m.client
	}
	return &http.Client{Timeout: osvTimeout}
}

// queryOSV asks osv.dev about every runtime it can be asked about.
func (m *Module) queryOSV(ctx context.Context, inv []RuntimeInfo) ([]Vulnerability, error) {
	var asked []RuntimeInfo
	var queries []osvQuery
	for _, r := range inv {
		if r.Reason != "" || r.Package == "" {
			continue
		}
		var q osvQuery
		q.Package.Name, q.Package.Ecosystem, q.Version = r.Package, r.Ecosystem, r.Version
		queries = append(queries, q)
		asked = append(asked, r)
	}
	out := []Vulnerability{}
	if len(queries) == 0 {
		return out, nil
	}
	body, err := json.Marshal(map[string]any{"queries": queries})
	if err != nil {
		return nil, err
	}
	var batch osvBatchAnswer
	if err := m.osvCall(ctx, http.MethodPost, "/v1/querybatch", body, &batch); err != nil {
		return nil, err
	}
	if len(batch.Results) != len(queries) {
		return nil, fmt.Errorf("osv.dev answered %d results for %d questions", len(batch.Results), len(queries))
	}
	details := map[string]*osvVuln{}
	for i, res := range batch.Results {
		r := asked[i]
		for _, v := range res.Vulns {
			d, ok := details[v.ID]
			if !ok && len(details) < maxOSVDetails {
				var vuln osvVuln
				if err := m.osvCall(ctx, http.MethodGet, "/v1/vulns/"+url.PathEscape(v.ID), nil, &vuln); err != nil {
					return nil, err
				}
				d = &vuln
				details[v.ID] = d
			}
			out = append(out, vulnerabilityOf(r, v.ID, d))
		}
	}
	return out, nil
}

// vulnerabilityOf describes a vulnerability of a runtime from what
// osv.dev says of it.
func vulnerabilityOf(r RuntimeInfo, id string, d *osvVuln) Vulnerability {
	v := Vulnerability{ID: id, Runtime: r.Ref, Package: r.Package, Ecosystem: r.Ecosystem, Version: r.Version}
	if d == nil {
		return v
	}
	v.Summary = d.Summary
	if v.Summary == "" {
		v.Summary, _, _ = strings.Cut(strings.TrimSpace(d.Details), "\n")
	}
	if len(v.Summary) > 300 {
		v.Summary = v.Summary[:297] + "..."
	}
	v.Aliases = d.Aliases
	v.Severity = d.DatabaseSpecific.Severity
	var fixed []string
	for _, a := range d.Affected {
		if a.Package.Name != r.Package || a.Package.Ecosystem != r.Ecosystem {
			continue
		}
		if v.Severity == "" {
			v.Severity = a.DatabaseSpecific.Severity
		}
		for _, rg := range a.Ranges {
			for _, e := range rg.Events {
				if f, ok := e["fixed"]; ok && f != "" {
					fixed = append(fixed, f)
				}
			}
		}
	}
	if v.Severity == "" && len(d.Severity) > 0 {
		v.Severity = d.Severity[0].Score
	}
	slices.SortFunc(fixed, compareVersions)
	for _, f := range fixed {
		if compareVersions(f, r.Version) > 0 {
			v.Fixed = f
			break
		}
	}
	return v
}

// compareVersions orders versions by their numbers, part by part, which is
// enough to find the first fixed release after the one installed.
func compareVersions(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(a, b)
}

func versionParts(v string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r < '0' || r > '9' }) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

// osvCall makes one request to osv.dev.
func (m *Module) osvCall(ctx context.Context, method, path string, body []byte, into any) error {
	ctx, cancel := context.WithTimeout(ctx, osvTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(m.osvURL, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", checkUserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("osv.dev answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOSVAnswer+1))
	if err != nil {
		return err
	}
	if len(data) > maxOSVAnswer {
		return errors.New("osv.dev's answer is too large")
	}
	return json.Unmarshal(data, into)
}
