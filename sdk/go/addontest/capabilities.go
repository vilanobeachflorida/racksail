package addontest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// DNS calls the dns capability of the add-on as the panel's DNS module and
// dynamic DNS do, and checks what goes out and comes back as the panel
// does: zones are zones' names, once each, and every record is valid and
// in the zone asked about, with no owner.
type DNS struct {
	p        *Panel
	settings any
}

// DNS returns the add-on's dns capability, connected with settings.
func (p *Panel) DNS(settings any) *DNS { return &DNS{p: p, settings: settings} }

var (
	dnsLabel = regexp.MustCompile(`^(\*|_?[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?|_[a-z0-9-]+)$`)
	// DNSTypes are the record types the panel keeps.
	DNSTypes = []string{"A", "AAAA", "CNAME", "ALIAS", "MX", "TXT", "SRV", "CAA", "NS", "PTR", "TLSA", "HTTPS", "SVCB", "DS"}
)

// validName reports whether name is fully qualified, in lowercase, without
// the final dot.
func validName(name string) bool {
	if name == "" || len(name) > 253 || strings.HasSuffix(name, ".") || name != strings.ToLower(name) || !strings.Contains(name, ".") {
		return false
	}
	for i, l := range strings.Split(name, ".") {
		if !dnsLabel.MatchString(l) || (l == "*" && i != 0) {
			return false
		}
	}
	return true
}

func validZone(zone string) bool { return validName(zone) && !strings.HasPrefix(zone, "*.") }

// validValue reports whether a record's value is one the panel holds: not
// blank, on one line, with no NUL.
func validValue(value string) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsAny(value, "\x00\r\n")
}

func inZone(name, zone string) bool { return name == zone || strings.HasSuffix(name, "."+zone) }

// Zones lists the zones the provider's account holds.
func (d *DNS) Zones() ([]string, error) {
	var out struct {
		Zones []string `json:"zones"`
	}
	if err := d.p.Provide(addon.CapabilityDNS, "zones", d.settings, struct{}{}, &out); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, z := range out.Zones {
		switch {
		case !validZone(z):
			return nil, fmt.Errorf("the provider answered with %q, which isn't a zone's name", z)
		case seen[z]:
			return nil, fmt.Errorf("the provider answered with %s twice", z)
		}
		seen[z] = true
	}
	return out.Zones, nil
}

// Records lists a zone's records.
func (d *DNS) Records(zone string) ([]addon.DNSRecord, error) {
	var out struct {
		Records []json.RawMessage `json:"records"`
	}
	if err := d.p.Provide(addon.CapabilityDNS, "records", d.settings, map[string]string{"zone": zone}, &out); err != nil {
		return nil, err
	}
	records := make([]addon.DNSRecord, 0, len(out.Records))
	for _, raw := range out.Records {
		var rec struct {
			addon.DNSRecord
			Owner string `json:"owner"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			return nil, fmt.Errorf("the provider answered with a record that can't be read: %w", err)
		}
		switch {
		case !validName(rec.Name) || !slices.Contains(DNSTypes, rec.Type) || !validValue(rec.Value):
			return nil, fmt.Errorf("the provider answered with a record that isn't valid: %+v", rec.DNSRecord)
		case !inZone(rec.Name, zone):
			return nil, fmt.Errorf("the provider answered for %s with a record of %s, which isn't in it", zone, rec.Name)
		case rec.Owner != "":
			return nil, fmt.Errorf("the provider answered with a record of %s kept for %s, which only Racksail knows", rec.Name, rec.Owner)
		}
		records = append(records, rec.DNSRecord)
	}
	return records, nil
}

// SetRecords makes the records of one name and type in a zone the values
// given.
func (d *DNS) SetRecords(zone string, set addon.DNSRecordSet) error {
	if !validZone(zone) || !validName(set.Name) || !inZone(set.Name, zone) || !slices.Contains(DNSTypes, set.Type) ||
		slices.ContainsFunc(set.Values, func(v string) bool { return !validValue(v) }) {
		return fmt.Errorf("the panel never sends %+v for %s", set, zone)
	}
	if set.Values == nil {
		set.Values = []string{}
	}
	return d.p.Provide(addon.CapabilityDNS, "set-records", d.settings, map[string]any{"zone": zone, "set": set}, &struct{}{})
}

// Plan asks the add-on for its plan of a resource of a kind it adds, or of
// one of its actions when action isn't nil, and checks that its steps stay
// in the add-on's directory, as the panel does.
func (p *Panel) Plan(res addon.KindResource, action *addon.KindAction) (addon.KindPlan, error) {
	if err := p.kindDeclared(res.Kind); err != nil {
		return addon.KindPlan{}, err
	}
	res = p.resource(res)
	var plan addon.KindPlan
	if err := p.call("POST", "/kinds/"+res.Kind+"/plan", addon.KindCall{Resource: res, Action: action, Dir: p.KindDir}, &plan, nil); err != nil {
		return plan, err
	}
	return plan, addon.CheckSteps(p.KindDir, plan.Steps)
}

// Apply plans a resource, or one of its actions, carries out the plan's
// steps in KindDir and has the add-on apply it with what they returned, as
// the panel's reconciler does.
func (p *Panel) Apply(res addon.KindResource, action *addon.KindAction) (addon.KindPlan, addon.KindApplied, error) {
	plan, err := p.Plan(res, action)
	if err != nil {
		return plan, addon.KindApplied{}, err
	}
	results := make([]addon.StepResult, 0, len(plan.Steps))
	for _, s := range plan.Steps {
		r, err := runStep(s)
		if err != nil {
			return plan, addon.KindApplied{}, fmt.Errorf("the step %q failed: %w", s.Title, err)
		}
		results = append(results, r)
	}
	var applied addon.KindApplied
	err = p.call("POST", "/kinds/"+res.Kind+"/apply", addon.KindCall{Resource: p.resource(res), Action: action, Dir: p.KindDir, Results: results}, &applied, nil)
	return plan, applied, err
}

func (p *Panel) kindDeclared(kind string) error {
	for _, k := range p.man.Kinds {
		if k.Name == kind {
			return nil
		}
	}
	return fmt.Errorf("the manifest adds no kind %s", kind)
}

func (p *Panel) resource(res addon.KindResource) addon.KindResource {
	if res.Scope.Level == "" {
		res.Scope = addon.ServerScope()
	}
	if res.Generation == 0 {
		res.Generation = 1
	}
	if len(res.Spec) == 0 {
		res.Spec = json.RawMessage("{}")
	}
	return res
}

// runStep carries out one of the operations kinds' plans may use, on the
// test's own directory.
func runStep(s addon.Step) (addon.StepResult, error) {
	var in struct {
		Path      string `json:"path"`
		Mode      string `json:"mode"`
		Content   []byte `json:"content"`
		Parents   bool   `json:"parents"`
		Recursive bool   `json:"recursive"`
	}
	if err := json.Unmarshal(s.Input, &in); err != nil {
		return addon.StepResult{}, err
	}
	mode := func() (fs.FileMode, error) {
		m, err := strconv.ParseUint(in.Mode, 8, 32)
		return fs.FileMode(m), err
	}
	r := addon.StepResult{Step: s, Result: &addon.Result{}}
	info := func(path string) (*addon.FileInfo, error) {
		st, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		return &addon.FileInfo{Path: path, Mode: uint32(st.Mode().Perm()), Owner: "root", Group: "root", Size: st.Size(), ModTime: st.ModTime().UTC().Format(time.RFC3339)}, nil
	}
	var out any
	switch s.Op {
	case addon.OpWriteFile:
		m, err := mode()
		if err != nil {
			return r, err
		}
		old, _ := os.ReadFile(in.Path)
		if err := os.WriteFile(in.Path, in.Content, m); err != nil {
			return r, err
		}
		r.Result.Changed = string(old) != string(in.Content)
	case addon.OpEnsureDir:
		m, err := mode()
		if err != nil {
			return r, err
		}
		_, statErr := os.Stat(in.Path)
		if in.Parents {
			err = os.MkdirAll(in.Path, m)
		} else if statErr != nil {
			err = os.Mkdir(in.Path, m)
		}
		if err != nil {
			return r, err
		}
		r.Result.Changed = statErr != nil
	case addon.OpRemovePath:
		_, statErr := os.Lstat(in.Path)
		var err error
		if in.Recursive {
			err = os.RemoveAll(in.Path)
		} else if statErr == nil {
			err = os.Remove(in.Path)
		}
		if err != nil {
			return r, err
		}
		r.Result.Changed = statErr == nil
	case addon.OpReadFile:
		data, err := os.ReadFile(in.Path)
		if err != nil {
			return r, err
		}
		out = map[string]string{"content": base64.StdEncoding.EncodeToString(data)}
	case addon.OpStatPath:
		fi, err := info(in.Path)
		if err != nil {
			out = addon.PathInfo{Exists: false}
		} else {
			out = addon.PathInfo{Exists: true, Info: fi}
		}
	case addon.OpListDir:
		entries, err := os.ReadDir(in.Path)
		if err != nil {
			return r, err
		}
		list := addon.DirListing{Entries: []addon.FileInfo{}}
		for _, e := range entries {
			if fi, err := info(filepath.Join(in.Path, e.Name())); err == nil {
				list.Entries = append(list.Entries, *fi)
			}
		}
		out = list
	default:
		return r, fmt.Errorf("%s isn't an operation kinds may use", s.Op)
	}
	if out != nil {
		raw, err := json.Marshal(out)
		if err != nil {
			return r, err
		}
		r.Output = raw
	}
	return r, nil
}
