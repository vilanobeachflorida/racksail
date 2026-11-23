package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// maxAnswer bounds what one answer of Cloudflare's API may hold.
const maxAnswer = 16 << 20

// cloudflare calls Cloudflare's API v4 with an API token.
type cloudflare struct {
	base    string
	token   string
	account string
	client  *http.Client
}

// answer is the envelope of every answer of the API.
type answer struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result     json.RawMessage `json:"result"`
	ResultInfo *struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

// call sends a request to the API and decodes its result into out. It
// returns the number of pages of a list, or 1.
func (c *cloudflare) call(ctx context.Context, method, path string, query url.Values, in, out any) (int, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, addon.Failed("Cloudflare can't be reached: %v", err)
	}
	defer resp.Body.Close()
	var a answer
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&a); err != nil {
		return 0, addon.Failed("Cloudflare answered %s with something that isn't its API's answer", resp.Status)
	}
	if resp.StatusCode/100 != 2 || !a.Success {
		var msgs []string
		for _, e := range a.Errors {
			msgs = append(msgs, fmt.Sprintf("%s (%d)", e.Message, e.Code))
		}
		detail := strings.Join(msgs, "; ")
		if detail == "" {
			detail = resp.Status
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return 0, addon.Invalid("Cloudflare refused the API token: %s. It needs Zone:Read and DNS:Edit on the zones", detail)
		}
		return 0, addon.Failed("Cloudflare answered: %s", detail)
	}
	if out != nil {
		if err := json.Unmarshal(a.Result, out); err != nil {
			return 0, addon.Failed("Cloudflare's answer can't be read: %v", err)
		}
	}
	if a.ResultInfo != nil && a.ResultInfo.TotalPages > 1 {
		return a.ResultInfo.TotalPages, nil
	}
	return 1, nil
}

// list calls a paged list of the API and gives each page's results to
// each, until the last page.
func (c *cloudflare) list(ctx context.Context, path string, query url.Values, each func(json.RawMessage) error) error {
	for page := 1; ; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("page", strconv.Itoa(page))
		var raw json.RawMessage
		pages, err := c.call(ctx, http.MethodGet, path, q, nil, &raw)
		if err != nil {
			return err
		}
		if err := each(raw); err != nil {
			return err
		}
		if page >= pages {
			return nil
		}
	}
}

type zone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// zones lists the zones the token may see, of the account when one is set.
func (c *cloudflare) zones(ctx context.Context, name string) ([]zone, error) {
	q := url.Values{"per_page": {"50"}}
	if c.account != "" {
		q.Set("account.id", c.account)
	}
	if name != "" {
		q.Set("name", name)
	}
	var out []zone
	err := c.list(ctx, "/zones", q, func(raw json.RawMessage) error {
		var page []zone
		if err := json.Unmarshal(raw, &page); err != nil {
			return addon.Failed("Cloudflare's list of zones can't be read: %v", err)
		}
		out = append(out, page...)
		return nil
	})
	return out, err
}

// zoneID finds the ID of a zone by its name.
func (c *cloudflare) zoneID(ctx context.Context, name string) (string, error) {
	zones, err := c.zones(ctx, name)
	if err != nil {
		return "", err
	}
	for _, z := range zones {
		if strings.EqualFold(strings.TrimSuffix(z.Name, "."), name) {
			return z.ID, nil
		}
	}
	return "", addon.Invalid("the Cloudflare account holds no zone %s that the API token may see", name)
}

// record is a DNS record as the API holds it.
type record struct {
	ID       string  `json:"id,omitempty"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Content  string  `json:"content,omitempty"`
	TTL      uint32  `json:"ttl"`
	Proxied  *bool   `json:"proxied,omitempty"`
	Priority *uint16 `json:"priority,omitempty"`
	Data     *data   `json:"data,omitempty"`
}

// data holds the parts of the records the API keeps apart rather than in
// their content.
type data struct {
	Flags        *uint8  `json:"flags,omitempty"`
	Tag          string  `json:"tag,omitempty"`
	Value        string  `json:"value,omitempty"`
	Priority     *uint16 `json:"priority,omitempty"`
	Weight       *uint16 `json:"weight,omitempty"`
	Port         *uint16 `json:"port,omitempty"`
	Target       string  `json:"target,omitempty"`
	Usage        *uint8  `json:"usage,omitempty"`
	Selector     *uint8  `json:"selector,omitempty"`
	MatchingType *uint8  `json:"matching_type,omitempty"`
	Certificate  string  `json:"certificate,omitempty"`
	KeyTag       *uint16 `json:"key_tag,omitempty"`
	Algorithm    *uint8  `json:"algorithm,omitempty"`
	DigestType   *uint8  `json:"digest_type,omitempty"`
	Digest       string  `json:"digest,omitempty"`
}

// records lists a zone's records, only those of one name and type when
// name isn't empty.
func (c *cloudflare) records(ctx context.Context, zoneID, name, typ string) ([]record, error) {
	q := url.Values{"per_page": {"500"}}
	if name != "" {
		q.Set("name", name)
		q.Set("type", typ)
	}
	var out []record
	err := c.list(ctx, "/zones/"+url.PathEscape(zoneID)+"/dns_records", q, func(raw json.RawMessage) error {
		var page []record
		if err := json.Unmarshal(raw, &page); err != nil {
			return addon.Failed("Cloudflare's list of records can't be read: %v", err)
		}
		out = append(out, page...)
		return nil
	})
	return out, err
}

func (c *cloudflare) create(ctx context.Context, zoneID string, r record) error {
	_, err := c.call(ctx, http.MethodPost, "/zones/"+url.PathEscape(zoneID)+"/dns_records", nil, r, nil)
	return err
}

func (c *cloudflare) replace(ctx context.Context, zoneID, id string, r record) error {
	_, err := c.call(ctx, http.MethodPut, "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(id), nil, r, nil)
	return err
}

func (c *cloudflare) remove(ctx context.Context, zoneID, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(id), nil, nil, nil)
	return err
}
