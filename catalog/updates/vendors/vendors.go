// Package vendors knows the vendors whose releases Racksail's modules pin:
// where each lists them, how to check their files, and which of the
// modules' tables a release goes into. It finds the releases of a line that
// came out after the pinned one. A new line, such as PHP 8.6, takes more
// than a version and a checksum, and stays a person's decision. Programs
// whose every release takes the place of the one before have no such lines,
// nor have PHP's extensions from PECL: all their releases come.
//
// The files of a vendor that signs them are checked with its signature,
// which a key or an identity pinned here has to have made, and never only
// against a checksum from where they come from. Those of the others are
// checked against a checksum published elsewhere, when there is one, or
// against the repository they were made from, and otherwise against the
// vendor's own checksum.
package vendors

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Line is a line of a vendor's releases, such as PHP 8.4, that the tables
// pin a release of.
type Line struct {
	// ID names the line for this command, such as php-8.4, and Name for
	// people, such as PHP 8.4.
	ID, Name string
	// Series is the line as the vendor numbers it, such as 8.4, and Pinned
	// its newest release in the tables, such as 8.4.26. A product without
	// lines has no series, and for an extension from PECL it's the name of
	// its package.
	Series, Pinned string
	// Ended is a line that gets no releases any more.
	Ended bool
	// PHP are the lines of PHP that the builder builds the pinned release of
	// an extension with, the oldest first.
	PHP []string

	// all is a line that every version is of.
	all     bool
	product *product
}

// has reports whether a version is of the line.
func (l Line) has(version string) bool {
	return l.all || strings.HasPrefix(version+".", l.Series+".")
}

// Major reports whether a version is a new major version of what the line
// pins. Where the first number is a year, or counts the builds, none is.
func (l Line) Major(version string) bool {
	next := numbers(version)[0]
	return next < 1000 && next != numbers(l.Pinned)[0]
}

// Published is a release a vendor lists, and when it came out.
type Published struct {
	Version string
	Date    time.Time
}

// Release is a release of a line whose files were checked, which is what
// the tables say of it.
type Release struct {
	// Line is the line's ID.
	Line    string `json:"line"`
	Version string `json:"version"`
	// Files are in the order the tables have them: the sources, then those
	// for amd64 and for arm64, as far as there are any.
	Files []File `json:"files"`
}

// File is one of a release's files.
type File struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// PHP are the first and the last line of PHP that the sources of an
	// extension say they are for, the last one empty when they name none.
	PHP [2]string `json:"php,omitzero"`
}

// pins is a place in the modules' tables where a product's releases are.
type pins interface {
	// lines lists the lines, with what the table says of each alone.
	lines(dir string) ([]Line, error)
	// write puts a release in, of one of those lines.
	write(dir string, l Line, r Release) error
}

// product is something the modules install whose releases they pin.
type product struct {
	id, name string
	// pins are where, the first of which says what is pinned.
	pins []pins
	// modules are those with the pins.
	modules []string
	// list lists the releases of a line, others as well if that is easier,
	// in any order. It may leave out when those up to the pinned one came.
	list func(ctx context.Context, c *Client, l Line) ([]Published, error)
	// files finds a release's files and checks them.
	files func(ctx context.Context, c *Client, l Line, version string) ([]File, error)
}

// Lines lists the lines the tables of a checkout pin releases of.
func Lines(dir string) ([]Line, error) {
	var out []Line
	for i := range products {
		p := &products[i]
		lines, err := p.pins[0].lines(dir)
		if err != nil {
			return nil, fmt.Errorf("reading which releases of %s are pinned: %w", p.name, err)
		}
		for _, l := range lines {
			l.ID, l.product = p.id, p
			if l.Series != "" {
				l.ID += "-" + l.Series
			}
			if l.Name == "" {
				l.Name = p.name
				if len(lines) > 1 {
					l.Name += " " + l.Series
				}
			}
			out = append(out, l)
		}
	}
	return out, nil
}

// Modules are the modules, such as databases, whose tables have the line.
func (l Line) Modules() []string { return l.product.modules }

// Write puts a release into the tables of a checkout.
func Write(dir string, r Release) error {
	lines, err := Lines(dir)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(lines, func(l Line) bool { return l.ID == r.Line })
	if i < 0 {
		return fmt.Errorf("the tables have no line %s", r.Line)
	}
	for _, p := range lines[i].product.pins {
		if err := p.write(dir, lines[i], r); err != nil {
			return err
		}
	}
	return nil
}

// Newer lists the releases of a line that came out after the pinned one,
// the newest first.
func (c *Client) Newer(ctx context.Context, l Line) ([]Published, error) {
	all, err := l.product.list(ctx, c, l)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(p Published) bool { return !released.MatchString(p.Version) || !l.has(p.Version) })
	// The lists are made for people and may change their form, and one that
	// can't be read any more mustn't pass for one without anything new.
	if len(all) == 0 {
		return nil, fmt.Errorf("the vendor's list names no release of %s, not even %s", l.Name, l.Pinned)
	}
	newer := slices.DeleteFunc(all, func(p Published) bool { return Compare(p.Version, l.Pinned) <= 0 })
	slices.SortFunc(newer, func(a, b Published) int { return Compare(b.Version, a.Version) })
	for _, p := range newer {
		if p.Date.IsZero() {
			return nil, fmt.Errorf("the vendor doesn't say when %s %s came out", l.Name, p.Version)
		}
	}
	return newer, nil
}

// Check downloads the files of a line's release and checks them.
func (c *Client) Check(ctx context.Context, l Line, version string) (*Release, error) {
	files, err := l.product.files(ctx, c, l, version)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("it has no files")
	}
	return &Release{Line: l.ID, Version: version, Files: files}, nil
}

// released is the version of a release, and no preview of one. llama.cpp's
// are the numbers of its builds, such as b12078.
var released = regexp.MustCompile(`^([0-9]+(\.[0-9]+)+(-[0-9]+)?|b[0-9]+)$`)

// Compare orders two versions by their numbers: 8.4.13 comes after 8.4.9
// and before 8.4.13.1. A preview such as 3.2.17RC1 comes right before its
// release.
func Compare(a, b string) int {
	if n := slices.Compare(numbers(a), numbers(b)); n != 0 {
		return n
	}
	switch is, was := released.MatchString(a), released.MatchString(b); {
	case is && !was:
		return 1
	case was && !is:
		return -1
	}
	return 0
}

// number is the one each part of a version starts with.
var number = regexp.MustCompile(`^b?([0-9]+)`)

func numbers(version string) []int {
	var out []int
	for _, part := range strings.FieldsFunc(version, func(r rune) bool { return r == '.' || r == '-' }) {
		n := 0
		if m := number.FindStringSubmatch(part); m != nil {
			n, _ = strconv.Atoi(m[1])
		}
		out = append(out, n)
	}
	return out
}
