package databases

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// SlowEntry is one slow query a server recorded, or for PostgreSQL the
// totals of one kind of statement.
type SlowEntry struct {
	Time     time.Time `json:"time,omitzero" doc:"When it ran"`
	Database string    `json:"database,omitempty" doc:"The database it ran in"`
	User     string    `json:"user,omitempty" doc:"The user who ran it"`
	// Count is one for a logged query, and how often it ran for a total.
	Count    int64   `json:"count,omitempty" doc:"How many runs the entry covers"`
	QueryMS  float64 `json:"queryMs" doc:"How long it took, in milliseconds; in all, for totals"`
	MaxMS    float64 `json:"maxMs,omitempty" doc:"Its slowest run, in milliseconds"`
	RowsSent int64   `json:"rowsSent,omitempty" doc:"Rows it returned"`
	RowsRead int64   `json:"rowsRead,omitempty" doc:"Rows it read, or for PostgreSQL the blocks"`
	Query    string  `json:"query" doc:"The query"`
}

// Slow query logs are written by the server from what its users sent, so
// the parser takes nothing on trust: entries, lines and queries are
// bounded, and anything it doesn't recognize is skipped.
const (
	maxSlowEntries = 2000
	maxQueryLength = 8 << 10
)

var (
	slowTimeISO     = regexp.MustCompile(`^# Time: (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})?)`)
	slowTimeMariaDB = regexp.MustCompile(`^# Time: (\d{6})\s+(\d{1,2}:\d{2}:\d{2})`)
	slowUserHost    = regexp.MustCompile(`^# User@Host: ([^\[\s]*)\[([^\]]*)\]`)
	slowSchema      = regexp.MustCompile(`Schema: ([A-Za-z0-9_$]+)`)
	slowStats       = regexp.MustCompile(`Query_time: ([0-9.]+)\s+Lock_time: [0-9.]+\s+Rows_sent: (\d+)\s+Rows_examined: (\d+)`)
	useStatement    = regexp.MustCompile("(?i)^use `?([A-Za-z0-9_$]+)`?;$")
	// slowLogHeader starts the lines a server writes when it opens a log,
	// wherever its binary is.
	slowLogHeader = regexp.MustCompile(`^/\S+, Version: .*started with:$|^Tcp port: |^Time  `)
)

// parseSlowLog reads entries of a MySQL or MariaDB slow query log.
func parseSlowLog(data []byte) []SlowEntry {
	entries := []SlowEntry{}
	var cur *SlowEntry
	var query strings.Builder
	database := ""
	flush := func() {
		if cur == nil {
			return
		}
		q := strings.TrimSpace(query.String())
		if q != "" && len(entries) < maxSlowEntries {
			cur.Query = clip(q, maxQueryLength)
			if cur.Database == "" {
				cur.Database = database
			}
			entries = append(entries, *cur)
		}
		cur = nil
		query.Reset()
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	headers := false
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "# ") {
			if !headers {
				flush()
				cur = &SlowEntry{Count: 1}
				headers = true
			}
			switch {
			case slowTimeISO.MatchString(line):
				if t, err := time.Parse(time.RFC3339Nano, slowTimeISO.FindStringSubmatch(line)[1]); err == nil {
					cur.Time = t.UTC()
				}
			case slowTimeMariaDB.MatchString(line):
				m := slowTimeMariaDB.FindStringSubmatch(line)
				if t, err := time.Parse("060102 15:04:05", m[1]+" "+m[2]); err == nil {
					cur.Time = t.UTC()
				}
			case slowUserHost.MatchString(line):
				cur.User = slowUserHost.FindStringSubmatch(line)[1]
			}
			if m := slowSchema.FindStringSubmatch(line); m != nil {
				cur.Database = m[1]
			}
			if m := slowStats.FindStringSubmatch(line); m != nil {
				secs, _ := strconv.ParseFloat(m[1], 64)
				cur.QueryMS = secs * 1000
				cur.MaxMS = cur.QueryMS
				cur.RowsSent, _ = strconv.ParseInt(m[2], 10, 64)
				cur.RowsRead, _ = strconv.ParseInt(m[3], 10, 64)
			}
			continue
		}
		headers = false
		if cur == nil {
			continue
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "SET timestamp="):
			if ts, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(trimmed, "SET timestamp="), ";"), 10, 64); err == nil && cur.Time.IsZero() {
				cur.Time = time.Unix(ts, 0).UTC()
			}
		case useStatement.MatchString(trimmed):
			database = useStatement.FindStringSubmatch(trimmed)[1]
			cur.Database = database
		case slowLogHeader.MatchString(line):
			// The header a server writes when it opens a new log.
		default:
			if query.Len() < maxQueryLength {
				query.WriteString(line)
				query.WriteByte('\n')
			}
		}
	}
	flush()
	return entries
}

var (
	// Strings and comments are found in one pass, so a quote in a comment
	// or a comment marker in a string is read for what it is. MySQL quotes
	// strings in double quotes too and starts comments with #; PostgreSQL
	// names things in double quotes, and its strings take no backslashes.
	fpTokensMySQL    = regexp.MustCompile(`(?s)'(?:[^'\\]|\\.|'')*'|"(?:[^"\\]|\\.|"")*"|/\*.*?\*/|--[^\n]*|#[^\n]*`)
	fpTokensPostgres = regexp.MustCompile(`(?s)'(?:[^']|'')*'|"(?:[^"]|"")*"|/\*.*?\*/|--[^\n]*`)
	fpNumbers        = regexp.MustCompile(`-?\b\d+(?:\.\d+)?(?:e[+-]?\d+)?\b|\b0x[0-9a-f]+\b`)
	fpParams         = regexp.MustCompile(`\$\d+`)
	fpLists          = regexp.MustCompile(`\(\s*\?(?:\s*,\s*\?)*\s*\)`)
	fpValues         = regexp.MustCompile(`(?i)values\s*\(\?\+?\)(?:\s*,\s*\(\?\+?\))*`)
	fpWhitespace     = regexp.MustCompile(`\s+`)
)

// withoutValues replaces a query's strings with question marks and its
// comments with spaces. PostgreSQL's quoted names keep what they quote.
func withoutValues(query string, postgres bool) string {
	tokens := fpTokensMySQL
	if postgres {
		tokens = fpTokensPostgres
	}
	return tokens.ReplaceAllStringFunc(query, func(t string) string {
		switch {
		case t[0] == '"' && postgres:
			return strings.ReplaceAll(t[1:len(t)-1], `""`, `"`)
		case t[0] == '\'' || t[0] == '"':
			return "?"
		}
		return " "
	})
}

// fingerprint reduces a query to its kind: comments go, values become
// question marks, lists of them one, and spacing and case are made even,
// so queries that differ only in their values read the same.
func fingerprint(query string, postgres bool) string {
	q := strings.ToLower(withoutValues(query, postgres))
	q = fpParams.ReplaceAllString(q, "?")
	q = fpNumbers.ReplaceAllString(q, "?")
	q = fpWhitespace.ReplaceAllString(q, " ")
	q = fpLists.ReplaceAllString(q, "(?+)")
	q = fpValues.ReplaceAllString(q, "values (?+)")
	return clip(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(q), ";")), 2000)
}

// redact replaces a query's values, for an example that shows no data.
func redact(query string, postgres bool) string {
	q := withoutValues(query, postgres)
	q = fpNumbers.ReplaceAllString(q, "?")
	return clip(strings.TrimSpace(fpWhitespace.ReplaceAllString(q, " ")), 1000)
}

// clip shortens s to at most n bytes, without cutting a character in two.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// digestID names a kind of query.
func digestID(database, fp string) string {
	sum := sha256.Sum256([]byte(database + "\x00" + fp))
	return hex.EncodeToString(sum[:8])
}

// Digests keep a week of slow queries, and the slowest fifty kinds.
const (
	digestWindow = 7 * 24 * time.Hour
	maxDigests   = 50
)

// mergeDigests adds what a read found to a server's digests, keeps the
// last week's and returns the slowest, slowest in all first. PostgreSQL
// keeps totals, which replace a digest's figures rather than add to them.
func mergeDigests(current []SlowQueryDigest, entries []SlowEntry, postgres bool, thresholdMS int, now time.Time) []SlowQueryDigest {
	by := map[string]*SlowQueryDigest{}
	for i := range current {
		d := current[i]
		by[d.ID] = &d
	}
	for _, e := range entries {
		if strings.HasPrefix(strings.TrimSpace(strings.ToLower(e.Query)), "set ") || e.Query == "" {
			continue
		}
		if postgres && e.Count > 0 && e.MaxMS < float64(thresholdMS) && e.QueryMS/float64(e.Count) < float64(thresholdMS) {
			continue
		}
		fp := fingerprint(e.Query, postgres)
		id := digestID(e.Database, fp)
		when := e.Time
		if when.IsZero() {
			when = now
		}
		d, ok := by[id]
		if !ok {
			d = &SlowQueryDigest{ID: id, Fingerprint: fp, Example: redact(e.Query, postgres), Database: e.Database, User: e.User, FirstSeen: when}
			by[id] = d
		}
		count := e.Count
		if count == 0 {
			count = 1
		}
		if postgres {
			if count == d.Count && e.QueryMS == d.TotalMS {
				continue
			}
			d.Count, d.TotalMS, d.RowsSent, d.RowsRead = count, e.QueryMS, e.RowsSent, e.RowsRead
			d.MaxMS = max(e.MaxMS, d.MaxMS)
		} else {
			d.Count += count
			d.TotalMS += e.QueryMS
			d.MaxMS = max(d.MaxMS, e.MaxMS, e.QueryMS)
			d.RowsSent += e.RowsSent
			d.RowsRead += e.RowsRead
		}
		if when.After(d.LastSeen) {
			d.LastSeen = when
		}
		if e.User != "" {
			d.User = e.User
		}
	}
	out := make([]SlowQueryDigest, 0, len(by))
	for _, d := range by {
		if now.Sub(d.LastSeen) <= digestWindow {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalMS != out[j].TotalMS {
			return out[i].TotalMS > out[j].TotalMS
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > maxDigests {
		out = out[:maxDigests]
	}
	return out
}

// queryShape is what an index could help with in a query on one table: the
// columns it compares for equality, those it compares by range, and those
// it sorts by.
type queryShape struct {
	Table string
	Equal []string
	Range []string
	Order []string
}

var (
	shapeFrom    = regexp.MustCompile("(?:from|update|delete from)\\s+`?(?:[a-z0-9_$]+`?\\.`?)?([a-z0-9_$]+)`?(?:\\s+(?:as\\s+)?([a-z][a-z0-9_]*))?")
	shapeJoin    = regexp.MustCompile(`\bjoin\b`)
	shapeWhere   = regexp.MustCompile(`\bwhere\b(.*?)(?:\bgroup by\b|\border by\b|\blimit\b|\bfor update\b|$)`)
	shapeOrder   = regexp.MustCompile(`\border by\b(.*?)(?:\blimit\b|\bfor update\b|$)`)
	shapeEqual   = regexp.MustCompile("`?(?:[a-z][a-z0-9_]*`?\\.`?)?([a-z][a-z0-9_]*)`?\\s*(?:=|<=>|\\bin\\b|\\bis\\b)\\s*(?:\\?|\\(\\?|null)")
	shapeRange   = regexp.MustCompile("`?(?:[a-z][a-z0-9_]*`?\\.`?)?([a-z][a-z0-9_]*)`?\\s*(?:<|>|<=|>=|\\bbetween\\b|\\blike\\b)\\s*\\?")
	shapeOrderBy = regexp.MustCompile("^`?(?:[a-z][a-z0-9_]*`?\\.`?)?([a-z][a-z0-9_]*)`?(?:\\s+(?:asc|desc))?$")
	notIndexable = []string{"and", "or", "not", "null", "is", "in", "like", "between", "select", "where", "set"}
)

// shapeOf finds what an index could help with in a fingerprinted query on
// a single table. Queries on several tables, or that aren't reads, updates
// or deletes with conditions, have no shape.
func shapeOf(fp string) (queryShape, bool) {
	if !(strings.HasPrefix(fp, "select ") || strings.HasPrefix(fp, "update ") || strings.HasPrefix(fp, "delete ")) || shapeJoin.MatchString(fp) {
		return queryShape{}, false
	}
	from := shapeFrom.FindStringSubmatch(fp)
	if from == nil || strings.Contains(fp, "( select") || strings.Contains(fp, "(select") {
		return queryShape{}, false
	}
	shape := queryShape{Table: from[1]}
	if m := shapeWhere.FindStringSubmatch(fp); m != nil {
		where := m[1]
		for _, c := range shapeEqual.FindAllStringSubmatch(where, -1) {
			if !slices.Contains(notIndexable, c[1]) && !slices.Contains(shape.Equal, c[1]) {
				shape.Equal = append(shape.Equal, c[1])
			}
		}
		for _, c := range shapeRange.FindAllStringSubmatch(where, -1) {
			if !slices.Contains(notIndexable, c[1]) && !slices.Contains(shape.Equal, c[1]) && !slices.Contains(shape.Range, c[1]) {
				shape.Range = append(shape.Range, c[1])
			}
		}
	}
	if m := shapeOrder.FindStringSubmatch(fp); m != nil {
		for _, part := range strings.Split(m[1], ",") {
			if c := shapeOrderBy.FindStringSubmatch(strings.TrimSpace(part)); c != nil {
				shape.Order = append(shape.Order, c[1])
			}
		}
	}
	if len(shape.Equal) == 0 && len(shape.Range) == 0 && len(shape.Order) == 0 {
		return queryShape{}, false
	}
	return shape, true
}

// suggestIndex returns the index that would serve a query's shape on a
// table, unless one of the table's indexes already starts with what it
// needs: the equality columns first, then the first range column, or the
// sort columns when there is no range. Columns the table doesn't have
// mean the shape was misread, and no index is suggested.
func suggestIndex(engineID string, shape queryShape, table TableSchema) (string, bool) {
	rest := shape.Order
	if len(shape.Range) > 0 {
		rest = shape.Range[:1]
	}
	cols := append(slices.Clone(shape.Equal), rest...)
	if len(cols) > 4 {
		cols = cols[:4]
	}
	if len(cols) == 0 {
		return "", false
	}
	for _, c := range cols {
		if !slices.Contains(table.Columns, c) {
			return "", false
		}
	}
	equal := min(len(shape.Equal), len(cols))
	for _, ix := range table.Indexes {
		if covers(ix, cols[:equal], cols[equal:]) {
			return "", false
		}
	}
	name := "idx_" + table.Name + "_" + strings.Join(cols, "_")
	if len(name) > 60 {
		name = name[:60]
	}
	quote := func(s string) string { return "`" + s + "`" }
	if engineID == enginePostgreSQL {
		quote = pgIdent
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quote(c)
	}
	return "CREATE INDEX " + quote(name) + " ON " + quote(table.Name) + " (" + strings.Join(quoted, ", ") + ");", true
}

// covers reports whether an index starts with the equality columns, in any
// order, and goes on with the others in theirs, which serves the query as
// well as the index suggestIndex would make.
func covers(index, equal, rest []string) bool {
	if len(index) < len(equal)+len(rest) {
		return false
	}
	have := slices.Clone(index[:len(equal)])
	want := slices.Clone(equal)
	slices.Sort(have)
	slices.Sort(want)
	return slices.Equal(have, want) && slices.Equal(index[len(equal):len(equal)+len(rest)], rest)
}

// worthIndexing reports whether a digest read enough rows for what it
// returned that an index would pay off.
func worthIndexing(d SlowQueryDigest) bool {
	if d.Count == 0 {
		return false
	}
	if d.RowsRead == 0 {
		// PostgreSQL's totals count blocks, not rows; a slow kind of
		// statement is worth looking at by its time alone.
		return d.AvgMS() >= defaultSlowQueryMS/4
	}
	perRun := d.RowsRead / d.Count
	return perRun >= 1000 && d.RowsRead >= 100*max(d.RowsSent, 1)
}
