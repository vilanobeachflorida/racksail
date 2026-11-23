// Command addon is the Cloudflare DNS add-on. It provides dns, so zones
// hosted at Cloudflare are kept by the DNS module as the server's own zones
// are, and dynamic DNS keeps names current there.
//
// An admin connects it as a DNS connection whose provider is the add-on's
// name, cloudflare-dns, with a Cloudflare API token as the connection's
// secret; the token needs Zone:Read and DNS:Edit on the zones. The setting
// accountId keeps it to one Cloudflare account's zones. Run by hand, it
// listens on the socket --socket names, and "manifest" prints its
// addon.yaml.
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// version is the add-on's version, as in its addon.yaml in the catalog;
// releases set it from there.
var version = "1.0.0"

// apiBase is where Cloudflare's API v4 answers.
const apiBase = "https://api.cloudflare.com/client/v4"

func main() { cloudflareDNS(apiBase, &http.Client{Timeout: 30 * time.Second}).Main() }

// settings are a connection's settings, with its secret.
type settings struct {
	// Secret is the API token.
	Secret string `json:"secret"`
	// AccountID keeps the add-on to one account's zones.
	AccountID string `json:"accountId,omitempty"`
}

// cloudflareDNS returns the add-on, calling the API at base with client.
func cloudflareDNS(base string, client *http.Client) *addon.Addon {
	a := addon.New(addon.Manifest{
		ID:      "cloudflare-dns",
		Name:    "Cloudflare DNS",
		Version: version,
		License: "AGPL-3.0-or-later",
		Source:  "https://github.com/vilanobeachflorida/racksail/tree/main/addons/cloudflare-dns",
		Author:  "Racksail maintainers",
		Description: "Keeps the records of zones hosted at Cloudflare, so the DNS module and dynamic DNS manage them as they do " +
			"the server's own zones, with an API token limited to the zones it keeps.",
		Permissions: addon.Permissions{
			Network:   []string{"api.cloudflare.com"},
			Resources: &addon.Resources{CPU: "10%", MemoryMB: 32},
		},
	})
	a.ProvideDNS(func(_ context.Context, raw json.RawMessage) (addon.DNSProvider, error) {
		var s settings
		if err := addon.DecodeSettings(raw, &s); err != nil {
			return nil, err
		}
		if strings.TrimSpace(s.Secret) == "" {
			return nil, addon.Invalid("the connection needs a Cloudflare API token as its secret")
		}
		return provider{&cloudflare{base: base, token: strings.TrimSpace(s.Secret), account: s.AccountID, client: client}}, nil
	})
	return a
}

// provider keeps zones at Cloudflare.
type provider struct{ c *cloudflare }

func (p provider) Zones(ctx context.Context) ([]string, error) {
	zones, err := p.c.zones(ctx, "")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, z := range zones {
		name := hostname(z.Name)
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (p provider) Records(ctx context.Context, zone string) ([]addon.DNSRecord, error) {
	id, err := p.c.zoneID(ctx, zone)
	if err != nil {
		return nil, err
	}
	have, err := p.c.records(ctx, id, "", "")
	if err != nil {
		return nil, err
	}
	var out []addon.DNSRecord
	for _, r := range have {
		rec, ok := fromCloudflare(r, zone)
		if ok && (rec.Name == zone || strings.HasSuffix(rec.Name, "."+zone)) {
			out = append(out, rec)
		}
	}
	return out, nil
}

// SetRecords makes a set's records what it says: records already there
// with a value it has stay, others are changed to the values missing or
// deleted, and what is still missing is added. Records Cloudflare proxies
// stay proxied.
func (p provider) SetRecords(ctx context.Context, zone string, set addon.DNSRecordSet) error {
	id, err := p.c.zoneID(ctx, zone)
	if err != nil {
		return err
	}
	cfType := set.Type
	if cfType == "ALIAS" {
		cfType = "CNAME"
	}
	listed, err := p.c.records(ctx, id, set.Name, cfType)
	if err != nil {
		return err
	}
	var have []record
	proxied := false
	for _, r := range listed {
		if hostname(r.Name) == set.Name && r.Type == cfType {
			have = append(have, r)
			proxied = proxied || (r.Proxied != nil && *r.Proxied)
		}
	}
	placed := map[string]bool{}
	var spare []record
	for _, r := range have {
		rec, ok := fromCloudflare(r, zone)
		sameTTL := r.TTL == ttl(set.TTL) || (r.Proxied != nil && *r.Proxied)
		if ok && slices.Contains(set.Values, rec.Value) && !placed[rec.Value] && sameTTL {
			placed[rec.Value] = true
			continue
		}
		spare = append(spare, r)
	}
	for _, v := range set.Values {
		if placed[v] {
			continue
		}
		placed[v] = true
		r, err := toCloudflare(set, v)
		if err != nil {
			return err
		}
		if proxied && (r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME") {
			on := true
			r.Proxied, r.TTL = &on, 1
		}
		if len(spare) > 0 {
			err = p.c.replace(ctx, id, spare[0].ID, r)
			spare = spare[1:]
		} else {
			err = p.c.create(ctx, id, r)
		}
		if err != nil {
			return err
		}
	}
	for _, r := range spare {
		if err := p.c.remove(ctx, id, r.ID); err != nil {
			return err
		}
	}
	return nil
}
