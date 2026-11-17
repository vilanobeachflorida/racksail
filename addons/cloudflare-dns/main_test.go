package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/addons/internal/catalogtest"
	addon "github.com/vilanobeachflorida/racksail/sdk/go"
	"github.com/vilanobeachflorida/racksail/sdk/go/addontest"
)

const token = "cf-test-token"

// fakeCloudflare answers as Cloudflare's API v4 does, one zone or record
// a page so paging is exercised.
type fakeCloudflare struct {
	mu      sync.Mutex
	zones   []zone
	records map[string][]record
	serial  int
}

func (f *fakeCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, result any, page, pages int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		body := map[string]any{"success": status < 300, "errors": []any{}, "result": result}
		if status >= 300 {
			body["errors"] = []any{map[string]any{"code": 10000, "message": result}}
			body["result"] = nil
		}
		if pages > 0 {
			body["result_info"] = map[string]any{"page": page, "total_pages": pages}
		}
		json.NewEncoder(w).Encode(body)
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		answer(http.StatusForbidden, "Authentication error", 0, 0)
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) == 1 && parts[0] == "zones":
		var zones []zone
		for _, z := range f.zones {
			if name := r.URL.Query().Get("name"); name == "" || name == z.Name {
				zones = append(zones, z)
			}
		}
		onePage(zones, page, answer)
	case len(parts) == 3 && parts[2] == "dns_records" && r.Method == http.MethodGet:
		var recs []record
		for _, rec := range f.records[parts[1]] {
			q := r.URL.Query()
			if (q.Get("name") == "" || q.Get("name") == rec.Name) && (q.Get("type") == "" || q.Get("type") == rec.Type) {
				recs = append(recs, rec)
			}
		}
		onePage(recs, page, answer)
	case len(parts) == 3 && parts[2] == "dns_records" && r.Method == http.MethodPost:
		var rec record
		json.NewDecoder(r.Body).Decode(&rec)
		f.serial++
		rec.ID = fmt.Sprintf("new%d", f.serial)
		f.records[parts[1]] = append(f.records[parts[1]], rec)
		answer(http.StatusOK, rec, 0, 0)
	case len(parts) == 4 && r.Method == http.MethodPut:
		var rec record
		json.NewDecoder(r.Body).Decode(&rec)
		rec.ID = parts[3]
		recs := f.records[parts[1]]
		i := slices.IndexFunc(recs, func(x record) bool { return x.ID == parts[3] })
		if i < 0 {
			answer(http.StatusNotFound, "Record not found", 0, 0)
			return
		}
		recs[i] = rec
		answer(http.StatusOK, rec, 0, 0)
	case len(parts) == 4 && r.Method == http.MethodDelete:
		f.records[parts[1]] = slices.DeleteFunc(f.records[parts[1]], func(x record) bool { return x.ID == parts[3] })
		answer(http.StatusOK, map[string]string{"id": parts[3]}, 0, 0)
	default:
		answer(http.StatusNotFound, "No route", 0, 0)
	}
}

func onePage[T any](items []T, page int, answer func(int, any, int, int)) {
	if page < 1 {
		page = 1
	}
	pages := max(len(items), 1)
	var result []T
	if page <= len(items) {
		result = items[page-1 : page]
	}
	answer(http.StatusOK, result, page, pages)
}

func yes() *bool { v := true; return &v }

func newFake(t *testing.T) (*addontest.DNS, *fakeCloudflare) {
	pref := uint16(10)
	fake := &fakeCloudflare{
		zones: []zone{{ID: "z1", Name: "example.com"}, {ID: "z2", Name: "example.org"}},
		records: map[string][]record{
			"z1": {
				{ID: "r1", Name: "www.example.com", Type: "A", Content: "203.0.113.10", TTL: 1, Proxied: yes()},
				{ID: "r2", Name: "www.example.com", Type: "A", Content: "198.51.100.1", TTL: 1, Proxied: yes()},
				{ID: "r3", Name: "example.com", Type: "MX", Content: "mail.example.com", TTL: 3600, Priority: &pref},
				{ID: "r4", Name: "example.com", Type: "TXT", Content: `"v=spf1 " "mx -all"`, TTL: 1},
				{ID: "r5", Name: "example.com", Type: "CNAME", Content: "shop.example.net", TTL: 1},
				{ID: "r6", Name: "example.com", Type: "LOC", Content: "51 30 12.748 N 0 7 39.611 W 0.00m", TTL: 1},
				{ID: "r7", Name: "_sip._tcp.example.com", Type: "SRV", Content: "5 5060 sip.example.com", TTL: 1, Priority: &pref},
			},
		},
	}
	api := httptest.NewServer(fake)
	t.Cleanup(api.Close)
	p := addontest.New(t, cloudflareDNS(api.URL, api.Client()))
	return p.DNS(map[string]any{"secret": token}), fake
}

func TestZones(t *testing.T) {
	dns, _ := newFake(t)
	zones, err := dns.Zones()
	if err != nil || !slices.Equal(zones, []string{"example.com", "example.org"}) {
		t.Errorf("zones %v, %v", zones, err)
	}
}

func TestRecords(t *testing.T) {
	dns, _ := newFake(t)
	got, err := dns.Records("example.com")
	if err != nil {
		t.Fatal(err)
	}
	want := []addon.DNSRecord{
		{Name: "www.example.com", Type: "A", Value: "203.0.113.10"},
		{Name: "www.example.com", Type: "A", Value: "198.51.100.1"},
		{Name: "example.com", Type: "MX", TTL: 3600, Value: "10 mail.example.com"},
		{Name: "example.com", Type: "TXT", Value: "v=spf1 mx -all"},
		{Name: "example.com", Type: "ALIAS", Value: "shop.example.net"},
		{Name: "_sip._tcp.example.com", Type: "SRV", Value: "10 5 5060 sip.example.com"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("records\n%v\nwant\n%v", got, want)
	}
	if _, err := dns.Records("example.net"); err == nil || !strings.Contains(err.Error(), "no zone example.net") {
		t.Errorf("a zone the account doesn't hold: %v", err)
	}
}

func TestSetRecords(t *testing.T) {
	dns, fake := newFake(t)
	set := addon.DNSRecordSet{Name: "www.example.com", Type: "A", Values: []string{"203.0.113.10", "203.0.113.11"}}
	if err := dns.SetRecords("example.com", set); err != nil {
		t.Fatal(err)
	}
	var www []record
	for _, r := range fake.records["z1"] {
		if r.Name == "www.example.com" {
			www = append(www, r)
		}
	}
	if len(www) != 2 || www[0].ID != "r1" || www[1].ID != "r2" || www[1].Content != "203.0.113.11" || www[1].Proxied == nil || !*www[1].Proxied {
		t.Errorf("the set is now %+v; the record with the value kept should stay, and the other change in place, proxied", www)
	}

	txt := strings.Repeat("k", 300)
	if err := dns.SetRecords("example.com", addon.DNSRecordSet{Name: "_dkim.example.com", Type: "TXT", TTL: 300, Values: []string{txt}}); err != nil {
		t.Fatal(err)
	}
	recs, err := dns.Records("example.com")
	if err != nil || !slices.Contains(recs, addon.DNSRecord{Name: "_dkim.example.com", Type: "TXT", TTL: 300, Value: txt}) {
		t.Errorf("a long TXT record didn't come back as it was set: %v, %v", recs, err)
	}

	if err := dns.SetRecords("example.com", addon.DNSRecordSet{Name: "www.example.com", Type: "A"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range fake.records["z1"] {
		if r.Name == "www.example.com" {
			t.Errorf("%+v is left after its set was emptied", r)
		}
	}
}

func TestValues(t *testing.T) {
	for _, tc := range []struct {
		typ, value string
		want       record
	}{
		{"MX", "10 mail.example.com", record{Content: "mail.example.com", Priority: u16(10)}},
		{"SRV", "10 5 5060 sip.example.com", record{Data: &data{Priority: u16(10), Weight: u16(5), Port: u16(5060), Target: "sip.example.com"}}},
		{"CAA", `0 issue "letsencrypt.org"`, record{Data: &data{Flags: u8(0), Tag: "issue", Value: "letsencrypt.org"}}},
		{"TLSA", "3 1 1 abcdef", record{Data: &data{Usage: u8(3), Selector: u8(1), MatchingType: u8(1), Certificate: "abcdef"}}},
		{"DS", "12345 13 2 ABCD EF01", record{Data: &data{KeyTag: u16(12345), Algorithm: u8(13), DigestType: u8(2), Digest: "ABCDEF01"}}},
		{"HTTPS", `1 . alpn="h2,h3"`, record{Data: &data{Priority: u16(1), Target: ".", Value: `alpn="h2,h3"`}}},
		{"ALIAS", "shop.example.net", record{Type: "CNAME", Content: "shop.example.net"}},
		{"TXT", `say "hi"`, record{Content: `"say \"hi\""`}},
	} {
		got, err := toCloudflare(addon.DNSRecordSet{Name: "example.com", Type: tc.typ}, tc.value)
		if err != nil {
			t.Errorf("%s %q: %v", tc.typ, tc.value, err)
			continue
		}
		if tc.want.Type == "" {
			tc.want.Type = tc.typ
		}
		tc.want.Name, tc.want.TTL = "example.com", 1
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(tc.want)
		if string(g) != string(w) {
			t.Errorf("%s %q gave %s, want %s", tc.typ, tc.value, g, w)
		}
	}
	if _, err := toCloudflare(addon.DNSRecordSet{Name: "example.com", Type: "MX"}, "mail.example.com"); err == nil {
		t.Error("an MX record without its preference was taken")
	}
	if got := unquoteTXT(`"a\"b" "c\\d" "\065"`); got != `a"bc\dA` {
		t.Errorf("unquoted %q", got)
	}
}

func TestSettings(t *testing.T) {
	_, fake := newFake(t)
	api := httptest.NewServer(fake)
	defer api.Close()
	p := addontest.New(t, cloudflareDNS(api.URL, api.Client()))
	if _, err := p.DNS(map[string]any{}).Zones(); err == nil || !strings.Contains(err.Error(), "API token") {
		t.Errorf("a connection without a token: %v", err)
	}
	if _, err := p.DNS(map[string]any{"secret": token, "acount": "x"}).Zones(); err == nil {
		t.Error("a misspelt setting was taken")
	}
	if _, err := p.DNS(map[string]any{"secret": "wrong"}).Zones(); err == nil || !strings.Contains(err.Error(), "refused the API token") {
		t.Errorf("a token Cloudflare refuses: %v", err)
	}
}

func TestCatalogManifest(t *testing.T) {
	catalogtest.Manifest(t, cloudflareDNS(apiBase, http.DefaultClient))
}
