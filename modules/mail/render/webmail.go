package render

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Webmail: Roundcube from Debian's packages, run by its own PHP as a site
// the mail module manages. Its configuration points it at Cyrus and
// Postfix on loopback; Racksail's plugin signs people in with the panel's
// webmail tokens and colors it like the panel.

// Where Roundcube lives on the server.
const (
	RoundcubeConfig = "/etc/roundcube/config.inc.php"
	RoundcubeRoot   = "/var/lib/roundcube/public_html"
	RoundcubePlugin = "/usr/share/roundcube/plugins/racksail/racksail.php"
	RoundcubeSQL    = "/usr/share/roundcube/SQL/sqlite.initial.sql"
	WebmailDB       = WebmailState + "/roundcube.db"
	WebmailPHPIni   = Generated + "/webmail/php.ini"
	// SSOField is the form field webmail takes a sign-in token in.
	SSOField = "racksail_token"
)

// Colors are the panel theme's colors webmail takes.
type Colors struct {
	// Brand is the primary color of buttons and selections, and OnBrand
	// the text on it; Link colors links.
	Brand, OnBrand, Link string
}

var colorPattern = lazyregexp.New(`^#[0-9a-fA-F]{3,8}$`)

// Webmail is what webmail's configuration depends on.
type Webmail struct {
	ProductName string
	Plugins     []string
	UploadMB    int
	SessionHrs  int
	// DESKey encrypts the passwords Roundcube keeps in sessions.
	DESKey string
	// Colors, when set, color webmail like the panel.
	Colors *Colors
}

// phpString quotes a string for PHP, single-quoted.
func phpString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// RoundcubeConfigFile renders config.inc.php.
func RoundcubeConfigFile(w Webmail) []byte {
	plugins := append([]string{"racksail"}, w.Plugins...)
	quoted := make([]string, len(plugins))
	for i, p := range plugins {
		quoted[i] = phpString(p)
	}
	name := w.ProductName
	if name == "" {
		name = "Webmail"
	}
	var b strings.Builder
	b.WriteString("<?php\n")
	b.WriteString(header("//"))
	b.WriteString("\n$config = [];\n")
	set := func(key, value string) { fmt.Fprintf(&b, "$config[%s] = %s;\n", phpString(key), value) }
	set("db_dsnw", phpString("sqlite:///"+WebmailDB+"?mode=0640"))
	set("imap_host", phpString("localhost:"+strings.TrimPrefix(mailauth.LocalIMAP, "127.0.0.1:")))
	set("imap_auth_type", phpString("PLAIN"))
	set("smtp_host", phpString("localhost:"+strings.TrimPrefix(LocalSubmission, "127.0.0.1:")))
	set("smtp_user", phpString("%u"))
	set("smtp_pass", phpString("%p"))
	set("smtp_auth_type", phpString("PLAIN"))
	set("product_name", phpString(name))
	set("des_key", phpString(w.DESKey))
	set("plugins", "["+strings.Join(quoted, ", ")+"]")
	set("skin", phpString("elastic"))
	set("temp_dir", phpString(WebmailState+"/temp/"))
	set("log_driver", phpString("syslog"))
	set("syslog_id", phpString("roundcube"))
	set("session_lifetime", strconv.Itoa(max(w.SessionHrs, 1)*60))
	set("enable_installer", "false")
	set("use_https", "true")
	set("login_lc", "2")
	set("username_domain_forced", "false")
	set("max_message_size", phpString(strconv.Itoa(max(w.UploadMB, 1))+"M"))
	set("mime_types", phpString("/etc/mime.types"))
	set("support_url", phpString(""))
	set("managesieve_host", phpString("localhost:"+strings.TrimPrefix(mailauth.LocalSieve, "127.0.0.1:")))
	set("managesieve_auth_type", phpString("PLAIN"))
	set("managesieve_usetls", "false")
	set("managesieve_script_name", phpString(SieveWebmail))
	set("managesieve_vacation", "0")
	set("managesieve_disabled_actions", "['list_sets', 'enable_disable_set', 'delete_set', 'new_set', 'download_set']")
	set("markasjunk_learning_driver", "null")
	if w.Colors != nil {
		set("racksail_css", phpString(WebmailCSS(*w.Colors)))
	}
	return []byte(b.String())
}

// WebmailCSS colors Roundcube's Elastic skin with the panel's colors.
// Colors that aren't hex colors are left out.
func WebmailCSS(c Colors) string {
	for _, v := range []*string{&c.Brand, &c.OnBrand, &c.Link} {
		if !colorPattern.MatchString(*v) {
			*v = ""
		}
	}
	var rules []string
	if c.Brand != "" {
		on := c.OnBrand
		if on == "" {
			on = "#ffffff"
		}
		rules = append(rules,
			fmt.Sprintf(".btn-primary,.button.mainaction,.mainaction,#login-form .button.mainaction{background-color:%s;border-color:%s;color:%s}", c.Brand, c.Brand, on),
			fmt.Sprintf(".listing li.selected,.listing tr.selected td,#layout-menu .selected a{border-color:%s}", c.Brand),
			fmt.Sprintf("#layout-menu a.compose,.compose-button{color:%s}", c.Brand),
			fmt.Sprintf(".custom-control-input:checked~.custom-control-label::before{background-color:%s;border-color:%s}", c.Brand, c.Brand))
	}
	if c.Link != "" {
		rules = append(rules, fmt.Sprintf("a,.link{color:%s}", c.Link))
	}
	return strings.Join(rules, "")
}

// RoundcubePluginFile renders Racksail's Roundcube plugin. It signs people
// in with a webmail token the panel gave them, which Cyrus and Postfix
// check through the mail service as the password, and adds the panel's
// colors.
func RoundcubePluginFile() []byte {
	return []byte("<?php\n" + header("//") + `
class racksail extends rcube_plugin
{
    public $task = '.*';
    private $sso = false;

    function init()
    {
        $this->add_hook('startup', [$this, 'startup']);
        $this->add_hook('authenticate', [$this, 'authenticate']);
        $this->add_hook('render_page', [$this, 'render_page']);
    }

    function startup($args)
    {
        if ($args['task'] == 'login' && !empty($_POST['` + SSOField + `'])) {
            $this->sso = true;
            $args['action'] = 'login';
        }
        return $args;
    }

    function authenticate($args)
    {
        if (!$this->sso) {
            return $args;
        }
        $token = (string) $_POST['` + SSOField + `'];
        $address = self::token_address($token);
        if ($address === null) {
            $args['abort'] = true;
            return $args;
        }
        $args['user'] = $address;
        $args['pass'] = $token;
        $args['cookiecheck'] = false;
        $args['valid'] = true;
        return $args;
    }

    // The token's address says whom to sign in; Cyrus checks the token
    // itself when Roundcube signs in with it.
    private static function token_address($token)
    {
        if (strpos($token, '` + mailauth.TokenPrefix + `') !== 0 || strlen($token) > 2048) {
            return null;
        }
        $parts = explode('.', substr($token, ` + strconv.Itoa(len(mailauth.TokenPrefix)) + `));
        if (count($parts) != 2) {
            return null;
        }
        $claims = json_decode(base64_decode(strtr($parts[0], '-_', '+/')), true);
        if (!is_array($claims) || empty($claims['a']) || !is_string($claims['a'])) {
            return null;
        }
        $address = strtolower($claims['a']);
        if (!filter_var($address, FILTER_VALIDATE_EMAIL)) {
            return null;
        }
        return $address;
    }

    function render_page($args)
    {
        $css = (string) $this->rc->config->get('racksail_css', '');
        if ($css !== '' && strpos($css, '<') === false) {
            $this->rc->output->add_header('<style>' . $css . '</style>');
        }
        return $args;
    }
}
`)
}

// WebmailPHPIniFile renders webmail's php.ini.
func WebmailPHPIniFile(w Webmail) []byte {
	upload := max(w.UploadMB, 1)
	paths := []string{"/usr/share/roundcube", "/var/lib/roundcube", "/etc/roundcube", WebmailState, "/usr/share/php", "/etc/mime.types", "/tmp"}
	return []byte(header(";") + fmt.Sprintf(`memory_limit = 128M
upload_max_filesize = %dM
post_max_size = %dM
max_execution_time = 120
max_input_time = 120
date.timezone = UTC
expose_php = Off
display_errors = Off
log_errors = On
error_log = syslog
open_basedir = "%s"
session.use_strict_mode = 1
session.cookie_httponly = 1
session.cookie_secure = 1
opcache.enable = 1
opcache.validate_timestamps = 1
; Its sandbox refuses the memory this compiler needs.
pcre.jit = 0
`, upload, upload+5, strings.Join(paths, ":")))
}

// SortedPlugins returns plugins in order, without duplicates.
func SortedPlugins(list []string) []string {
	out := slices.Clone(list)
	slices.Sort(out)
	return slices.Compact(out)
}
