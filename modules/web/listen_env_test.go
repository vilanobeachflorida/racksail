package web

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// systemd reads a unit's environment files over its Environment= lines,
// so a preset's variable naming where the web process listens has to
// reach the process from the unit, expanded, and stay out of the file.
func TestPresetListenVariablesReachTheProcess(t *testing.T) {
	for i, tc := range []struct {
		framework string
		// listen is the variable the framework's server reads, and want
		// what it must hold on the unit.
		listen, want string
		// kept is a preset variable that still belongs in the env file.
		kept string
	}{
		{framework: "nuxt", listen: "PORT", want: `[1-9][0-9]*`, kept: `HOST="127.0.0.1"`},
		{framework: "nextjs", listen: "PORT", want: `[1-9][0-9]*`, kept: `HOSTNAME="127.0.0.1"`},
		{framework: "sveltekit", listen: "SOCKET_PATH", want: `/[^"]+`, kept: `NODE_ENV="production"`},
	} {
		t.Run(tc.framework, func(t *testing.T) {
			c := configFor(t, testID(60+i), SiteSpec{
				Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackNode, Framework: tc.framework,
				Runtime: RuntimeRef{Version: "24"},
			}, verified("app.example.com"))
			out, err := renderSite(c)
			if err != nil {
				t.Fatal(err)
			}
			var env string
			for _, f := range out.Files {
				if f.Path == c.envFilePath() {
					env = string(f.Content)
				}
			}
			if !strings.Contains(env, tc.kept) || strings.Contains(env, tc.listen+"=") || strings.ContainsAny(env, "{}") {
				t.Errorf("the env file should keep %s and leave %s to the unit:\n%s", tc.kept, tc.listen, env)
			}
			re := regexp.MustCompile(`Environment=.*"` + tc.listen + `=(` + tc.want + `)"`)
			found := 0
			for name, unit := range out.Units {
				m := re.FindSubmatch(unit)
				if m == nil {
					continue
				}
				found++
				if tc.listen == "PORT" {
					// The wake proxy's upstream is the port the process
					// is told to listen on.
					if port, _ := strconv.Atoi(string(m[1])); port == 0 || !strings.Contains(string(out.Units[c.Base+"-proxy.service"]), "127.0.0.1:"+string(m[1])) {
						t.Errorf("%s listens on %s, which the wake proxy doesn't reach", name, m[1])
					}
				}
			}
			if found != 1 {
				t.Errorf("%d units tell the web process its %s", found, tc.listen)
			}
		})
	}
}

// DATABASE_URL is read by the drivers of every language, so it carries
// only what they all accept: libpq's URLs refuse a socket parameter and
// take a socket's directory as the host.
func TestDatabaseURLs(t *testing.T) {
	for _, tc := range []struct {
		name string
		conn capabilities.DatabaseConnection
		want string
	}{
		{"postgresql over TCP", capabilities.DatabaseConnection{Family: capabilities.DatabasePostgreSQL, Host: "127.0.0.1", Port: 25432, Socket: "/run/racksail-db/shop-db", Database: "app", Username: "app"},
			"postgresql://app:p%40ss@127.0.0.1:25432/app"},
		{"postgresql on its socket", capabilities.DatabaseConnection{Family: capabilities.DatabasePostgreSQL, Port: 5432, Socket: "/run/postgresql", Database: "shop", Username: "shop"},
			"postgresql://shop:p%40ss@localhost:5432/shop?host=/run/postgresql"},
		{"mysql on its socket", capabilities.DatabaseConnection{Family: capabilities.DatabaseMySQL, Socket: "/run/mysqld/mysqld.sock", Database: "shop", Username: "shop"},
			"mysql://shop:p%40ss@localhost/shop?socket=/run/mysqld/mysqld.sock"},
		{"postgresql on another server", capabilities.DatabaseConnection{Family: capabilities.DatabasePostgreSQL, Host: "10.0.0.13", Port: 5432, TLS: true, Database: "shop", Username: "shop"},
			"postgresql://shop:p%40ss@10.0.0.13:5432/shop?sslmode=require"},
		{"mysql on another server", capabilities.DatabaseConnection{Family: capabilities.DatabaseMySQL, Host: "10.0.0.13", Port: 3306, TLS: true, Database: "shop", Username: "shop"},
			"mysql://shop:p%40ss@10.0.0.13:3306/shop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := connectionEnv(tc.conn, "p@ss")
			if env["DATABASE_URL"] != tc.want || env["DB_SOCKET"] != tc.conn.Socket {
				t.Errorf("DATABASE_URL is %s, DB_SOCKET %s; want %s and %s", env["DATABASE_URL"], env["DB_SOCKET"], tc.want, tc.conn.Socket)
			}
			if tls := env["DB_SSLMODE"] == "require"; tls != tc.conn.TLS {
				t.Errorf("DB_SSLMODE is %q", env["DB_SSLMODE"])
			}
		})
	}
}
