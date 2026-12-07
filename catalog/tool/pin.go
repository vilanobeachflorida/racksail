package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// maxDownload bounds what pinning reads, model files included.
const maxDownload = 64 << 30

var (
	// commitArchive is GitHub's archive of one commit of a repository, as
	// a recipe that starts from a commit of a starter project pins it.
	commitArchive = regexp.MustCompile(`^https://codeload\.github\.com/[^/]+/[^/]+/tar\.gz/[0-9a-f]{40}$`)
	// dayVersion is the version of such a recipe: the day of the commit,
	// since nothing publishes a version of it.
	dayVersion = regexp.MustCompile(`^[0-9]{4}\.[0-9]{2}\.[0-9]{2}$`)
)

// PinResult is what pinning found for one download.
type PinResult struct {
	URL    string
	SHA256 string
	Size   int64
	// Version is the day of the commit the download is an archive of, for
	// a recipe whose version is that day.
	Version string
	// Changed is true when the recipe listed another checksum, size or
	// version.
	Changed bool
}

// Pin fetches every download a recipe lists and compares its checksum and
// size with the recipe's. With write it corrects them in the file, changing
// nothing else, which is how version bumps get their new checksums. A file
// the recipe pins again elsewhere, in another mapping with the same url,
// as a site's source.archive is, or as a value that is its checksum, as a
// variable a command reads, is corrected there too. A recipe whose version
// is a day takes the day, in UTC, of the commit its first archive of a
// commit from codeload.github.com was made from, so a new commit moves it.
func Pin(ctx context.Context, client *http.Client, file string, write bool) ([]PinResult, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if _, err := recipes.Parse(data); err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	var results []PinResult
	var edits []edit
	edited := map[[2]int]bool{}
	version := mapValue(doc.Content[0], "version")
	byDay := version != nil && version.Kind == yaml.ScalarNode && dayVersion.MatchString(version.Value)
	var mappings, scalars []*yaml.Node
	walk(&doc, func(n *yaml.Node) {
		switch n.Kind {
		case yaml.MappingNode:
			mappings = append(mappings, n)
		case yaml.ScalarNode:
			scalars = append(scalars, n)
		}
	})
	for _, d := range downloadNodes(&doc) {
		url, sum, size := mapValue(d, "url"), mapValue(d, "sha256"), mapValue(d, "size")
		if url == nil || sum == nil || size == nil {
			return nil, fmt.Errorf("%s: a download needs url, sha256 and size", file)
		}
		commit := byDay && commitArchive.MatchString(url.Value)
		got, err := fetch(ctx, client, url.Value, commit)
		if err != nil {
			return nil, err
		}
		gotSum, gotSize := got.sum, got.size
		res := PinResult{URL: url.Value, SHA256: gotSum, Size: gotSize, Version: got.day}
		fix := func(n *yaml.Node, value, text string) {
			at := [2]int{n.Line, n.Column}
			if n.Value == value || edited[at] {
				return
			}
			res.Changed = true
			edited[at] = true
			// A quoted value stays quoted as it was.
			switch {
			case n.Style&yaml.DoubleQuotedStyle != 0:
				text = strconv.Quote(value)
			case n.Style&yaml.SingleQuotedStyle != 0:
				text = "'" + value + "'"
			}
			edits = append(edits, edit{n.Line, n.Column, text})
		}
		sizeText := strconv.FormatInt(gotSize, 10)
		for _, m := range mappings {
			if u := mapValue(m, "url"); m != d && (u == nil || u.Value != url.Value) {
				continue
			}
			if n := mapValue(m, "sha256"); n != nil && n.Kind == yaml.ScalarNode {
				fix(n, gotSum, scalarText(gotSum))
			}
			if n := mapValue(m, "size"); n != nil && n.Kind == yaml.ScalarNode {
				fix(n, sizeText, sizeText)
			}
		}
		for _, n := range scalars {
			if n.Value == sum.Value && n != sum {
				fix(n, gotSum, scalarText(gotSum))
			}
		}
		if commit {
			byDay = false
			fix(version, got.day, got.day)
		}
		results = append(results, res)
	}
	if write && len(edits) > 0 {
		out, err := applyEdits(data, edits)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if _, err := recipes.Parse(out); err != nil {
			return nil, fmt.Errorf("%s: the corrected recipe doesn't parse: %w", file, err)
		}
		if err := os.WriteFile(file, out, 0o644); err != nil {
			return nil, err
		}
	}
	return results, nil
}

// walk calls f for a node and everything below it.
func walk(n *yaml.Node, f func(*yaml.Node)) {
	f(n)
	for _, c := range n.Content {
		walk(c, f)
	}
}

func downloadNodes(doc *yaml.Node) []*yaml.Node {
	if len(doc.Content) == 0 {
		return nil
	}
	seq := mapValue(doc.Content[0], "downloads")
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	return seq.Content
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// fetched is what a download turned out to be.
type fetched struct {
	sum  string
	size int64
	// day is the day of the commit an archive of a commit was made from,
	// when asked for.
	day string
}

// counted hashes what is written to it and counts it.
type counted struct {
	hash.Hash
	n int64
}

func (c *counted) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return c.Hash.Write(p)
}

func fetch(ctx context.Context, client *http.Client, url string, commit bool) (fetched, error) {
	var got fetched
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return got, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return got, err
	}
	defer resp.Body.Close()
	if resp.Request.URL.Scheme != "https" {
		return got, fmt.Errorf("%s redirected to %s, which isn't https", url, resp.Request.URL)
	}
	if resp.StatusCode != http.StatusOK {
		return got, fmt.Errorf("%s: %s", url, resp.Status)
	}
	h := &counted{Hash: sha256.New()}
	body := io.TeeReader(io.LimitReader(resp.Body, maxDownload+1), h)
	if commit {
		if got.day, err = commitDay(body); err != nil {
			return got, fmt.Errorf("%s: %w", url, err)
		}
	}
	if _, err := io.Copy(io.Discard, body); err != nil {
		return got, fmt.Errorf("%s: %w", url, err)
	}
	if h.n > maxDownload {
		return got, fmt.Errorf("%s is larger than %d bytes", url, int64(maxDownload))
	}
	got.sum, got.size = hex.EncodeToString(h.Sum(nil)), h.n
	return got, nil
}

// commitDay reads the day, in UTC, of the commit an archive was made from:
// git archive, which GitHub's archives come from, gives every file in it the
// commit's time.
func commitDay(r io.Reader) (string, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return "", fmt.Errorf("the archive of a commit can't be read: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err != nil {
			return "", fmt.Errorf("the archive of a commit has no files: %w", err)
		}
		// The header for the whole archive, which git writes first, holds
		// the commit's hash.
		if h.Typeflag != tar.TypeXGlobalHeader {
			return h.ModTime.UTC().Format("2006.01.02"), nil
		}
	}
}

// scalarText writes a checksum as a plain scalar unless YAML would read it
// as something other than a string, such as a number made of digits.
func scalarText(s string) string {
	var v any
	if err := yaml.Unmarshal([]byte(s), &v); err == nil {
		if _, ok := v.(string); ok {
			return s
		}
	}
	return strconv.Quote(s)
}

// edit replaces the scalar starting at a line and column, both counted from
// one, as the YAML parser reports them.
type edit struct {
	line, column int
	text         string
}

func applyEdits(data []byte, edits []edit) ([]byte, error) {
	type span struct {
		start, end int
		text       string
	}
	var spans []span
	for _, e := range edits {
		start, err := offset(data, e.line, e.column)
		if err != nil {
			return nil, err
		}
		spans = append(spans, span{start, scalarEnd(data, start), e.text})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	out := bytes.Clone(data)
	for _, s := range spans {
		out = append(out[:s.start], append([]byte(s.text), out[s.end:]...)...)
	}
	return out, nil
}

func offset(data []byte, line, column int) (int, error) {
	pos := 0
	for l := 1; l < line; l++ {
		i := bytes.IndexByte(data[pos:], '\n')
		if i < 0 {
			return 0, errors.New("line out of range")
		}
		pos += i + 1
	}
	for c := 1; c < column; c++ {
		if pos >= len(data) || data[pos] == '\n' {
			return 0, errors.New("column out of range")
		}
		_, size := utf8.DecodeRune(data[pos:])
		pos += size
	}
	return pos, nil
}

// scalarEnd finds where a quoted or plain scalar ends.
func scalarEnd(data []byte, start int) int {
	if start < len(data) && (data[start] == '"' || data[start] == '\'') {
		if i := bytes.IndexByte(data[start+1:], data[start]); i >= 0 {
			return start + 1 + i + 1
		}
		return len(data)
	}
	end := start
	for end < len(data) {
		switch data[end] {
		case ' ', '\t', '\r', '\n', ',', '}', ']', '#':
			return end
		}
		end++
	}
	return end
}
