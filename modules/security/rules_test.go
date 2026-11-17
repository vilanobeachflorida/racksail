package security

import (
	"strings"
	"testing"
	"time"
)

// Each shell and back door is caught by the rule meant for it, and code
// that only looks a little like one isn't.
func TestRules(t *testing.T) {
	cases := []struct {
		name, file, content, rule string
	}{
		{"filesman", "x.php", `<?php $default_action = 'FilesMan'; @ini_set('error_log', NULL);`, "php.shell.filesman"},
		{"wso", "wp-content/uploads/a.php", "<?php\n// Web Shell by oRb\n$auth_pass = '';", "php.shell.wso"},
		{"c99", "c.php", `<?php function c99sh_surl() {}`, "php.shell.c99"},
		{"b374k", "b.php", `<?php $GLOBALS['module_to_load'] = array();`, "php.shell.b374k"},
		{"eval post", "e.php", `<?php @eval($_POST['cmd']);`, "php.eval.request"},
		{"eval decoded", "e.php", `<?php eval(base64_decode($_REQUEST["c"]));`, "php.eval.request"},
		{"system get", "s.php", `<?php system($_GET['c']);`, "php.exec.request"},
		{"dynamic call", "d.php", `<?php $_GET['f']($_POST['a']);`, "php.eval.dynamic"},
		{"preg e", "p.php", `<?php preg_replace("/.*/e", $_POST['code'], '');`, "php.preg.eval"},
		{"upload anywhere", "u.php", `<?php move_uploaded_file($_FILES['f']['tmp_name'], $_POST['to']);`, "php.upload.anywhere"},
		{"nested decode", "n.php", `<?php eval(gzinflate(base64_decode('80jNyclXCM8vyklRBAA=')));`, "php.obfuscated.eval"},
		{"image", "logo.gif", "GIF89a\x01\x00<?php system($_GET['c']); ?>", "php.exec.request"},
		{"png", "logo.png", "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR<?php echo 1; ?>", "php.hidden.image"},
		{"jpeg", "photo.jpg", "\xff\xd8\xff\xe0\x00\x10JFIF\x00<?PHP echo 1; ?>", "php.hidden.image"},
		{"gif87a", "old.gif", "GIF87a\x01\x00\x01\x00<?php echo 1; ?>", "php.hidden.image"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ScanContent(c.file, []byte(c.content))
			for _, m := range got {
				if m.Rule == c.rule {
					if m.Line < 1 {
						t.Errorf("line = %d", m.Line)
					}
					return
				}
			}
			t.Errorf("ScanContent = %+v, want %s", got, c.rule)
		})
	}

	clean := []struct{ name, file, content string }{
		{"wordpress", "index.php", "<?php\ndefine('WP_USE_THEMES', true);\nrequire __DIR__ . '/wp-blog-header.php';"},
		{"escaped output", "page.php", `<?php echo htmlspecialchars($_GET['q'], ENT_QUOTES);`},
		{"plain system", "cron.php", `<?php system('php artisan schedule:run');`},
		{"not php", "notes.txt", `eval($_POST['cmd']) is how shells start`},
		{"preg without e", "p.php", `<?php preg_replace('/\s+/', ' ', $_POST['name']);`},
	}
	for _, c := range clean {
		if got := ScanContent(c.file, []byte(c.content)); len(got) > 0 {
			t.Errorf("%s: ScanContent = %+v, want nothing", c.name, got)
		}
	}
}

func TestRulesAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Rules() {
		if seen[r.ID] || r.Title == "" || r.Severity.rank() > 2 {
			t.Errorf("rule %+v", r)
		}
		seen[r.ID] = true
	}
	if _, ok := ruleByID("php.shell.wso"); !ok {
		t.Error("ruleByID")
	}
}

func TestScannable(t *testing.T) {
	for _, c := range []struct {
		name string
		size int64
		want bool
	}{
		{"a.php", 100, true}, {"a.PHTML", 3 << 20, true}, {"a.php", 5 << 20, false}, {"logo.png", 10 << 10, true},
		{"video.mp4", 50 << 20, false}, {"empty.php", 0, false},
	} {
		if got := Scannable(c.name, c.size); got != c.want {
			t.Errorf("Scannable(%s, %d) = %v", c.name, c.size, got)
		}
	}
}

func TestWorst(t *testing.T) {
	got := worst([]Match{{Rule: "a", Severity: SeverityMedium}, {Rule: "b", Severity: SeverityCritical}, {Rule: "c", Severity: SeverityHigh}})
	if got.Rule != "b" || !got.Severity.blocks() || SeverityMedium.blocks() {
		t.Errorf("worst = %+v", got)
	}
}

func TestParseClamOutput(t *testing.T) {
	out := parseClamOutput([]byte("/srv/racksail/accounts/acme/sites/x.php: Php.Webshell.WSO FOUND\n" +
		"/srv/racksail/accounts/acme/a: Permission denied ERROR\n/srv/racksail/accounts/acme/b.php: OK\n"))
	if len(out.Hits) != 1 || out.Hits[0].Signature != "Php.Webshell.WSO" || out.Hits[0].Path != "/srv/racksail/accounts/acme/sites/x.php" {
		t.Errorf("hits = %+v", out.Hits)
	}
	if len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "Permission denied") {
		t.Errorf("errors = %+v", out.Errors)
	}
}

func TestParseClamVersion(t *testing.T) {
	v, sigs, at := parseClamVersion("ClamAV 1.4.3/27460/Tue Nov 10 08:23:01 2026\n")
	if v != "1.4.3" || sigs != "27460" || at == nil || !at.Equal(time.Date(2026, 11, 10, 8, 23, 1, 0, time.UTC)) {
		t.Errorf("= %q %q %v", v, sigs, at)
	}
	if v, sigs, at := parseClamVersion("ClamAV 1.4.3"); v != "1.4.3" || sigs != "" || at != nil {
		t.Errorf("without signatures = %q %q %v", v, sigs, at)
	}
}

func TestCompareFiles(t *testing.T) {
	before := []FileHash{
		{Path: "/etc/a", Type: "file", Mode: 0o644, SHA256: "1"},
		{Path: "/etc/b", Type: "file", Mode: 0o644, SHA256: "2"},
		{Path: "/etc/c", Type: "link", Target: "/x"},
		{Path: "/etc/d", Type: "file", Mode: 0o600, SHA256: "4"},
	}
	after := []FileHash{
		{Path: "/etc/a", Type: "file", Mode: 0o644, SHA256: "1"},
		{Path: "/etc/b", Type: "file", Mode: 0o4755, SHA256: "9", UID: 1000},
		{Path: "/etc/c", Type: "link", Target: "/y"},
		{Path: "/etc/e", Type: "file", Mode: 0o644, SHA256: "5"},
	}
	got := compareFiles(before, after)
	want := []struct {
		path, change, what string
	}{{"/etc/b", "changed", "contents,mode,owner"}, {"/etc/c", "changed", "target"}, {"/etc/d", "removed", ""}, {"/etc/e", "added", ""}}
	if len(got) != len(want) {
		t.Fatalf("changes = %+v", got)
	}
	for i, w := range want {
		if got[i].Path != w.path || got[i].Change != w.change || strings.Join(got[i].What, ",") != w.what {
			t.Errorf("change %d = %+v, want %+v", i, got[i], w)
		}
	}
	if !sameChanges(got, compareFiles(before, after)) || sameChanges(got, got[:2]) {
		t.Error("sameChanges")
	}
}

func TestDue(t *testing.T) {
	now := time.Date(2026, 11, 10, 5, 30, 0, 0, time.UTC)
	if got := ScheduleOff.due(time.Time{}, 3, now); !got.IsZero() {
		t.Errorf("off = %v", got)
	}
	if got := ScheduleHourly.due(now.Add(-30*time.Minute), 0, now); !got.Equal(now.Add(30 * time.Minute)) {
		t.Errorf("hourly = %v", got)
	}
	if got := ScheduleDaily.due(time.Time{}, 7, now); !got.Equal(time.Date(2026, 11, 10, 7, 0, 0, 0, time.UTC)) {
		t.Errorf("daily, first = %v", got)
	}
	if got := ScheduleDaily.due(time.Date(2026, 11, 10, 3, 0, 5, 0, time.UTC), 3, now); !got.Equal(time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("daily = %v", got)
	}
	if got := ScheduleWeekly.due(time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC), 3, now); !got.Equal(time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("weekly = %v", got)
	}
}
