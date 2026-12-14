package ai

import (
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// The answers of the tools that hand out credentials keep them from the
// model, wherever in the answer they are: the join command that repeats a
// server's join token, the mesh's sign-up command with its key, a VPN
// peer's configuration and its QR code, and the link that signs in to
// Adminer.
func TestRedactorKeepsCredentialsOfAnswers(t *testing.T) {
	const (
		joinToken = "7d147fd6c391f1a3bb91288990f84c33e8eb0c558bdf7c37fdff9247fa54796b"
		meshKey   = "hskey-auth-sim000000001-02e4bc8131ab0c2030c783955850b8cb92c3b7a01f9d15aefda8ecb9193c43af"
		private   = "eOJQ41cuK19fpoVJa+r8rJxeDmAQEuC8aYq/rh7q51g="
		preshared = "nYHgRj9Kv5+6YpM2X4A++i4nnp46+S7LpNVYQ8oDhiA="
		public    = "q4hyBktuF/QwHGYhtX+fjElrkAPQUcAlMnEOK1w7Ww8="
		qr        = "iVBORw0KGgoAAAANSUhEUgAAAWgAAAFoEAAAAAAPHuJKAAAT30lEQVR4nOyawW5rOQxDycH7"
		ticket    = "V9o2RgtdYMXu5LxSn2bn58gM4ETIO68eCXmF7vWsdWU"
		invite    = "rsi_k3Jw9xQ2bV7mN4pL8sT1yU6cR0aE5dF3gH9jK2lZ4qX"
		apiToken  = "rsk_Zx8Cv7Bn6Mq5Wr4Et3Yu2Io1Pa0Sd9Fg8Hj7Kl6Lm5N"
	)
	for name, c := range map[string]struct {
		answer  string
		secrets []string
		kept    []string
	}{
		"a server's join token": {
			answer: `{"server":"srv_01m8t855pjf6es79nvnhy0jnyb","token":"` + joinToken + `","hub":"10.0.0.2:7443",` +
				`"fingerprint":"b30d85749a2650a0f420e5ece0bc4547c7c36f1635fe5e0fe4e9ce25313e0f5f",` +
				`"command":"sudo racksail agent join 10.0.0.2:7443 ` + joinToken + ` --fingerprint b30d85749a2650a0f420e5ece0bc4547c7c36f1635fe5e0fe4e9ce25313e0f5f"}`,
			secrets: []string{joinToken},
			kept:    []string{"sudo racksail agent join 10.0.0.2:7443 [secret-", "--fingerprint b30d85749a"},
		},
		"a mesh key": {
			answer: `{"key":{"id":1,"prefix":"hskey-auth-sim000000001","reusable":true,"key":"` + meshKey + `"},` +
				`"command":"tailscale up --login-server https://mesh.example.com --auth-key ` + meshKey + `"}`,
			secrets: []string{meshKey},
			kept:    []string{"tailscale up --login-server https://mesh.example.com --auth-key [secret-"},
		},
		"a VPN peer's configuration": {
			answer: `{"peer":"vpnpeer_01m8t855nhe3pv32e0zgc9525x","config":"[Interface]\nPrivateKey = ` + private + `\nAddress = 10.8.0.2/24\n\n` +
				`[Peer]\nPublicKey = ` + public + `\nPresharedKey = ` + preshared + `\nEndpoint = home.example.com:51820\n",` +
				`"qr":"data:image/png;base64,` + qr + `"}`,
			secrets: []string{private, preshared, qr},
			kept:    []string{"PublicKey = " + public, "Endpoint = home.example.com:51820", "PrivateKey = [secret-", "PresharedKey = [secret-"},
		},
		"a link that signs in to Adminer": {
			answer:  `{"url":"https://adminer-m288nnjg.server.example.com/?racksail-ticket=` + ticket + `","username":"aj53y46rf_app"}`,
			secrets: []string{ticket},
			kept:    []string{"https://adminer-m288nnjg.server.example.com/?racksail-ticket=[secret-", "aj53y46rf_app"},
		},
		"an account's owner's sign-in link": {
			answer: `{"changeSet":{"id":"chg_01m8t855pjf6es79nvnhy0jnyb","state":"applied"},"owner":{"username":"acme","email":"jo@example.com"},` +
				`"link":{"code":"` + invite + `","path":"/activate#` + invite + `","url":"https://panel.example.com/activate#` + invite + `",` +
				`"purpose":"activate","expiresAt":"2026-12-13T10:00:00Z"}}`,
			secrets: []string{invite, strings.TrimPrefix(invite, "rsi_")},
			kept:    []string{`"path":"/activate#[secret-`, `"url":"https://panel.example.com/activate#[secret-`, `"purpose":"activate"`, "jo@example.com"},
		},
	} {
		out := string(newRedactor().JSON([]byte(c.answer)))
		for _, s := range c.secrets {
			if strings.Contains(out, s) {
				t.Errorf("%s: %s reached the model: %s", name, s, out)
			}
		}
		for _, k := range c.kept {
			if !strings.Contains(out, k) {
				t.Errorf("%s: %q is gone: %s", name, k, out)
			}
		}
	}

	// A secret a string gives away goes from the whole answer, whichever
	// of its fields is read first.
	for range 20 {
		answer := `{"authKey":"` + meshKey + `","command":"tailscale up --auth-key ` + meshKey + `"}`
		if out := string(newRedactor().JSON([]byte(answer))); strings.Contains(out, meshKey) {
			t.Fatalf("the key reached the model: %s", out)
		}
	}
	// Racksail's own tokens go wherever someone pastes them.
	if out := newRedactor().Text("My token is " + apiToken + ", what can it do?"); strings.Contains(out, apiToken) || !strings.Contains(out, "My token is [secret-1], what can it do?") {
		t.Errorf("a pasted token became %q", out)
	}

	// A secret found once stays out of what comes later in the
	// conversation too, and the same secret keeps its placeholder.
	r := newRedactor()
	first := string(r.JSON([]byte(`{"token":"` + joinToken + `"}`)))
	later := r.Text("Run sudo racksail agent join 10.0.0.2:7443 " + joinToken + " on the new server.")
	if strings.Contains(later, joinToken) || !strings.Contains(first, "[secret-1]") || !strings.Contains(later, "[secret-1]") {
		t.Errorf("first %s, later %s", first, later)
	}
	// What only shares a secret's name stays: a setting's key, and flags
	// and parameters that hold nothing secret.
	for _, text := range []string{"Use --token-file to read it from a file.", "https://example.com/docs?page=tokens", "PublicKey = " + public,
		"Visitors reach non-password-protected directories directly."} {
		if out := r.Text(text); out != text {
			t.Errorf("%q became %q", text, out)
		}
	}
	if out := string(r.JSON([]byte(`{"key":"notifications","value":"on"}`))); !strings.Contains(out, `"value":"on"`) {
		t.Errorf("JSON = %s", out)
	}
	if out := r.Text("the notifications setting"); out != "the notifications setting" {
		t.Errorf("a field's value that isn't a secret is replaced elsewhere: %s", out)
	}
}

// A field only named like a secret, such as the key that says what a
// service's metrics or a page's visits are about, is replaced where it is
// at most, and what it names stays nameable: in the answer's other fields,
// in later answers and in what the person writes.
func TestRedactorKeepsWhatKeysName(t *testing.T) {
	const (
		site     = "site_01m8t6xhk7fbaa9ztqsrfk60h4"
		slice    = "racksail-web-01m8t6xhk7fbaa9ztqsrfk60h4.slice"
		page     = "/blog/2026/12/hello-world"
		password = "Alice-Secret-DB-Pass-99"
	)
	r := newRedactor()
	overview := string(r.JSON([]byte(`{"services":[` +
		`{"key":"` + site + `","name":"shop","module":"web","resource":"` + site + `","state":"ok"},` +
		`{"key":"` + slice + `","name":"shop's processes","module":"web","resource":"` + site + `","state":"ok"}],` +
		`"top":[{"key":"` + site + `","name":"shop","resource":"` + site + `","cpu":12.5}]}`)))
	if strings.Count(overview, `"resource":"`+site+`"`) != 3 || !strings.Contains(overview, `"key":"`+site+`"`) {
		t.Errorf("the monitoring overview lost its site: %s", overview)
	}
	analytics := string(r.JSON([]byte(`{"site":"` + site + `","pages":[{"key":"` + page + `","hits":42,"visitors":17}]}`)))
	if !strings.Contains(analytics, `"site":"`+site+`"`) {
		t.Errorf("the analytics lost their site: %s", analytics)
	}
	later := string(r.JSON([]byte(`{"id":"` + site + `","name":"shop","spec":{"name":"shop","stack":"php"}}`)))
	if !strings.Contains(later, `"id":"`+site+`"`) {
		t.Errorf("a later answer lost the site: %s", later)
	}
	for _, text := range []string{"Restart " + site + " please", "Why is " + page + " slow?", "Is " + slice + " using the CPU?"} {
		if out := r.Text(text); out != text {
			t.Errorf("the person's %q became %q", text, out)
		}
	}
	// What a field holds nothing but, a password, still goes wherever it
	// turns up afterwards.
	if out := string(r.JSON([]byte(`{"username":"alice_shop","password":"` + password + `"}`))); strings.Contains(out, password) {
		t.Errorf("the password reached the model: %s", out)
	}
	if out := r.Text("The site signs in with " + password + " and fails"); strings.Contains(out, password) {
		t.Errorf("the password reached the model later: %s", out)
	}
	// So do the values of fields named for keys that are secrets.
	for field, secret := range map[string]string{
		"secretKey":       "django-insecure-2026-a1b2c3d4e5f6",
		"SECRET_KEY":      "s3-secret-key-2026-f6e5d4c3b2a1",
		"signing_key":     "whsec-2026-0a1b2c3d4e5f6a7b8c9d",
		"x-api-key":       "edge-api-key-2026-9f8e7d6c5b4a",
		"presharedKey":    "wg-psk-2026-1a2b3c4d5e6f7a8b9c0d",
		"secretAccessKey": "aws-secret-2026-0f1e2d3c4b5a6978",
	} {
		if out := string(r.JSON([]byte(`{"` + field + `":"` + secret + `"}`))); strings.Contains(out, secret) {
			t.Errorf("%s reached the model: %s", field, out)
		}
		if out := r.Text("It fails with " + secret); strings.Contains(out, secret) {
			t.Errorf("%s reached the model later: %s", field, out)
		}
	}
}

// A secret found once goes from the names of fields too, such as the join
// tokens a list of pending servers is keyed by.
func TestRedactorReplacesSecretsFieldsAreNamedBy(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	r := newRedactor()
	if out := r.Text("racksail join --token=" + token); strings.Contains(out, token) {
		t.Fatalf("the join token reached the model: %s", out)
	}
	out := string(r.JSON([]byte(`{"pending":{"` + token + `":{"server":"web2","since":"2026-12-06"}}}`)))
	if strings.Contains(out, token) || !strings.Contains(out, `"server":"web2"`) {
		t.Errorf("JSON = %s", out)
	}
	// One known by its shape goes from there the first time.
	apiToken := auth.NewSecret(auth.TokenPrefix)
	if out := string(r.JSON([]byte(`{"tokens":{"` + apiToken + `":"deploys"}}`))); strings.Contains(out, apiToken) || !strings.Contains(out, `"deploys"`) {
		t.Errorf("JSON = %s", out)
	}
}

// Flags and parameters that say where a secret is, or only share part of
// a secret's name, keep their values, which then stay everywhere else too.
func TestRedactorKeepsWhereSecretsAre(t *testing.T) {
	r := newRedactor()
	for _, text := range []string{
		"racksail join --token-file /etc/racksail/join-token.txt",
		"kube-apiserver --token-auth-file /etc/kubernetes/known-tokens-2026.csv",
		"sync-tool --passwordfile /root/sync-password-2026.txt",
		"mariadb --password-file /root/db-password-2026.txt",
		"docker login --password-stdin registry.example.com",
		"restic --password-env RESTIC_PASSWORD_2026_BACKUPS",
		"https://example.com/posts?author=jane-doe-2026-writer&page=2",
		"https://example.com/docs?authority=ca-2026-example-root",
		"https://example.com/posts?authorName=jane-doe-2026-writer",
	} {
		if out := r.Text(text); out != text {
			t.Errorf("%q became %q", text, out)
		}
	}
	if out := r.Text("Read /etc/racksail/join-token.txt and https://example.com/posts?author=jane-doe-2026-writer"); strings.Contains(out, "[secret-") {
		t.Errorf("what a flag or a parameter named went from later text: %s", out)
	}
	for text, secret := range map[string]string{
		"tailscale up --auth-key hskey-auth-0123456789abcdef":         "hskey-auth-0123456789abcdef",
		"racksail join --token=0123456789abcdef0123":                  "0123456789abcdef0123",
		"https://example.com/feed?auth=0123456789abcdef0123":          "0123456789abcdef0123",
		"https://example.com/feed?x-auth-key=fedcba9876543210fedc":    "fedcba9876543210fedc",
		"https://example.com/feed?authKey=a1b2c3d4e5f6a7b8c9d0":       "a1b2c3d4e5f6a7b8c9d0",
		"https://example.com/feed?authcode=0f1e2d3c4b5a69788796":      "0f1e2d3c4b5a69788796",
		"https://example.com/feed?authorization=QmFzaWMgYWxpY2UyMDI2": "QmFzaWMgYWxpY2UyMDI2",
		"https://example.com/feed?access_token=z9y8x7w6v5u4t3s2r1q0":  "z9y8x7w6v5u4t3s2r1q0",
	} {
		if out := r.Text(text); strings.Contains(out, secret) || !strings.Contains(out, "[secret-") {
			t.Errorf("%q became %q", text, out)
		}
	}
}

// The secrets that the settings files of the apps sites run hold stay
// from the model when a tool reads the file, in whichever form the file
// gives them, and what isn't secret, the code that reads a secret from
// elsewhere among it, stays as the file has it.
func TestRedactorReplacesWhatSettingsFilesHold(t *testing.T) {
	for file, c := range map[string]struct {
		content string
		secrets []string
		kept    []string
	}{
		"wp-config.php": {
			content: "<?php\ndefine( 'DB_NAME', 'wordpress' );\ndefine( 'DB_PASSWORD', 'wp-Db-Pass-2026' );\n" +
				"define('AUTH_KEY',         'g;Lr4k YT}p=Xc|2026|Hq9');\ndefine('SECURE_AUTH_KEY',  'Sa-key-2026-7Yh*Lm');\n" +
				"define('LOGGED_IN_KEY',    'Li-key-2026-Qw8&Er');\ndefine('NONCE_KEY',        'Nc-key-2026-Zx5^Cv');\n" +
				"define('AUTH_SALT',        'Au-salt-2026-Bn3%Mq');\ndefine('SECURE_AUTH_SALT', 'Sa-salt-2026-Pl0#Ok');\n" +
				"define('LOGGED_IN_SALT',   'Li-salt-2026-Ij9@Uh');\ndefine('NONCE_SALT',       'Nc-salt-2026-Yg7!Tf');\n" +
				"define( 'WP_DEBUG', false );\n",
			secrets: []string{"wp-Db-Pass-2026", "g;Lr4k YT}p=Xc|2026|Hq9", "Sa-key-2026-7Yh*Lm", "Li-key-2026-Qw8&Er", "Nc-key-2026-Zx5^Cv",
				"Au-salt-2026-Bn3%Mq", "Sa-salt-2026-Pl0#Ok", "Li-salt-2026-Ij9@Uh", "Nc-salt-2026-Yg7!Tf"},
			kept: []string{"define( 'DB_NAME', 'wordpress' );", "define( 'DB_PASSWORD', '[secret-", "define('NONCE_SALT',       '[secret-",
				"define( 'WP_DEBUG', false );"},
		},
		"sites/default/settings.php": {
			content: "<?php\n$databases['default']['default'] = [\n  'database' => 'drupal',\n  'username' => 'drupal',\n" +
				"  'password' => 'drupal-Db-2026',\n  'host' => 'localhost',\n];\n$settings['hash_salt'] = 'drupal-hash-salt-2026-a1b2c3';\n",
			secrets: []string{"drupal-Db-2026", "drupal-hash-salt-2026-a1b2c3"},
			kept:    []string{"'username' => 'drupal',", "'host' => 'localhost',", "'password' => '[secret-", "$settings['hash_salt'] = '[secret-"},
		},
		"app/etc/env.php": {
			content: "<?php\nreturn [\n    'crypt' => [\n        'key' => 'f3a9c1e07b5d4a2e9c8b7a6f5e4d3c2b'\n    ],\n" +
				"    'db' => ['connection' => ['default' => ['host' => 'localhost', 'password' => 'magento-Db-2026']]],\n" +
				"    'translate' => ['key' => 'checkout.title'],\n];\n",
			secrets: []string{"f3a9c1e07b5d4a2e9c8b7a6f5e4d3c2b", "magento-Db-2026"},
			kept:    []string{"'key' => '[secret-", "'host' => 'localhost'", "'key' => 'checkout.title'"},
		},
		"config.json": {
			content: "{\n  \"database\": {\"user\": \"ghost\", \"password\": \"json-Db-2026\"},\n  \"apiKey\": \"json-api-2026-0a1b\",\n" +
				"  \"secret\": \"json-secret-2026\",\n  \"url\": \"https://blog.example.com\"\n}\n",
			secrets: []string{"json-Db-2026", "json-api-2026-0a1b", "json-secret-2026"},
			kept:    []string{`"user": "ghost"`, `"password": "[secret-`, `"apiKey": "[secret-`, `"url": "https://blog.example.com"`},
		},
		"mysite/settings.py": {
			content: "SECRET_KEY = 'django-insecure-2026-q9w8e7r6'\nDATABASES = {\n    'default': {\n        'NAME': 'shop',\n" +
				"        'PASSWORD': 'django-Db-2026',\n        'HOST': os.environ.get('DB_HOST'),\n    }\n}\n",
			secrets: []string{"django-insecure-2026-q9w8e7r6", "django-Db-2026"},
			kept:    []string{"'NAME': 'shop',", "'PASSWORD': '[secret-", "'HOST': os.environ.get('DB_HOST'),"},
		},
		".env": {
			content: "APP_NAME=Shop\nAPP_KEY=base64:2fl+Ktvkfl+Fuz4Qp/A75G2RTiWVA/ZoKZvp6fiiM10=\nDB_PASSWORD=laravel-Db-2026\n" +
				"MAIL_PASSWORD=${SMTP_PASSWORD}\n",
			secrets: []string{"2fl+Ktvkfl+Fuz4Qp/A75G2RTiWVA/ZoKZvp6fiiM10=", "laravel-Db-2026"},
			kept:    []string{"APP_NAME=Shop", "APP_KEY=[secret-", "DB_PASSWORD=[secret-", "MAIL_PASSWORD=${SMTP_PASSWORD}"},
		},
		"config/database.php": {
			content: "<?php\nreturn ['mysql' => [\n    'password' => env('DB_PASSWORD', ''),\n    'username' => $_ENV['DB_USERNAME'],\n" +
				"    'secret' => $this->secret,\n]];\n",
			kept: []string{"'password' => env('DB_PASSWORD', ''),", "'username' => $_ENV['DB_USERNAME'],", "'secret' => $this->secret,"},
		},
		"config/config.php": {
			content: "<?php\n$CONFIG = array (\n  'passwordsalt' => 'nc-salt-2026-AbCdEf',\n  'secret' => 'nc-secret-2026-GhIjKl',\n" +
				"  'dbuser' => 'oc_admin',\n  'dbpassword' => 'nc-Db-2026',\n);\n",
			secrets: []string{"nc-salt-2026-AbCdEf", "nc-secret-2026-GhIjKl", "nc-Db-2026"},
			kept:    []string{"'dbuser' => 'oc_admin',", "'dbpassword' => '[secret-"},
		},
		"config.yml": {
			content: "\"password\": yaml-Db-2026\n'api_key': yaml-api-2026\nsmtp_pass: yaml-smtp-2026\nusername: shop\n",
			secrets: []string{"yaml-Db-2026", "yaml-api-2026", "yaml-smtp-2026"},
			kept:    []string{"\"password\": [secret-", "'api_key': [secret-", "username: shop"},
		},
		"WEB-INF/config.xml": {
			content: "<datasource>\n  <user>app</user>\n  <password>xml-Db-2026</password>\n  <token><![CDATA[xml-token-2026]]></token>\n</datasource>\n",
			secrets: []string{"xml-Db-2026", "xml-token-2026"},
			kept:    []string{"<user>app</user>", "<password>[secret-", "<token><![CDATA[[secret-"},
		},
		"config/secrets.rb": {
			content: "DB = { :password => 'ruby-Db-2026', host => 'localhost' }\nMAIL = { password => ruby-mail-2026 }\n",
			secrets: []string{"ruby-Db-2026", "ruby-mail-2026"},
			kept:    []string{":password => '[secret-", "host => 'localhost'", "password => [secret-"},
		},
		"Web.config": {
			content: "<add name=\"Db\" connectionString=\"Server=db;Database=shop;User Id=app;Password=conn-Db-2026;\" />\n" +
				"Environment=\"DB_PASSWORD=unit-Db-2026\"\n<appSettings>\n  <add key=\"Title\" value=\"Shop\" />\n" +
				"  <add key=\"ApiSecret\" value=\"net-api-2026-Zq7\" />\n  <add value='net-token-2026-Wx4' key='StripeToken'/>\n" +
				"  <add key=\"CacheKey\" value=\"home-page\" />\n</appSettings>\n",
			secrets: []string{"conn-Db-2026", "unit-Db-2026", "net-api-2026-Zq7", "net-token-2026-Wx4"},
			kept: []string{"Server=db;Database=shop;User Id=app;Password=[secret-", "Environment=\"DB_PASSWORD=[secret-",
				`<add key="Title" value="Shop" />`, `<add key="ApiSecret" value="[secret-`, `<add value='[secret-`,
				`<add key="CacheKey" value="home-page" />`},
		},
		"App.config": {
			content: "<applicationSettings>\n  <Shop.Properties.Settings>\n    <setting name=\"ApiKey\" serializeAs=\"String\">\n" +
				"      <value>net-settings-2026-Rt5</value>\n    </setting>\n    <setting name=\"Endpoint\" serializeAs=\"String\">\n" +
				"      <value>https://api.example.com</value>\n    </setting>\n  </Shop.Properties.Settings>\n</applicationSettings>\n",
			secrets: []string{"net-settings-2026-Rt5"},
			kept:    []string{"<value>[secret-", "<value>https://api.example.com</value>"},
		},
		"phpunit.xml": {
			content: "<php>\n  <env name=\"APP_ENV\" value=\"testing\"/>\n  <env name=\"DB_PASSWORD\" value=\"phpunit-Db-2026\" force=\"true\"/>\n</php>\n",
			secrets: []string{"phpunit-Db-2026"},
			kept:    []string{`<env name="APP_ENV" value="testing"/>`, `<env name="DB_PASSWORD" value="[secret-`},
		},
		"applicationContext.xml": {
			content: "<bean id=\"db\" class=\"org.example.DataSource\">\n  <property name=\"username\" value=\"shop\"/>\n" +
				"  <property name=\"password\"\n            value=\"spring-Db-2026\"/>\n</bean>\n<entry key=\"mail.smtp.password\">java-mail-2026</entry>\n",
			secrets: []string{"spring-Db-2026", "java-mail-2026"},
			kept:    []string{`<property name="username" value="shop"/>`, `value="[secret-`, `<entry key="mail.smtp.password">[secret-`},
		},
	} {
		answer, err := json.Marshal(map[string]string{"path": file, "content": c.content})
		if err != nil {
			t.Fatal(err)
		}
		var read struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(newRedactor().JSON(answer), &read); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		text := newRedactor().Text(c.content)
		for _, out := range []string{read.Content, text} {
			for _, s := range c.secrets {
				if strings.Contains(out, s) {
					t.Errorf("%s: %s reached the model:\n%s", file, s, out)
				}
			}
			for _, k := range c.kept {
				if !strings.Contains(out, k) {
					t.Errorf("%s: %q is gone:\n%s", file, k, out)
				}
			}
		}
		if len(c.secrets) == 0 && text != c.content {
			t.Errorf("%s changed though it holds no secret:\n%s", file, text)
		}
	}
}

// An environment's fields named as settings are, such as a site's APP_KEY
// or DB_PASS, are judged as those settings are in a file: by how their
// names end, a salt and a password's short names among them, and keeping
// what reads a secret from elsewhere. What only has a secret's word inside
// its name, such as when a token expires, stays.
func TestRedactorJudgesFieldsAsSettings(t *testing.T) {
	secrets := map[string]string{
		"APP_KEY":    "base64:2fl+Ktvkfl+Fuz4Qp/A75G2RTiWVA/ZoKZvp6fiiM10=",
		"DB_PASS":    "hunter2hunter2",
		"MYSQL_PWD":  "mysql-pwd-2026-x",
		"AUTH_SALT":  "au-salt-2026-Bn3%Mq",
		"NONCE_SALT": "nc-salt-2026-Yg7!Tf",
		"HASH_SALT":  "hash-salt-2026-q1w2",
		"JWT_KEY":    "jwt-key-2026-z9y8x7",
		"SMTP_PASS":  "smtp-pass-2026-k4",
		"REDIS_AUTH": "supersecretvalue",
		"des_key":    "rcmail-24ByteDESkey*Str",
		"cookieKey":  "cookie-key-2026-p0o9",
		"basicAuth":  "admin:basic-2026-pw",
		"pwd":        "pwd-2026-secret",
	}
	kept := map[string]string{
		"APP_NAME":     "Shop",
		"DB_USER":      "shop",
		"MAIL_PASS":    "${SMTP_PASSWORD}",
		"SMTP_AUTH":    "login",
		"smtpAuth":     "true",
		"pwd":          "/var/www/shop",
		"tokenExpires": "2026-12-14T03:57:16Z",
		"bypass":       "cache-2026-01",
		"LDAP_PASS":    "sec_01m8t6xhk7fbaa9ztqsrfk60h4",
	}
	env := map[string]string{}
	for name, value := range secrets {
		if name != "pwd" {
			env[name] = value
		}
	}
	for name, value := range kept {
		if name != "pwd" {
			env[name] = value
		}
	}
	raw, err := json.Marshal(map[string]any{"spec": map[string]any{"env": env}, "shell": map[string]string{"pwd": secrets["pwd"]},
		"process": map[string]string{"pwd": kept["pwd"]}})
	if err != nil {
		t.Fatal(err)
	}
	out := string(newRedactor().JSON(raw))
	for name, value := range secrets {
		if strings.Contains(out, value) {
			t.Errorf("%s's %s reached the model: %s", name, value, out)
		}
	}
	for name, value := range kept {
		if !strings.Contains(out, value) {
			t.Errorf("%s's %s is gone: %s", name, value, out)
		}
	}
	// A password a field gave goes wherever it turns up later, as a
	// setting's does.
	r := newRedactor()
	r.JSON([]byte(`{"env":{"DB_PASS":"Shop-Db-Pass-2026"}}`))
	if out := r.Text("The site signs in with Shop-Db-Pass-2026"); strings.Contains(out, "Shop-Db-Pass-2026") {
		t.Errorf("the password reached the model later: %s", out)
	}
}

// A setting's value is read as its file gives it. One at the start of its
// line, as a .env, INI, YAML or properties file gives it, goes on to the
// end of the line but for a comment, its spaces, commas, semicolons and
// ampersands among it, and may start with one; a YAML block scalar's goes
// on over its lines. Settings in the other forms files give are found too:
// Apache's SetEnv, a Dockerfile's ENV, PHP-FPM's env[], .netrc, .pgpass, a
// properties file's name and value apart by a space, and redis.conf's
// requirepass. A value elsewhere, as in a link, a connection string, a
// sentence that gives more settings or the command after a shell's
// assignment, ends where it did; and code that reads a secret from
// elsewhere, prose, code that declares a secret, lists of files and the
// log lines grep finds stay as they are.
func TestRedactorReadsValuesAsTheirFilesDo(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"DB_PASSWORD=p@ss;w0rd&x\n", "DB_PASSWORD=[secret-1]\n"},
		{"DB_PASSWORD=abc,def\n", "DB_PASSWORD=[secret-1]\n"},
		{"[db]\npassword = two words here\nuser = shop\n", "[db]\npassword = [secret-1]\nuser = shop\n"},
		{"DB_PASSWORD=;starts-with-a-stop\n", "DB_PASSWORD=[secret-1]\n"},
		{"DB_PASSWORD=&amp-first-2026\n", "DB_PASSWORD=[secret-1]\n"},
		{"DB_PASSWORD=|pipe-first-2026\n", "DB_PASSWORD=[secret-1]\n"},
		{"password = >gt-first 2026\n", "password = [secret-1]\n"},
		{"password: yaml ;no comment 2026\n", "password: [secret-1]\n"},
		{"DB_PASSWORD=\"never closed 2026\n", "DB_PASSWORD=\"[secret-1]\n"},
		{"DB_PASSWORD=hunter2 two # the database's\n", "DB_PASSWORD=[secret-1] # the database's\n"},
		{"password = abc def ; the old one\r\n", "password = [secret-1] ; the old one\r\n"},
		{"export DB_PASSWORD=exported two\n", "export DB_PASSWORD=[secret-1]\n"},
		{"services:\n  - DB_PASSWORD=compose list 2026\n", "services:\n  - DB_PASSWORD=[secret-1]\n"},
		{"smtp:\n  password: yaml two words\n", "smtp:\n  password: [secret-1]\n"},
		{"SetEnv DB_PASSWORD hunter2secret\n", "SetEnv DB_PASSWORD [secret-1]\n"},
		{"ENV DB_PASSWORD docker build secret\n", "ENV DB_PASSWORD [secret-1]\n"},
		{"env[DB_PASSWORD] = fpm pool secret\n", "env[DB_PASSWORD] = [secret-1]\n"},
		{"machine db.example.com login shop password s3cr3tpass\n", "machine db.example.com login shop password [secret-1]\n"},
		{"machine db.example.com\n  login shop\n  password s3cr3t-2026\n", "machine db.example.com\n  login shop\n  password [secret-1]\n"},
		{"machine db.example.com\nlogin shop\npassword lettersonly\n", "machine db.example.com\nlogin shop\npassword [secret-1]\n"},
		{"account default\nhost smtp.example.com\npassword msmtp-2026\n", "account default\nhost smtp.example.com\npassword [secret-1]\n"},
		{"masterauth replica-2026\n", "masterauth [secret-1]\n"},
		{"mysqli.default_pw = php-ini-2026\n", "mysqli.default_pw = [secret-1]\n"},
		{"setenv DB_PASSWORD csh-2026\n", "setenv DB_PASSWORD [secret-1]\n"},
		{"php_admin_value[mysql.default_password] = fpm-admin-2026\n", "php_admin_value[mysql.default_password] = [secret-1]\n"},
		{"db.example.com:5432:shop:app:s3cr3t\\:with-a-colon-2026\n", "db.example.com:5432:shop:app:[secret-1]\n"},
		{"*:*:*:postgres:pg-root-2026\n", "*:*:*:postgres:[secret-1]\n"},
		{"password: |\n  multilinesecret\n  and its second line\nuser: shop\n", "password: |\n  [secret-1]\nuser: shop\n"},
		{"db:\n  password: >-\n    folded secret 2026\n  user: shop\n", "db:\n  password: >-\n    [secret-1]\n  user: shop\n"},
		{"password:\n  next-line-secret-2026\n", "password:\n  [secret-1]\n"},
		{"secrets:\n  db_password: nested-2026\n  db_user: shop\n", "secrets:\n  db_password: [secret-1]\n  db_user: shop\n"},
		{"db.password secretvalue\n", "db.password [secret-1]\n"},
		{"spring.datasource.password two words\n", "spring.datasource.password [secret-1]\n"},
		{"requirepass foobared\n", "requirepass [secret-1]\n"},
		{"REDIS_AUTH=supersecretvalue\n", "REDIS_AUTH=[secret-1]\n"},
		{"PASSWORD=hunter2hunter2 and TOKEN=abcdefabcdef\n", "PASSWORD=[secret-1] and TOKEN=[secret-2]\n"},
		{"Server=db;Password=conn-Db-2026;Database=shop\n", "Server=db;Password=[secret-1];Database=shop\n"},
		{"password=form-2026&next=/home\n", "password=[secret-1]&next=/home\n"},
		{"DB_PASSWORD=a;b;Database=shop\n", "DB_PASSWORD=[secret-1];Database=shop\n"},
		{"token: abc-2026, expires: 3600\n", "token: [secret-1], expires: 3600\n"},
		{"PGPASSWORD=pg-2026 psql -h db -U shop -c 'select 1'\n", "PGPASSWORD=[secret-1] psql -h db -U shop -c 'select 1'\n"},
		{"  MYSQL_PWD=dump-2026 mysqldump shop > /backup/shop.sql\n", "  MYSQL_PWD=[secret-1] mysqldump shop > /backup/shop.sql\n"},
		{"const db = {\n  password: process.env.DB_PASSWORD,\n};\n", "const db = {\n  password: [secret-1],\n};\n"},
		{"password = getPassword();\n", "password = [secret-1];\n"},
	} {
		if got := newRedactor().Text(c.in); got != c.want {
			t.Errorf("%q became %q, want %q", c.in, got, c.want)
		}
		raw, _ := json.Marshal(map[string]string{"content": c.in})
		var read struct{ Content string }
		if err := json.Unmarshal(newRedactor().JSON(raw), &read); err != nil || read.Content != c.want {
			t.Errorf("a file's %q became %q, want %q", c.in, read.Content, c.want)
		}
	}
	for _, text := range []string{
		"password = os.environ['DB_PASSWORD']\n",
		"password = getenv(\"DB_PASSWORD\")\n",
		"DB_PASSWORD=${DB_PASSWORD} # from the environment\n",
		"REDIS_PASSWORD=null\n",
		"SMTP_AUTH=login\n",
		"smtp_auth: true\n",
		"$db_pass = $config->get('db');\n",
		"type Config struct {\n\tpassword string\n\tsecret   []byte\n\ttoken    *oauth2.Token\n}\n",
		"Password changed for bob\ntoken expired\n",
		"10:30:00:INFO:started\n",
		"secrets:\n  - name: db\n    value: kept\n",
		"key: |\n  some/page/path\n",
		"password: |\nnot-in-the-block\n",
		"CREATE TABLE users (\n  password varchar(255),\n  api_key text,\n  token text NOT NULL\n);\n",
		"type user struct {\n\tapi_key string\n}\n",
		"pass 1\npass 2/3 complete\npassword hunter\n",
		"app.log:12:ERROR:root:Disk full on /var\n",
		"secrets.yml  database.yml  storage.yml\n",
		"require_auth: always\n",
		"auth_basic \"Restricted\";\nsmtp_auth: login\nproxy_auth: basic\n",
	} {
		if got := newRedactor().Text(text); got != text {
			t.Errorf("%q became %q", text, got)
		}
	}
}

// Redacting takes time in proportion to the text, however its settings and
// secrets are laid out, so no message, nor any file the assistant reads,
// such as one a customer planted, keeps a core of the panel busy: a run of
// settings with no spaces, whose values all go on to its end, in each form
// settings take; lines whose values go on to their ends, or on to the
// lines after them; and thousands of passwords, each looked for wherever
// text goes on and found again there, those that start alike among them,
// in a file and line by line. Eight times the text takes about eight times
// the work, not the sixty-four times it would if every setting or secret
// read the text again. The work is the time the redacting thread spends on
// a core, which the other packages' tests, running on the same cores,
// don't add to as they add to the time on the clock; and the least of
// several runs of each text is what redacting it costs.
func TestRedactingTakesTimeInProportionToTheText(t *testing.T) {
	file := func(s string) []byte {
		raw, _ := json.Marshal(map[string]string{"path": "planted.txt", "content": s})
		return raw
	}
	// passwords gives passwords as settings, then each again on its own.
	passwords := func(n int) string {
		var given, again strings.Builder
		for i := 0; given.Len()+again.Len() < n; i++ {
			fmt.Fprintf(&given, "password=Pw-%08d-2026x\n", i)
			fmt.Fprintf(&again, "Pw-%08d-2026x\n", i)
		}
		return given.String() + again.String()
	}
	// Each text is redacted at a size and at eight times that; passwords
	// are many, so what each costs shows past what the settings cost.
	type doc struct {
		size int
		make func(n int) []byte
	}
	docs := map[string]doc{
		"name=value":                   {16 << 10, func(n int) []byte { return file(strings.Repeat("a=", n/2)) }},
		"name:value":                   {16 << 10, func(n int) []byte { return file(strings.Repeat("k:", n/2)) }},
		"key=value":                    {16 << 10, func(n int) []byte { return file(strings.Repeat("key=", n/4)) }},
		"auth:value":                   {16 << 10, func(n int) []byte { return file(strings.Repeat("auth:", n/5)) }},
		"code":                         {16 << 10, func(n int) []byte { return file(strings.Repeat("password=$x->", n/13)) }},
		"quoted names":                 {16 << 10, func(n int) []byte { return file(strings.Repeat(`"a": `, n/5)) }},
		"escaped quotes":               {16 << 10, func(n int) []byte { return file(strings.Repeat(`k="\"`, n/5)) }},
		"define":                       {16 << 10, func(n int) []byte { return file(strings.Repeat(`define('a',`, n/11)) }},
		"CDATA":                        {16 << 10, func(n int) []byte { return file(strings.Repeat("<a><![CDATA[", n/12) + "]]></a>") }},
		"XML attributes":               {16 << 10, func(n int) []byte { return file(strings.Repeat(`<add key="a" value="b"/>`, n/24)) }},
		"a line's value":               {16 << 10, func(n int) []byte { return file("password=" + strings.Repeat("a b;c&d,", n/8)) }},
		"lines' values":                {16 << 10, func(n int) []byte { return file(strings.Repeat("key = a b c ; d\n", n/16)) }},
		"YAML values on the next line": {16 << 10, func(n int) []byte { return file(strings.Repeat("password:\n ", n/11)) }},
		"YAML blocks":                  {16 << 10, func(n int) []byte { return file(strings.Repeat("password: |\n\n", n/13)) }},
		"YAML blocks in a block":       {16 << 10, func(n int) []byte { return file(strings.Repeat("password: |\n ", n/13)) }},
		"YAML blocks within blocks": {16 << 10, func(n int) []byte {
			var b strings.Builder
			for i := 0; b.Len() < n; i++ {
				fmt.Fprintf(&b, "%spassword: |\n", strings.Repeat(" ", i%64))
			}
			return file(b.String())
		}},
		"names and values apart by a space": {16 << 10, func(n int) []byte { return file(strings.Repeat("password a b\n", n/13)) }},
		"a long line of words":              {16 << 10, func(n int) []byte { return file("password " + strings.Repeat("a ", n/2)) }},
		"SetEnv":                            {16 << 10, func(n int) []byte { return file(strings.Repeat("SetEnv PASSWORD ", n/16)) }},
		".netrc":                            {16 << 10, func(n int) []byte { return file("machine h" + strings.Repeat(" login u", n/8)) }},
		".pgpass":                           {16 << 10, func(n int) []byte { return file(strings.Repeat("h:1:d:u:", n/8)) }},
		"passwords":                         {64 << 10, func(n int) []byte { return file(passwords(n)) }},
		"passwords line by line": {64 << 10, func(n int) []byte {
			raw, _ := json.Marshal(map[string]any{"lines": strings.Split(passwords(n), "\n")})
			return raw
		}},
		"passwords that start alike": {64 << 10, func(n int) []byte {
			var b strings.Builder
			for i := range n / 128 {
				fmt.Fprintf(&b, "password=%s%d\n", strings.Repeat("A1", 32), i)
			}
			return file(b.String() + strings.Repeat("A1", n/4))
		}},
	}
	took := func(doc []byte) time.Duration {
		// Locked to its thread, the redacting is all the thread does.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		start := threadTime(t)
		out := newRedactor().JSON(doc)
		took := threadTime(t) - start
		if strings.Contains(string(out), "-2026x") {
			t.Errorf("a password reached the model: %.200s", out)
		}
		return took
	}
docs:
	for name, d := range docs {
		small, large := d.make(d.size), d.make(8*d.size)
		leastSmall, leastLarge := min(took(small), took(small), took(small)), time.Duration(math.MaxInt64)
		for range 5 {
			limit := 20*leastSmall + 50*time.Millisecond
			done := make(chan time.Duration, 1)
			go func() { done <- took(large) }()
			select {
			case took := <-done:
				leastLarge = min(leastLarge, took)
			case <-time.After(10 * limit):
				// So far past the limit on the clock, however busy the
				// machine, that it isn't waited for.
				t.Errorf("%s: redacting %d KiB went on for longer than %v, and %d KiB took %v", name, 8*d.size>>10, 10*limit, d.size>>10, leastSmall)
				continue docs
			}
			// Twice the limit is past what a busy machine adds.
			if leastLarge <= limit || leastLarge > 2*limit {
				break
			}
			leastSmall = min(leastSmall, took(small))
		}
		if limit := 20*leastSmall + 50*time.Millisecond; leastLarge > limit {
			t.Errorf("%s: redacting %d KiB took %v at the least, and %d KiB %v", name, 8*d.size>>10, leastLarge, d.size>>10, leastSmall)
		}
	}
}

// threadTime is how long the calling thread has spent on a core.
func threadTime(t *testing.T) time.Duration {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &ts); err != nil {
		t.Fatal(err)
	}
	return time.Duration(ts.Nano())
}
