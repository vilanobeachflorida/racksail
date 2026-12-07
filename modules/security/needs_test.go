package security

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
)

// needsHold reports whether text holds what a rule needs, as ScanContent
// finds it.
func needsHold(r Rule, text []byte) bool {
	n := needles()
	found := make([]bool, n.count)
	n.find(text, found)
	return r.needs.holds(found)
}

// samples are files the rules match and files they don't, in every case.
var samples = []string{
	`<?php $default_action = 'FilesMan'; @ini_set('error_log', NULL);`,
	"<?php\n// Web Shell by oRb\n$auth_pass = '';",
	`<?php $auth_pass = "63a9f0ea7bb98050796b649e85481845"; $color = "#df5";`,
	`<?php function WSOex($in) {}`,
	`<?php function c99sh_surl() {} C99SHELL`,
	`<?php $GLOBALS['module_to_load'] = array();`,
	`<?php @EVAL($_POST['cmd']);`,
	`<?php eval(base64_decode($_REQUEST["c"]));`,
	`<?php System ( $_GET['c'] );`,
	`<?php passthru(getallheaders()['X']);`,
	`<?php shell_exec(file_get_contents('php://input'));`,
	`<?php exec($_SERVER['HTTP_X_CMD']);`,
	`<?php $_GET['f']($_POST['a']);`,
	`<?php preg_replace("/.*/e", $_POST['code'], '');`,
	`<?php $f = create_function('', $_COOKIE['c']);`,
	`<?php move_uploaded_file($_FILES['f']['tmp_name'], $_POST['to']);`,
	`<?php file_put_contents($_GET['n'], $_POST['d']);`,
	`<?php eval(gzinflate(base64_decode('80jNyclXCM8vyklRBAA=')));`,
	`<?php eval(base64_decode('` + strings.Repeat("QUJD", 300) + `'));`,
	`<?php $f = chr(115).chr(121).chr(115).chr(116).chr(101).chr(109).chr(40).chr(41).chr(59);`,
	`<?php $k = str_replace("x", "", "axsxxsxexrxxt"); $f = $k('', $_POST['a'],);`,
	`<?php str_replace('ab', '', 'abcdefghijklmnopqrstuvwxyz'); $x = $y('', $z);`,
	`<?php if (md5($_POST['pass']) === '5f4dcc3b5aa765d61d8327deb882cf99') { }`,
	`<?php // IndoXploit, Indonesian Code Party`,
	`<?php $__ALFA_SHELL = 1; // ~ ALFA TEaM`,
	`<?php // PhpSpy by Security Angel Team`,
	`<?php r57shell(); $_POST['r57'];`,
	`<?php echo htmlspecialchars($_GET['q'], ENT_QUOTES);`,
	`<?php system('php artisan schedule:run');`,
	`<?php $stmt->execute(); $x = $_SERVER['REQUEST_URI'];`,
	`<?php preg_replace('/\s+/', ' ', $_POST['name']);`,
}

// What a rule needs holds for every file its expression matches; the
// rules would otherwise miss shells the expressions catch.
func TestNeedsHoldWhereRulesMatch(t *testing.T) {
	matched := map[string]bool{}
	for _, s := range samples {
		text := []byte(s)
		low := lowerASCII(nil, text)
		for _, r := range rules {
			if r.re == nil || !r.re.Match(low) {
				continue
			}
			matched[r.ID] = true
			if !needsHold(r, text) {
				t.Errorf("%s matches %q, but its needs %s don't hold", r.ID, s, r.needs.describe())
			}
		}
	}
	for _, r := range rules {
		if r.re != nil && !matched[r.ID] {
			t.Errorf("no sample matches %s", r.ID)
		}
	}
}

// Each rule's expression, over lowered content, matches where its
// pattern matches the content as it is.
func TestLoweredExpressionsMatchAsPatterns(t *testing.T) {
	patterns := map[string]*regexp.Regexp{}
	for _, r := range rules {
		if r.re != nil {
			patterns[r.ID] = nil
		}
	}
	for _, s := range samples {
		for _, variant := range []string{s, strings.ToUpper(s), strings.ToLower(s)} {
			got := map[string]bool{}
			for _, m := range ScanContent("x.php", []byte(variant)) {
				got[m.Rule] = true
			}
			low := lowerASCII(nil, []byte(variant))
			for _, r := range rules {
				if r.re == nil {
					continue
				}
				if want := r.re.Match(low); got[r.ID] != want {
					t.Errorf("%s on %q: ScanContent says %v, the expression %v", r.ID, variant, got[r.ID], want)
				}
			}
		}
	}
}

func TestNeedOf(t *testing.T) {
	for _, c := range []struct{ pattern, want string }{
		{`(?i)abc`, `"abc"`},
		{`(?i)ab`, `true`},
		{`(?i)foo|bar`, `("bar" | "foo")`},
		{`(?i)\$_(?:GET|POST)\[`, `("$_get[" | "$_post[")`},
		{`(?i)eval\s*\(\s*\$_POST`, `("eval" & "$_post")`},
		{`(?i)a.*b`, `true`},
		{`(?i)(?:chr\(\d+\)\.){8,}`, `"chr("`},
		{`(?i)x*yz`, `true`},
		{`(?i)wso|function\s+wsoex`, `(("wso" | ("function" & "wsoex")) & ("function" | "wso") & ("wso" | "wsoex"))`},
	} {
		tree, err := syntax.Parse(c.pattern, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		if err := lowerPattern(tree); err != nil {
			t.Fatal(err)
		}
		if got := needOf(tree).cond().describe(); got != c.want {
			t.Errorf("needs of %s = %s, want %s", c.pattern, got, c.want)
		}
	}
	tree, _ := syntax.Parse(`(?i)ü`, syntax.Perl)
	if lowerPattern(tree) == nil {
		t.Error("a literal beyond ASCII is accepted")
	}
}

func TestAutomaton(t *testing.T) {
	strs := []string{"he", "she", "his", "hers", "$_get["}
	a := newAutomaton(strs)
	for _, c := range []struct {
		text string
		want []bool
	}{
		{"USHERS", []bool{true, true, false, true, false}},
		{"this", []bool{false, false, true, false, false}},
		{"x = $_GET['a']", []bool{false, false, false, false, true}},
		{"nothing", []bool{false, false, false, false, false}},
		{"", []bool{false, false, false, false, false}},
	} {
		found := make([]bool, a.count)
		a.find([]byte(c.text), found)
		for i := range strs {
			if found[i] != c.want[i] {
				t.Errorf("%q holds %q: %v, want %v", c.text, strs[i], found[i], c.want[i])
			}
		}
	}
}

// FuzzNeeds checks that what a rule needs holds wherever its expression
// matches, on any content.
func FuzzNeeds(f *testing.F) {
	for _, s := range samples {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		low := lowerASCII(nil, text)
		for _, r := range rules {
			if r.re != nil && r.re.Match(low) && !needsHold(r, text) {
				t.Errorf("%s matches %q, but its needs %s don't hold", r.ID, text, r.needs.describe())
			}
		}
	})
}
