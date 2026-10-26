package databases

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const mysqlSlowLog = `/opt/racksail/runtimes/mysql/8.4/bin/mysqld, Version: 8.4.6 (MySQL Community Server - GPL). started with:
Tcp port: 3306  Unix socket: /run/racksail-db/main/mysqld.sock
Time                 Id Command    Argument
# Time: 2026-10-18T09:15:02.123456Z
# User@Host: acme_shop[acme_shop] @ localhost []  Id:    12
# Query_time: 2.500000  Lock_time: 0.000100 Rows_sent: 1  Rows_examined: 50000
use acme_shop;
SET timestamp=1792314902;
SELECT * FROM orders WHERE customer_id = 42 ORDER BY created_at DESC LIMIT 10;
/opt/racksail/runtimes/mysql/8.4/bin/mysqld, Version: 8.4.6 (MySQL Community Server - GPL). started with:
Tcp port: 3306  Unix socket: /run/racksail-db/main/mysqld.sock
Time                 Id Command    Argument
# Time: 2026-10-18T09:16:00.000000Z
# User@Host: acme_shop[acme_shop] @ localhost []  Id:    12
# Query_time: 1.250000  Lock_time: 0.000000 Rows_sent: 1  Rows_examined: 48000
SET timestamp=1792314960;
SELECT *
  FROM orders
 WHERE customer_id = 7 ORDER BY created_at DESC LIMIT 10;
`

const mariadbSlowLog = `# Time: 261018  9:20:01
# User@Host: acme_blog[acme_blog] @ localhost []
# Thread_id: 31  Schema: acme_blog  QC_hit: No
# Query_time: 3.000123  Lock_time: 0.000050  Rows_sent: 0  Rows_examined: 120000
# Rows_affected: 0  Bytes_sent: 52
SET timestamp=1792315201;
SELECT COUNT(*) FROM wp_posts WHERE post_status = 'publish' AND post_date > '2026-01-01';
`

func TestParseSlowLog(t *testing.T) {
	entries := parseSlowLog([]byte(mysqlSlowLog))
	if len(entries) != 2 {
		t.Fatalf("entries: %+v", entries)
	}
	first, second := entries[0], entries[1]
	if first.Database != "acme_shop" || first.User != "acme_shop" || first.QueryMS != 2500 || first.RowsSent != 1 || first.RowsRead != 50000 ||
		!first.Time.Equal(time.Date(2026, 10, 18, 9, 15, 2, 123456000, time.UTC)) || first.Count != 1 {
		t.Errorf("the first entry: %+v", first)
	}
	if first.Query != "SELECT * FROM orders WHERE customer_id = 42 ORDER BY created_at DESC LIMIT 10;" {
		t.Errorf("the first query: %q", first.Query)
	}
	// The header the server wrote when it reopened the log isn't part of
	// any query, and the database carries over from the last use.
	if second.Database != "acme_shop" || second.QueryMS != 1250 || strings.Contains(second.Query, "Version") || !strings.HasPrefix(second.Query, "SELECT *\n  FROM orders") {
		t.Errorf("the second entry: %+v", second)
	}

	entries = parseSlowLog([]byte(mariadbSlowLog))
	if len(entries) != 1 {
		t.Fatalf("MariaDB's entries: %+v", entries)
	}
	if e := entries[0]; e.Database != "acme_blog" || e.User != "acme_blog" || e.RowsRead != 120000 || e.QueryMS < 3000 || e.QueryMS > 3001 ||
		!e.Time.Equal(time.Date(2026, 10, 18, 9, 20, 1, 0, time.UTC)) {
		t.Errorf("MariaDB's entry: %+v", e)
	}

	// Logs are bounded, however long their queries or many their entries.
	long := "# Query_time: 1.0  Lock_time: 0.0 Rows_sent: 0  Rows_examined: 0\nSELECT '" + strings.Repeat("é", 3*maxQueryLength) + "';\n"
	if entries := parseSlowLog([]byte(long)); len(entries) != 1 || len(entries[0].Query) > maxQueryLength || !utf8.ValidString(entries[0].Query) {
		t.Errorf("a long query wasn't cut to size: %d bytes", len(entries[0].Query))
	}
	many := strings.Repeat("# Query_time: 1.0  Lock_time: 0.0 Rows_sent: 0  Rows_examined: 0\nSELECT 1;\n", maxSlowEntries+10)
	if entries := parseSlowLog([]byte(many)); len(entries) != maxSlowEntries {
		t.Errorf("%d entries were kept", len(entries))
	}
	if entries := parseSlowLog([]byte("SELECT 1;\nnot a log\n")); len(entries) != 0 {
		t.Errorf("lines outside entries were read: %+v", entries)
	}
}

func TestFingerprint(t *testing.T) {
	for _, c := range []struct {
		query    string
		postgres bool
		want     string
	}{
		{"SELECT * FROM orders WHERE customer_id = 42 ORDER BY created_at DESC LIMIT 10;", false, "select * from orders where customer_id = ? order by created_at desc limit ?"},
		{"select *\n from orders\twhere customer_id=7 order by created_at desc limit 10", false, "select * from orders where customer_id=? order by created_at desc limit ?"},
		{"SELECT name FROM t WHERE id IN (1, 2, 3) AND kind = 'a'", false, "select name from t where id in (?+) and kind = ?"},
		{"INSERT INTO t (a, b) VALUES (1, 'x'), (2, 'y'), (3, 'z')", false, "insert into t (a, b) values (?+)"},
		{"SELECT '#1 -- not a comment' FROM t # a comment", false, "select ? from t"},
		{"SELECT a /* it's a comment */ FROM t WHERE b = \"it's a string\" -- done", false, "select a from t where b = ?"},
		{"SELECT a FROM t WHERE b = 'it''s' AND c = 'back\\'slash'", false, "select a from t where b = ? and c = ?"},
		{"SELECT x FROM t1 WHERE y = 0x1F AND z = -1.5e3", false, "select x from t1 where y = ? and z = ?"},
		{`SELECT "app_user"."id" FROM "app_user" WHERE "app_user"."email" = $1`, true, "select app_user.id from app_user where app_user.email = ?"},
		{"SELECT a # b FROM t WHERE c = 'back\\'", true, "select a # b from t where c = ?"},
	} {
		if got := fingerprint(c.query, c.postgres); got != c.want {
			t.Errorf("fingerprint(%q) = %q, want %q", c.query, got, c.want)
		}
	}
	if fingerprint("SELECT 1 FROM t WHERE a = 'x'", false) != fingerprint("select 2 from t where a = \"y\"", false) {
		t.Error("queries that differ in their values have different fingerprints")
	}
	if got := redact("SELECT * FROM users WHERE email = 'someone@example.com' AND id = 7", false); got != "SELECT * FROM users WHERE email = ? AND id = ?" {
		t.Errorf("the example keeps data: %q", got)
	}
	if id := digestID("acme_shop", "select ?"); len(id) != 16 || id == digestID("acme_blog", "select ?") {
		t.Errorf("digest IDs: %q", id)
	}
}

func TestMergeDigests(t *testing.T) {
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	entries := parseSlowLog([]byte(mysqlSlowLog))
	entries = append(entries, SlowEntry{Count: 1, QueryMS: 5000, Query: "SET NAMES utf8mb4", Database: "acme_shop"})
	digests := mergeDigests(nil, entries, false, 1000, now)
	if len(digests) != 1 {
		t.Fatalf("digests: %+v", digests)
	}
	d := digests[0]
	if d.Count != 2 || d.TotalMS != 3750 || d.MaxMS != 2500 || d.RowsRead != 98000 || d.RowsSent != 2 || d.Database != "acme_shop" ||
		!d.LastSeen.Equal(entries[1].Time) || !d.FirstSeen.Equal(entries[0].Time) || strings.Contains(d.Example, "42") {
		t.Errorf("the digest: %+v", d)
	}
	if !worthIndexing(d) {
		t.Error("a query that reads 49,000 rows to return one isn't worth an index")
	}
	// Reading the same log again adds to what was there; a week later the
	// kind of query is forgotten.
	again := mergeDigests(digests, entries[:1], false, 1000, now)
	if again[0].Count != 3 || again[0].TotalMS != 6250 {
		t.Errorf("adding to the digest: %+v", again[0])
	}
	if later := mergeDigests(again, nil, false, 1000, now.Add(8*24*time.Hour)); len(later) != 0 {
		t.Errorf("a week-old digest is kept: %+v", later)
	}

	// PostgreSQL's totals replace a digest's, and kinds of statements
	// fast on average and at worst aren't slow.
	pg := []SlowEntry{
		{Count: 10, QueryMS: 5000, MaxMS: 900, Query: "SELECT * FROM t WHERE a = $1", Database: "acme_stats"},
		{Count: 4, QueryMS: 8000, MaxMS: 3000, Query: "SELECT * FROM t WHERE b = $1", Database: "acme_stats"},
	}
	digests = mergeDigests(nil, pg, true, 1000, now)
	if len(digests) != 1 || digests[0].Count != 4 || digests[0].TotalMS != 8000 {
		t.Fatalf("PostgreSQL's digests: %+v", digests)
	}
	pg[1].Count, pg[1].QueryMS = 6, 11000
	if digests = mergeDigests(digests, pg[1:], true, 1000, now); digests[0].Count != 6 || digests[0].TotalMS != 11000 || digests[0].MaxMS != 3000 {
		t.Errorf("PostgreSQL's totals didn't replace the digest's: %+v", digests[0])
	}
	if !worthIndexing(digests[0]) {
		t.Error("a statement taking almost two seconds on average isn't worth looking at")
	}

	// The slowest in all come first, and only the slowest fifty are kept.
	var lots []SlowEntry
	for i := range maxDigests + 5 {
		lots = append(lots, SlowEntry{Count: 1, QueryMS: float64(1000 + i), Query: "SELECT * FROM t" + strings.Repeat("x", i+1) + " WHERE a = 1"})
	}
	digests = mergeDigests(nil, lots, false, 1000, now)
	if len(digests) != maxDigests || digests[0].TotalMS != float64(1000+maxDigests+4) ||
		!slices.IsSortedFunc(digests, func(a, b SlowQueryDigest) int { return int(b.TotalMS - a.TotalMS) }) {
		t.Errorf("%d digests, the first taking %v", len(digests), digests[0].TotalMS)
	}
}

func TestIndexSuggestions(t *testing.T) {
	orders := TableSchema{Name: "orders", Columns: []string{"id", "customer_id", "status", "created_at", "total"}, Indexes: [][]string{{"id"}}}
	for _, c := range []struct {
		query    string
		postgres bool
		table    TableSchema
		want     string
	}{
		{"SELECT * FROM orders WHERE customer_id = 42 ORDER BY created_at DESC LIMIT 10", false, orders,
			"CREATE INDEX `idx_orders_customer_id_created_at` ON `orders` (`customer_id`, `created_at`);"},
		{"SELECT id FROM orders WHERE status = 'paid' AND created_at > '2026-01-01' ORDER BY total", false, orders,
			"CREATE INDEX `idx_orders_status_created_at` ON `orders` (`status`, `created_at`);"},
		{"UPDATE `shop`.`orders` SET total = 1 WHERE `orders`.`status` IN ('a', 'b')", false, orders,
			"CREATE INDEX `idx_orders_status` ON `orders` (`status`);"},
		{`SELECT "orders"."id" FROM "orders" WHERE "orders"."customer_id" = $1 AND "orders"."status" = $2`, true, orders,
			`CREATE INDEX "idx_orders_customer_id_status" ON "orders" ("customer_id", "status");`},
		// An index that starts with the columns serves the query already.
		{"SELECT * FROM orders WHERE status = 1 AND customer_id = 2", false,
			TableSchema{Name: "orders", Columns: orders.Columns, Indexes: [][]string{{"customer_id", "status", "created_at"}}}, ""},
		// Columns the table doesn't have mean the query was misread.
		{"SELECT * FROM orders WHERE coupon = 'x'", false, orders, ""},
		// Joins and subqueries aren't read.
		{"SELECT * FROM orders o JOIN customers c ON c.id = o.customer_id WHERE o.status = 'x'", false, orders, ""},
		{"SELECT * FROM orders WHERE customer_id IN (SELECT id FROM customers WHERE vip = 1)", false, orders, ""},
		{"INSERT INTO orders (status) VALUES ('x')", false, orders, ""},
	} {
		fp := fingerprint(c.query, c.postgres)
		got := ""
		if shape, ok := shapeOf(fp); ok {
			if shape.Table != c.table.Name && c.want != "" {
				t.Errorf("%q is on the table %q", fp, shape.Table)
			}
			engineID := engineMySQL
			if c.postgres {
				engineID = enginePostgreSQL
			}
			got, _ = suggestIndex(engineID, shape, c.table)
		}
		if got != c.want {
			t.Errorf("for %q suggested %q, want %q", fp, got, c.want)
		}
	}
	if worthIndexing(SlowQueryDigest{Count: 2, RowsRead: 2000, RowsSent: 1000}) {
		t.Error("a query that returns most of what it reads is worth an index")
	}
}

// FuzzParseSlowLog feeds the parser what a server's users could get into
// its log: it must never fail, and what it keeps stays bounded.
func FuzzParseSlowLog(f *testing.F) {
	f.Add([]byte(mysqlSlowLog))
	f.Add([]byte(mariadbSlowLog))
	f.Add([]byte("# Time: 9999-99-99T99:99:99Z\n# Query_time: 1e999  Lock_time: 0 Rows_sent: 99999999999999999999  Rows_examined: 1\nuse `x`;\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		entries := parseSlowLog(data)
		if len(entries) > maxSlowEntries {
			t.Fatalf("%d entries", len(entries))
		}
		for _, e := range entries {
			if len(e.Query) > maxQueryLength || e.Query == "" {
				t.Fatalf("a query of %d bytes", len(e.Query))
			}
			fp := fingerprint(e.Query, false)
			if len(fp) > 2000 {
				t.Fatalf("a fingerprint of %d bytes", len(fp))
			}
		}
	})
}

// FuzzFingerprint checks fingerprints and examples stay bounded and keep
// text valid.
func FuzzFingerprint(f *testing.F) {
	for _, q := range []string{"SELECT 1", "select 'a''b' -- c", `SELECT "x" FROM "y" WHERE z = $1`, "/* unterminated", "'unterminated", "VALUES (1),(2)"} {
		f.Add(q, false)
		f.Add(q, true)
	}
	f.Fuzz(func(t *testing.T, query string, postgres bool) {
		fp, ex := fingerprint(query, postgres), redact(query, postgres)
		if len(fp) > 2000 || len(ex) > 1000 {
			t.Fatalf("%d and %d bytes", len(fp), len(ex))
		}
		if utf8.ValidString(query) && (!utf8.ValidString(fp) || !utf8.ValidString(ex)) {
			t.Fatalf("invalid text from %q: %q, %q", query, fp, ex)
		}
		if shape, ok := shapeOf(fp); ok && shape.Table == "" {
			t.Fatalf("a shape without a table from %q", fp)
		}
	})
}
