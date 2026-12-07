// Package help searches the documentation the panel carries, for the
// panel's help and its assistant alike. The pages are split at their
// headings into sections and indexed with SQLite's full-text search, in a
// database kept in memory from the first search on.
package help

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"

	// The SQLite driver, which the index is built with.
	_ "modernc.org/sqlite"

	"github.com/vilanobeachflorida/racksail/docs/site"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Base is where the documentation site is published.
const Base = "https://vilanobeachflorida.github.io/racksail/"

// DocHit is a section of the documentation that matches a search.
type DocHit struct {
	Title   string `json:"title" doc:"The page's title and the section's heading"`
	Link    string `json:"link" doc:"The section's address on the documentation site"`
	Snippet string `json:"snippet" doc:"The words around what matched, as text without the pages' Markdown"`
}

// Index is an index of the documentation's sections.
type Index struct {
	// mu serializes searches, which take a millisecond, on the one
	// connection that holds the index.
	mu   sync.Mutex
	db   *sql.DB
	conn *sql.Conn
	err  error
	// pages hold the documentation's pages, under src/content/docs.
	pages fs.FS
}

// NewIndex returns an index of the pages under src/content/docs of pages,
// which the first search builds.
func NewIndex(pages fs.FS) *Index { return &Index{pages: pages} }

// Docs returns the index of the documentation the panel carries, which
// every search of it shares, so it is built once.
var Docs = sync.OnceValue(func() *Index { return NewIndex(site.Pages) })

// connection returns the connection that holds the index, building it the
// first time. An in-memory database lives as long as its connection, so
// the index is kept on a connection taken from the pool for good, where
// no pool setting can close it, and the next search builds it again
// should that connection be lost all the same. x.mu is held.
func (x *Index) connection(ctx context.Context) (*sql.Conn, error) {
	if x.conn != nil || x.err != nil {
		return x.conn, x.err
	}
	// A search that is given up mustn't leave the index half built.
	ctx = context.WithoutCancel(ctx)
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := x.build(ctx, conn); err != nil {
		conn.Close()
		db.Close()
		// The pages are built in, so what failed fails again.
		x.err = err
		return nil, err
	}
	x.db, x.conn = db, conn
	return conn, nil
}

// reset lets go of a lost connection, so the next search builds the index
// again. x.mu is held.
func (x *Index) reset() {
	if x.conn != nil {
		x.conn.Close()
	}
	if x.db != nil {
		x.db.Close()
	}
	x.db, x.conn = nil, nil
}

// build makes the index on conn.
func (x *Index) build(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, `CREATE VIRTUAL TABLE docs USING fts5(title, heading, link UNINDEXED, body, tokenize = 'porter unicode61')`); err != nil {
		return fmt.Errorf("making the documentation's index: %w", err)
	}
	return x.fill(ctx, conn)
}

var (
	headingPattern = lazyregexp.New(`^(#{1,4})\s+(.+?)\s*#*$`)
	slugDrop       = lazyregexp.New(`[^a-z0-9 -]+`)
)

// fill indexes every page, section by section.
func (x *Index) fill(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO docs (title, heading, link, body) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	root := "src/content/docs"
	err = fs.WalkDir(x.pages, ".", func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		ext := path.Ext(p)
		if ext != ".md" && ext != ".mdx" {
			return nil
		}
		raw, err := fs.ReadFile(x.pages, p)
		if err != nil {
			return err
		}
		page := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(p, root), "/"), ext)
		if path.Base(page) == "index" {
			page = strings.TrimSuffix(page, "index")
		}
		for _, s := range sections(string(raw)) {
			link := Base + page
			if page != "" && !strings.HasSuffix(link, "/") {
				link += "/"
			}
			if s.anchor != "" {
				link += "#" + s.anchor
			}
			if _, err := stmt.ExecContext(ctx, s.title, s.heading, link, s.body); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

type section struct {
	title, heading, anchor, body string
}

// sections splits a page at its headings, with its front matter's title,
// into sections of text (plain).
func sections(page string) []section {
	title := ""
	body := page
	if strings.HasPrefix(page, "---\n") {
		if end := strings.Index(page[4:], "\n---"); end >= 0 {
			front := page[4 : 4+end]
			body = page[4+end+4:]
			for _, line := range strings.Split(front, "\n") {
				if v, ok := strings.CutPrefix(line, "title:"); ok {
					title = strings.Trim(strings.TrimSpace(v), `"'`)
				}
			}
		}
	}
	var out []section
	cur := section{title: title}
	var b strings.Builder
	inCode := false
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inCode = !inCode
		}
		if m := headingPattern.FindStringSubmatch(line); m != nil && !inCode && len(m[1]) >= 2 {
			cur.body = plain(b.String())
			if cur.body != "" || cur.heading != "" {
				out = append(out, cur)
			}
			b.Reset()
			heading := plainInline(m[2])
			cur = section{title: title, heading: heading, anchor: slug(heading)}
			continue
		}
		if strings.HasPrefix(line, "import ") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	cur.body = plain(b.String())
	if cur.body != "" || cur.heading != "" {
		out = append(out, cur)
	}
	return out
}

// slug is a heading's anchor, as the documentation site makes it.
func slug(heading string) string {
	s := strings.ToLower(heading)
	s = slugDrop.ReplaceAllString(s, "")
	return strings.ReplaceAll(strings.TrimSpace(s), " ", "-")
}

var queryWord = lazyregexp.New(`[\p{L}\p{N}]+`)

// Search returns the sections that match the words of a query, best
// first, at most limit of them.
func (x *Index) Search(ctx context.Context, query string, limit int) ([]DocHit, error) {
	words := queryWord.FindAllString(strings.ToLower(query), 12)
	if len(words) == 0 {
		return nil, nil
	}
	// Each word may match the start of a longer one; sections with every
	// word come first, as bm25 ranks them.
	terms := make([]string, len(words))
	for i, w := range words {
		terms[i] = `"` + w + `"*`
	}
	match := strings.Join(terms, " OR ")
	x.mu.Lock()
	defer x.mu.Unlock()
	for lost := false; ; lost = true {
		conn, err := x.connection(ctx)
		if err != nil {
			return nil, err
		}
		hits, err := search(ctx, conn, match, limit)
		if !lost && (errors.Is(err, sql.ErrConnDone) || errors.Is(err, driver.ErrBadConn)) {
			x.reset()
			continue
		}
		return hits, err
	}
}

// search runs a full-text query on the index.
func search(ctx context.Context, conn *sql.Conn, match string, limit int) ([]DocHit, error) {
	rows, err := conn.QueryContext(ctx, `SELECT title, heading, link, snippet(docs, 3, '', '', ' … ', 24) FROM docs WHERE docs MATCH ? ORDER BY bm25(docs, 5.0, 3.0, 0, 1.0) LIMIT ?`, match, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DocHit
	for rows.Next() {
		var title, heading string
		var h DocHit
		if err := rows.Scan(&title, &heading, &h.Link, &h.Snippet); err != nil {
			return nil, err
		}
		h.Title = title
		if heading != "" {
			h.Title += ": " + heading
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
