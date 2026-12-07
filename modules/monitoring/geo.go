package monitoring

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Visitors' countries come from the regional internet registries'
// statistics files, which say which addresses each registry handed to
// holders in which country. They are downloaded through the agent, checked
// against the MD5 checksums published beside them, and kept in the panel's
// database as sorted ranges, which a binary search looks addresses up in.

// registry is one regional internet registry's statistics file.
type registry struct {
	Name string
	URL  string
}

// registries are the five regional internet registries.
var registries = []registry{
	{"afrinic", "https://ftp.afrinic.net/pub/stats/afrinic/delegated-afrinic-extended-latest"},
	{"apnic", "https://ftp.apnic.net/stats/apnic/delegated-apnic-extended-latest"},
	{"arin", "https://ftp.arin.net/pub/stats/arin/delegated-arin-extended-latest"},
	{"lacnic", "https://ftp.lacnic.net/pub/stats/lacnic/delegated-lacnic-extended-latest"},
	{"ripencc", "https://ftp.ripe.net/pub/stats/ripencc/delegated-ripencc-extended-latest"},
}

// Limits of the country data.
const (
	maxRegistryFile = 128 << 20
	maxGeoData      = 64 << 20
	geoMagic        = "RSGEO1"
	geoRefresh      = 7 * 24 * time.Hour
)

var (
	countryCode = lazyregexp.New(`^[A-Z]{2}$`)
	md5Hex      = lazyregexp.New(`\b[0-9a-fA-F]{32}\b`)
)

// geoRange is a range of addresses held in one country.
type geoRange struct {
	Start, End netip.Addr
	CC         string
}

// parseRegistry reads a registry's extended statistics file: its networks
// allocated or assigned to a country.
func parseRegistry(r io.Reader) (string, []geoRange, error) {
	sc := bufio.NewScanner(io.LimitReader(r, maxRegistryFile))
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	var name string
	var out []geoRange
	header := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "|")
		if !header {
			if len(f) < 3 || (f[0] != "2" && f[0] != "2.3") {
				return "", nil, errors.New("the file isn't a version 2 statistics file")
			}
			name, header = f[1], true
			continue
		}
		if len(f) < 7 || f[1] == "*" || f[5] == "summary" {
			continue
		}
		cc, typ, start, value, status := strings.ToUpper(f[1]), f[2], f[3], f[4], f[6]
		if (status != "allocated" && status != "assigned") || !countryCode.MatchString(cc) || cc == "ZZ" {
			continue
		}
		addr, err := netip.ParseAddr(start)
		if err != nil {
			continue
		}
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil || n == 0 {
			continue
		}
		switch typ {
		case "ipv4":
			if !addr.Is4() || n > 1<<32 {
				continue
			}
			first := binary.BigEndian.Uint32(addr.AsSlice())
			last := uint64(first) + n - 1
			if last > 0xffffffff {
				continue
			}
			var end [4]byte
			binary.BigEndian.PutUint32(end[:], uint32(last))
			out = append(out, geoRange{Start: addr, End: netip.AddrFrom4(end), CC: cc})
		case "ipv6":
			if !addr.Is6() || n > 128 {
				continue
			}
			p := netip.PrefixFrom(addr, int(n)).Masked()
			out = append(out, geoRange{Start: p.Addr(), End: lastOf(p), CC: cc})
		}
	}
	if err := sc.Err(); err != nil {
		return "", nil, err
	}
	if !header {
		return "", nil, errors.New("the file is empty")
	}
	return name, out, nil
}

// lastOf is the last address of a network.
func lastOf(p netip.Prefix) netip.Addr {
	b := p.Addr().As16()
	bits := p.Bits()
	if p.Addr().Is4() {
		bits += 96
	}
	for i := bits; i < 128; i++ {
		b[i/8] |= 1 << (7 - i%8)
	}
	a := netip.AddrFrom16(b)
	if p.Addr().Is4() {
		return a.Unmap()
	}
	return a
}

// mergeRanges sorts ranges and joins those of one country that touch.
func mergeRanges(in []geoRange) []geoRange {
	slices.SortFunc(in, func(a, b geoRange) int { return a.Start.Compare(b.Start) })
	var out []geoRange
	for _, r := range in {
		if n := len(out); n > 0 {
			last := &out[n-1]
			if last.CC == r.CC && last.End.Is4() == r.Start.Is4() && (last.End.Next() == r.Start || r.Start.Compare(last.End) <= 0) {
				if r.End.Compare(last.End) > 0 {
					last.End = r.End
				}
				continue
			}
			// Overlapping ranges of other countries keep the first.
			if r.Start.Compare(last.End) <= 0 && last.End.Is4() == r.Start.Is4() {
				if r.End.Compare(last.End) <= 0 {
					continue
				}
				r.Start = last.End.Next()
			}
		}
		out = append(out, r)
	}
	return out
}

// encodeGeo writes ranges compactly and compresses them: IPv4 ranges as
// two four-byte numbers and a country, IPv6 ones as two sixteen-byte
// addresses and a country.
func encodeGeo(ranges []geoRange) ([]byte, error) {
	var v4, v6 []geoRange
	for _, r := range ranges {
		if r.Start.Is4() {
			v4 = append(v4, r)
		} else {
			v6 = append(v6, r)
		}
	}
	var raw bytes.Buffer
	raw.WriteString(geoMagic)
	_ = binary.Write(&raw, binary.BigEndian, uint32(len(v4)))
	for _, r := range v4 {
		raw.Write(r.Start.AsSlice())
		raw.Write(r.End.AsSlice())
		raw.WriteString(r.CC)
	}
	_ = binary.Write(&raw, binary.BigEndian, uint32(len(v6)))
	for _, r := range v6 {
		s, e := r.Start.As16(), r.End.As16()
		raw.Write(s[:])
		raw.Write(e[:])
		raw.WriteString(r.CC)
	}
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// geoDB looks addresses up in the ranges.
type geoDB struct {
	v4      []v4Range
	v6      []v6Range
	updated time.Time
}

type v4Range struct {
	start, end uint32
	cc         [2]byte
}

type v6Range struct {
	start, end [16]byte
	cc         [2]byte
}

// decodeGeo reads what encodeGeo wrote.
func decodeGeo(data []byte) (*geoDB, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxGeoData))
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(raw, []byte(geoMagic)) {
		return nil, errors.New("the country data isn't in Racksail's format")
	}
	r := bytes.NewReader(raw[len(geoMagic):])
	g := &geoDB{}
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil || int64(n)*10 > int64(r.Len()) {
		return nil, errors.New("the country data is cut short")
	}
	g.v4 = make([]v4Range, n)
	for i := range g.v4 {
		var rec [10]byte
		if _, err := io.ReadFull(r, rec[:]); err != nil {
			return nil, err
		}
		g.v4[i] = v4Range{start: binary.BigEndian.Uint32(rec[0:4]), end: binary.BigEndian.Uint32(rec[4:8]), cc: [2]byte{rec[8], rec[9]}}
	}
	if err := binary.Read(r, binary.BigEndian, &n); err != nil || int64(n)*34 > int64(r.Len()) {
		return nil, errors.New("the country data is cut short")
	}
	g.v6 = make([]v6Range, n)
	for i := range g.v6 {
		var rec [34]byte
		if _, err := io.ReadFull(r, rec[:]); err != nil {
			return nil, err
		}
		copy(g.v6[i].start[:], rec[0:16])
		copy(g.v6[i].end[:], rec[16:32])
		g.v6[i].cc = [2]byte{rec[32], rec[33]}
	}
	return g, nil
}

// country is the country an address is held in, or "" when the
// registries don't say.
func (g *geoDB) country(addr netip.Addr) string {
	if g == nil || !addr.IsValid() {
		return ""
	}
	addr = addr.Unmap()
	if addr.Is4() {
		v := binary.BigEndian.Uint32(addr.AsSlice())
		i, _ := slices.BinarySearchFunc(g.v4, v, func(r v4Range, v uint32) int {
			switch {
			case r.end < v:
				return -1
			case r.start > v:
				return 1
			}
			return 0
		})
		if i < len(g.v4) && g.v4[i].start <= v && v <= g.v4[i].end {
			return string(g.v4[i].cc[:])
		}
		return ""
	}
	v := addr.As16()
	i, _ := slices.BinarySearchFunc(g.v6, v, func(r v6Range, v [16]byte) int {
		switch {
		case bytes.Compare(r.end[:], v[:]) < 0:
			return -1
		case bytes.Compare(r.start[:], v[:]) > 0:
			return 1
		}
		return 0
	})
	if i < len(g.v6) && bytes.Compare(g.v6[i].start[:], v[:]) <= 0 && bytes.Compare(v[:], g.v6[i].end[:]) <= 0 {
		return string(g.v6[i].cc[:])
	}
	return ""
}

// FetchCountryDataResult is what downloading the registries' files found.
type FetchCountryDataResult struct {
	// Data is the ranges by country, compressed.
	Data       []byte            `json:"data" doc:"The networks of every country, sorted and compressed"`
	Registries []string          `json:"registries" doc:"The registries whose files were read"`
	Ranges     int               `json:"ranges" doc:"How many ranges of addresses there are"`
	Failed     map[string]string `json:"failed,omitempty" doc:"Registries whose file couldn't be downloaded, with why"`
}

// FetchCountryData downloads the five regional internet registries'
// statistics files and answers with every country's networks.
var FetchCountryData = agent.Register(agent.Def[agent.Empty, FetchCountryDataResult]{
	Name:    "monitoring.FetchCountryData",
	Summary: "Download the countries' address lists",
	Description: "Downloads the statistics files of AFRINIC, APNIC, ARIN, LACNIC and the RIPE NCC, checks each against the MD5 checksum " +
		"published beside it and that it names its registry, and answers with every country's networks, sorted and compressed, for " +
		"visitors' countries. It changes nothing on the server.",
	ReadOnly: true,
	Effects: func(agent.Empty) []system.Effect {
		var out []system.Effect
		for _, r := range registries {
			out = append(out, system.Effect{Type: system.EffectDownload, Action: "download", Target: r.URL})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (FetchCountryDataResult, error) {
		res := FetchCountryDataResult{Failed: map[string]string{}}
		var all []geoRange
		for _, r := range registries {
			ranges, err := fetchRegistry(ctx, env.System.Packages, r)
			if err != nil {
				res.Failed[r.Name] = err.Error()
				continue
			}
			all = append(all, ranges...)
			res.Registries = append(res.Registries, r.Name)
		}
		if len(res.Registries) == 0 {
			return res, errors.New("no registry's file could be downloaded")
		}
		merged := mergeRanges(all)
		data, err := encodeGeo(merged)
		if err != nil {
			return res, err
		}
		res.Data, res.Ranges = data, len(merged)
		if len(res.Failed) == 0 {
			res.Failed = nil
		}
		return res, nil
	},
})

// fetchRegistry downloads one registry's file and its checksum.
func fetchRegistry(ctx context.Context, pkgs system.Packages, r registry) ([]geoRange, error) {
	data, err := fetchAll(ctx, pkgs, r.URL, maxRegistryFile)
	if err != nil {
		return nil, err
	}
	sum, err := fetchAll(ctx, pkgs, r.URL+".md5", 4<<10)
	if err != nil {
		return nil, err
	}
	want := md5Hex.Find(sum)
	if want == nil {
		return nil, errors.New("the checksum file has no MD5 checksum")
	}
	got := md5.Sum(data)
	if !strings.EqualFold(hex.EncodeToString(got[:]), string(want)) {
		return nil, fmt.Errorf("the file's MD5 checksum is %x, not the %s published beside it", got, want)
	}
	name, ranges, err := parseRegistry(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if name != r.Name {
		return nil, fmt.Errorf("%s's file says it is %s's", r.Name, name)
	}
	return ranges, nil
}

func fetchAll(ctx context.Context, pkgs system.Packages, url string, limit int64) ([]byte, error) {
	rc, err := pkgs.Fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, limit)
	}
	return data, nil
}

// countries returns the country data, loading it from the database the
// first time. While analytics count visitors it is downloaded again once a
// week, in the background, so reading the access logs never waits for it;
// until the first download is done, visitors' countries aren't known.
func (m *Module) countries(ctx context.Context, ds *dataStore) *geoDB {
	if g := m.geo.Load(); g != nil && m.now().Sub(g.updated) < geoRefresh {
		return g
	}
	var updated string
	var data []byte
	err := ds.db.Reader().QueryRowContext(ctx, `SELECT updated, data FROM monitoring_geo WHERE id = 1`).Scan(&updated, &data)
	if err == nil {
		if g, derr := decodeGeo(data); derr == nil {
			g.updated, _ = store.ParseTime(updated)
			m.geo.Store(g)
			if m.now().Sub(g.updated) < geoRefresh {
				return g
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return m.geo.Load()
	}
	// A failure waits a day for the next try.
	if t, ok := cursorTime(ctx, ds.db, "geo.tried"); ok && m.now().Sub(t) < 24*time.Hour {
		return m.geo.Load()
	}
	if !m.geoBusy.CompareAndSwap(false, true) {
		return m.geo.Load()
	}
	_ = setCursor(ctx, ds.db, "geo.tried", store.FormatTime(m.now()))
	refresh := func() {
		defer m.geoBusy.Store(false)
		if err := m.refreshCountries(ctx, ds); err != nil && ctx.Err() == nil {
			m.logWarn("downloading the countries' address lists", err)
		}
	}
	if !m.background {
		refresh()
		return m.geo.Load()
	}
	m.side.Add(1)
	go func() {
		defer m.side.Done()
		refresh()
	}()
	return m.geo.Load()
}

// refreshCountries downloads the country data and keeps it.
func (m *Module) refreshCountries(ctx context.Context, ds *dataStore) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return errNoServices
	}
	res, err := FetchCountryData.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	g, err := decodeGeo(res.Data)
	if err != nil {
		return err
	}
	now := m.now()
	g.updated = now
	if _, err := ds.db.Exec(ctx, `INSERT INTO monitoring_geo (id, updated, registries, data) VALUES (1, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET updated = excluded.updated, registries = excluded.registries, data = excluded.data`,
		store.FormatTime(now), strings.Join(res.Registries, ","), res.Data); err != nil {
		return err
	}
	m.geo.Store(g)
	return nil
}
