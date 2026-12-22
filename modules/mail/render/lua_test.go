package render

import (
	"fmt"
	"strings"
	"testing"

	lua "github.com/yuin/gopher-lua"
)

// rspamdStandIn is the part of Rspamd's Lua API rspamd.local.lua uses:
// rspamd_config's maps and symbols, lua_selectors, a task built from a
// table, and /etc/passwd from PASSWD. run calls the prefilter, the DKIM
// sign condition and the rate limit's selector on one message.
const rspamdStandIn = `
MAPS, PASSWD, SYMBOLS, EXTRACTORS = {}, "", {}, {}
rspamd_config = {
  add_map = function(self, opts)
    return { get_key = function(_, k) return (MAPS[opts.url] or {})[k] end }
  end,
  register_symbol = function(self, opts) SYMBOLS[opts.name] = opts end,
}
package.preload["lua_selectors"] = function()
  return { register_extractor = function(cfg, name, def) EXTRACTORS[name] = def end }
end
local real_open = io.open
io.open = function(path, mode)
  if path ~= "/etc/passwd" then
    return real_open(path, mode)
  end
  local lines = {}
  for line in string.gmatch(PASSWD, "[^\n]+") do
    table.insert(lines, line)
  end
  local i = 0
  return {
    lines = function() return function() i = i + 1; return lines[i] end end,
    close = function() end,
  }
end

local function addresses(list)
  if not list then
    return nil
  end
  local out = {}
  for _, a in ipairs(list) do
    local user, domain = string.match(a, "^(.*)@([^@]*)$")
    table.insert(out, { addr = a, user = user or a, domain = domain or "" })
  end
  return out
end

function make_task(t)
  local task = { cache = {}, results = {} }
  function task:get_user() return t.user end
  function task:get_from_ip()
    return { is_valid = function() return true end, to_string = function() return t.ip end }
  end
  function task:get_headers() return t.headers or {} end
  function task:get_header_full(name)
    local out = {}
    for _, h in ipairs(t.headers or {}) do
      if string.lower(h.name) == string.lower(name) then
        table.insert(out, h)
      end
    end
    if #out == 0 then
      return nil
    end
    return out
  end
  function task:get_from(kind)
    if kind == "smtp" then
      return addresses(t.smtp)
    end
    return addresses(t.mime)
  end
  function task:cache_get(k) return self.cache[k] end
  function task:cache_set(k, v) self.cache[k] = v end
  function task:set_milter_reply(r) self.milter = r end
  function task:set_pre_result(action, message) self.action, self.message = action, message end
  function task:insert_result(name, score, option) self.results[name] = option end
  return task
end

function run(t)
  local task = make_task(t)
  SYMBOLS["RACKSAIL_LOCAL_ACCOUNT"].callback(task)
  local sign = SIGN(task)
  local removes = task.milter and task.milter.remove_headers or {}
  local added = task.milter and task.milter.add_headers or {}
  return {
    action = task.action or "",
    account = added["X-Racksail-Account"] or "",
    rated = EXTRACTORS["racksail_account"].get_value(task, {}) or "",
    sign = sign and (sign.domain .. " " .. sign.selector .. " " .. sign.key) or "",
    strips = removes["X-Racksail-Account"] == 0 and removes["X-Racksail-Uid"] == 0 and removes["X-Racksail-Mailbox"] == 0,
  }
end
`

// luaServer loads rspamd.local.lua as the module writes it, with the
// maps given by file, and the sign condition dkim_signing.conf names.
func luaServer(t *testing.T, in LuaInput, maps map[string]map[string]string, passwd string) *lua.LState {
	t.Helper()
	L := lua.NewState()
	t.Cleanup(L.Close)
	if err := L.DoString(rspamdStandIn); err != nil {
		t.Fatal(err)
	}
	L.SetGlobal("PASSWD", lua.LString(passwd))
	setMaps(t, L, maps)
	if err := L.DoString(string(RspamdLua(in))); err != nil {
		t.Fatalf("rspamd.local.lua doesn't run: %v", err)
	}
	if err := L.DoString("SIGN = (loadstring(" + luaString(DKIMSignCondition) + "))()"); err != nil {
		t.Fatalf("the sign condition doesn't load: %v", err)
	}
	return L
}

func setMaps(t *testing.T, L *lua.LState, maps map[string]map[string]string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("MAPS = {\n")
	for file, entries := range maps {
		b.WriteString("  [" + luaString("file://"+file) + "] = {")
		for k, v := range entries {
			b.WriteString("[" + luaString(k) + "] = " + luaString(v) + ", ")
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n")
	if err := L.DoString(b.String()); err != nil {
		t.Fatal(err)
	}
}

// message is what Rspamd knows of a message: who signed in, whether it
// came from another server and from which address, its headers as milters
// see them, first to last, its envelope sender and its From addresses.
type message struct {
	user    string
	remote  bool
	ip      string
	headers []string
	smtp    []string
	from    []string
}

func (m message) lua() string {
	var b strings.Builder
	b.WriteString("{")
	if m.user != "" {
		b.WriteString("user = " + luaString(m.user) + ", ")
	}
	ip := m.ip
	switch {
	case ip != "":
	case m.remote:
		ip = "192.0.2.66"
	default:
		ip = "127.0.0.1"
	}
	b.WriteString("ip = " + luaString(ip) + ", ")
	b.WriteString("headers = {")
	for _, h := range m.headers {
		name, value, _ := strings.Cut(h, ": ")
		b.WriteString("{ name = " + luaString(name) + ", value = " + luaString(value) + " }, ")
	}
	b.WriteString("}, ")
	list := func(field string, l []string) {
		if l == nil {
			return
		}
		b.WriteString(field + " = {")
		for _, a := range l {
			b.WriteString(luaString(a) + ", ")
		}
		b.WriteString("}, ")
	}
	list("smtp", m.smtp)
	list("mime", m.from)
	b.WriteString("}")
	return b.String()
}

// verdict is what Rspamd did with a message.
type verdict struct {
	action, account, rated, sign string
}

func runMessage(t *testing.T, L *lua.LState, m message) verdict {
	t.Helper()
	if err := L.DoString("RESULT = run(" + m.lua() + ")"); err != nil {
		t.Fatalf("%+v: %v", m, err)
	}
	r := L.GetGlobal("RESULT").(*lua.LTable)
	field := func(name string) string { return lua.LVAsString(r.RawGetString(name)) }
	if !lua.LVAsBool(r.RawGetString("strips")) {
		t.Errorf("%+v: what says who sent it stays in the message", m)
	}
	return verdict{action: field("action"), account: field("account"), rated: field("rated"), sign: field("sign")}
}

const testPasswd = `root:x:0:0:root:/root:/bin/bash
www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin
cyrus:x:107:8:Cyrus Mailsystem User:/var/spool/cyrus:/bin/sh
acme:x:20001:20001:Racksail account Acme:/srv/racksail/accounts/acme:/bin/sh
beta:x:20002:20002:Racksail account Beta:/srv/racksail/accounts/beta:/bin/sh
newbie:x:20003:20003:Racksail account Newbie:/srv/racksail/accounts/newbie:/bin/sh
`

func testMaps() map[string]map[string]string {
	return map[string]map[string]string{
		DomainOwners:  {"example.com": "acme", "beta.example": "beta", "srv.example": ServerOwner},
		AccountUIDs:   {"20001": "acme", "20002": "beta"},
		DKIMSelectors: {"example.com": "rs1", "beta.example": "rs2", "srv.example": "rs1"},
	}
}

var testLua = LuaInput{
	Hostname: "Mail.Example.net", Platform: "racksail-platform",
	PanelAddresses: []string{"racksail@mail.example.net", "reports@mail.example.net", "racksail@mail.example.net"},
}

func key(domain, selector string) string {
	return domain + " " + selector + " " + DKIMKeyPath(domain, selector)
}

// Who sends what, and what Rspamd does with it: nothing one account sends
// leaves signed as, or claiming, another account's domain or the server's
// own addresses, and nothing someone else wrote leaves signed.
func TestRspamdKnowsWhoSent(t *testing.T) {
	L := luaServer(t, testLua, testMaps(), testPasswd)
	vacation := []string{"X-Racksail-Mailbox: jo@example.com", "Message-ID: <cmu-sieve-1@mail.example.net>", "Auto-Submitted: auto-replied (vacation)"}
	redirected := []string{"X-Racksail-Mailbox: jo@example.com", "Received: from evil.example (evil.example [192.0.2.66]) by mail.example.net (Postfix)", "Subject: Invoice"}
	site := func(uid string, rest ...string) []string { return append([]string{"X-Racksail-Uid: " + uid}, rest...) }
	for _, tc := range []struct {
		name string
		m    message
		want verdict
	}{
		// A mailbox signed in is signed as its account's domains, and
		// can't claim another's or the server's.
		{"mailbox", message{user: "jo@example.com", smtp: []string{"jo@example.com"}, from: []string{"jo@example.com"}}, verdict{sign: key("example.com", "rs1")}},
		{"mailbox as another account", message{user: "jo@example.com", smtp: []string{"jo@example.com"}, from: []string{"ceo@beta.example"}}, verdict{action: "reject"}},
		{"mailbox as the hostname", message{user: "jo@example.com", smtp: []string{"jo@example.com"}, from: []string{"admin@mail.example.net"}}, verdict{action: "reject"}},
		{"mailbox as the panel", message{user: "jo@example.com", smtp: []string{"jo@example.com"}, from: []string{"Racksail@mail.example.net"}}, verdict{action: "reject"}},
		{"mailbox as a domain elsewhere", message{user: "jo@example.com", smtp: []string{"jo@example.com"}, from: []string{"jo@gmail.example"}}, verdict{}},
		{"two senders", message{user: "jo@example.com", smtp: []string{"jo@example.com"}, from: []string{"jo@example.com", "ann@example.com"}}, verdict{}},
		// The panel is signed as its envelope's domain.
		{"panel", message{user: "racksail-platform", smtp: []string{"noreply@srv.example"}, from: []string{"noreply@srv.example"}}, verdict{sign: key("srv.example", "rs1")}},
		{"panel's own address", message{user: "racksail-platform", smtp: []string{"racksail@mail.example.net"}, from: []string{"racksail@mail.example.net"}}, verdict{}},
		// What Cyrus writes for a mailbox is the mailbox's: an automatic
		// reply is signed as its account's domain and can't claim another.
		{"automatic reply", message{user: "racksail-sieve", headers: vacation, smtp: []string{""}, from: []string{"jo@example.com"}}, verdict{sign: key("example.com", "rs1")}},
		{"automatic reply from another account", message{user: "racksail-sieve", headers: vacation, smtp: []string{""}, from: []string{"ceo@beta.example"}}, verdict{action: "reject"}},
		{"automatic reply from the panel", message{user: "racksail-sieve", headers: vacation, smtp: []string{""}, from: []string{"reports@mail.example.net"}}, verdict{action: "reject"}},
		// What a filter redirects someone else wrote: it passes, signed by
		// nobody here, whatever domain it claims.
		{"redirect", message{user: "racksail-sieve", headers: redirected, smtp: []string{"ceo@beta.example"}, from: []string{"ceo@beta.example"}}, verdict{}},
		{"redirect of the mailbox's own domain", message{user: "racksail-sieve", headers: redirected, smtp: []string{"boss@example.com"}, from: []string{"boss@example.com"}}, verdict{}},
		// The mailbox is the one the policy service named first.
		{"mailbox named further down", message{user: "racksail-sieve", headers: []string{"Subject: Hi", "X-Racksail-Mailbox: ceo@beta.example"}, smtp: []string{""}, from: []string{"ceo@beta.example"}}, verdict{action: "soft reject"}},
		{"mailbox named twice", message{user: "racksail-sieve", headers: []string{"X-Racksail-Mailbox: jo@example.com", "X-Racksail-Mailbox: ceo@beta.example"}, smtp: []string{""}, from: []string{"ceo@beta.example"}}, verdict{action: "reject"}},
		// A mail app's submission over JMAP is held like the mailbox's
		// own, Received headers or not.
		{"JMAP", message{user: "racksail-jmap", headers: []string{"X-Racksail-Mailbox: jo@example.com"}, smtp: []string{"jo@example.com"}, from: []string{"jo@example.com"}}, verdict{sign: key("example.com", "rs1")}},
		{"JMAP as another account", message{user: "racksail-jmap", headers: redirected, smtp: []string{"jo@example.com"}, from: []string{"ceo@beta.example"}}, verdict{action: "reject"}},
		// A site is its account's, tagged and counted, and signed as its
		// account's domains only.
		{"site", message{headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"info@example.com"}}, verdict{account: "acme", rated: "acme", sign: key("example.com", "rs1")}},
		{"site's own address", message{headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"acme@mail.example.net"}}, verdict{account: "acme", rated: "acme"}},
		{"site as another account", message{headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"ceo@beta.example"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"site with another account's envelope", message{headers: site("20001"), smtp: []string{"ceo@beta.example"}, from: []string{"info@example.com"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"site as the hostname", message{headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"security@mail.example.net"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"site as the panel", message{headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"racksail@mail.example.net"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"site as a domain elsewhere", message{headers: site("20001"), smtp: []string{"info@shop.example"}, from: []string{"info@shop.example"}}, verdict{account: "acme", rated: "acme"}},
		{"site naming root after itself", message{headers: site("20001", "X-Racksail-Uid: 0"), smtp: []string{"ceo@beta.example"}, from: []string{"ceo@beta.example"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"account the map doesn't have yet", message{headers: site("20003"), smtp: []string{"newbie@mail.example.net"}, from: []string{"info@example.com"}}, verdict{action: "reject", account: "uid-20003", rated: "uid-20003"}},
		// What a site sends with Racksail's sendmail, which the mail
		// service hands over, is held just the same; the service names
		// accounts' users alone, first.
		{"site through the mail service", message{user: "racksail-sites", headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"info@example.com"}}, verdict{account: "acme", rated: "acme", sign: key("example.com", "rs1")}},
		{"site through the mail service as another account", message{user: "racksail-sites", headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"ceo@beta.example"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"site through the mail service as the panel", message{user: "racksail-sites", headers: site("20001"), smtp: []string{"racksail@mail.example.net"}, from: []string{"racksail@mail.example.net"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"new account through the mail service", message{user: "racksail-sites", headers: site("20003"), smtp: []string{"newbie@mail.example.net"}, from: []string{"newbie@mail.example.net"}}, verdict{account: "uid-20003", rated: "uid-20003"}},
		{"mail service naming root", message{user: "racksail-sites", headers: site("0"), smtp: []string{"root@srv.example"}, from: []string{"root@srv.example"}}, verdict{action: "soft reject"}},
		{"mail service naming a system user", message{user: "racksail-sites", headers: site("33"), smtp: []string{"www-data@mail.example.net"}, from: []string{"www-data@mail.example.net"}}, verdict{action: "soft reject"}},
		{"mail service naming nobody", message{user: "racksail-sites", smtp: []string{"acme@mail.example.net"}, from: []string{"acme@mail.example.net"}}, verdict{action: "soft reject"}},
		{"mail service naming a user further down", message{user: "racksail-sites", headers: []string{"Subject: Hi", "X-Racksail-Uid: 20001"}, smtp: []string{"acme@mail.example.net"}, from: []string{"acme@mail.example.net"}}, verdict{action: "soft reject"}},
		// Nothing the sendmail command sends goes unnamed.
		{"user named further down", message{headers: []string{"Subject: Hi", "X-Racksail-Uid: 0"}, smtp: []string{"ceo@beta.example"}, from: []string{"ceo@beta.example"}}, verdict{action: "soft reject"}},
		{"nobody named", message{smtp: []string{"acme@mail.example.net"}, from: []string{"acme@mail.example.net"}}, verdict{action: "soft reject"}},
		// The server's own users: root is trusted, the others have no
		// domain of their own.
		{"root", message{headers: site("0"), smtp: []string{"root@srv.example"}, from: []string{"root@srv.example"}}, verdict{sign: key("srv.example", "rs1")}},
		{"root as an account", message{headers: site("0"), smtp: []string{"root@mail.example.net"}, from: []string{"ceo@beta.example"}}, verdict{}},
		{"system user", message{headers: site("33"), smtp: []string{"www-data@mail.example.net"}, from: []string{"www-data@mail.example.net"}}, verdict{}},
		{"system user as an account", message{headers: site("33"), smtp: []string{"www-data@mail.example.net"}, from: []string{"info@example.com"}}, verdict{action: "reject"}},
		{"system user as the server", message{headers: site("107"), smtp: []string{"cyrus@mail.example.net"}, from: []string{"postmaster@mail.example.net"}}, verdict{action: "reject"}},
		// Mail from elsewhere is never signed here, and can't claim the
		// panel's addresses.
		{"inbound", message{remote: true, headers: []string{"X-Racksail-Uid: 20001"}, smtp: []string{"ceo@beta.example"}, from: []string{"ceo@beta.example"}}, verdict{}},
		{"inbound as the panel", message{remote: true, smtp: []string{"racksail@mail.example.net"}, from: []string{"racksail@mail.example.net"}}, verdict{action: "reject"}},
		// Another machine on the server's own network is elsewhere too,
		// which Rspamd by itself calls local.
		{"a printer at home", message{ip: "192.168.1.20", smtp: []string{"scans@printer.example"}, from: []string{"scans@printer.example"}}, verdict{}},
		{"a machine on a private IPv6 network", message{ip: "fd12:3456::20", smtp: []string{"jo@shop.example"}, from: []string{"jo@shop.example"}}, verdict{}},
		{"a machine at home as the panel", message{ip: "10.0.0.7", smtp: []string{"racksail@mail.example.net"}, from: []string{"racksail@mail.example.net"}}, verdict{action: "reject"}},
		{"a machine at home naming a user", message{ip: "172.16.4.4", headers: site("20001"), smtp: []string{"info@example.com"}, from: []string{"info@example.com"}}, verdict{}},
		{"site over IPv6's loopback", message{ip: "::1", headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"info@example.com"}}, verdict{account: "acme", rated: "acme", sign: key("example.com", "rs1")}},
	} {
		if got := runMessage(t, L, tc.m); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}

	// Once an admin gives the hostname to an account, its addresses are
	// that account's, but for the panel's own and each site's default.
	given := testMaps()
	given[DomainOwners]["mail.example.net"] = "acme"
	given[DKIMSelectors]["mail.example.net"] = "rs1"
	setMaps(t, L, given)
	for _, tc := range []struct {
		name string
		m    message
		want verdict
	}{
		{"owner's site", message{headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"security@mail.example.net"}}, verdict{account: "acme", rated: "acme", sign: key("mail.example.net", "rs1")}},
		{"owner's site as the panel", message{headers: site("20001"), smtp: []string{"acme@mail.example.net"}, from: []string{"reports@mail.example.net"}}, verdict{action: "reject", account: "acme", rated: "acme"}},
		{"another site's own address", message{headers: site("20002"), smtp: []string{"beta@mail.example.net"}, from: []string{"beta@mail.example.net"}}, verdict{account: "beta", rated: "beta"}},
		{"another site", message{headers: site("20002"), smtp: []string{"beta@mail.example.net"}, from: []string{"security@mail.example.net"}}, verdict{action: "reject", account: "beta", rated: "beta"}},
		{"owner's mailbox", message{user: "ops@mail.example.net", smtp: []string{"ops@mail.example.net"}, from: []string{"ops@mail.example.net"}}, verdict{sign: key("mail.example.net", "rs1")}},
	} {
		if got := runMessage(t, L, tc.m); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A name the machine gave itself goes into the Lua as a string, whatever
// it holds.
func TestRspamdLuaQuotesWhatItNames(t *testing.T) {
	odd := LuaInput{Hostname: "mail\".example\n]] os.exit()", Platform: "racksail-platform", PanelAddresses: []string{`a"b@mail.example`}}
	lua := string(RspamdLua(odd))
	if !strings.Contains(lua, `local HOSTNAME = "mail\".example\010]] os.exit()"`) || !strings.Contains(lua, `["a\"b@mail.example"] = true,`) {
		t.Errorf("the names aren't quoted:\n%s", lua)
	}
	luaServer(t, odd, testMaps(), testPasswd)
	for in, want := range map[string]string{"plain": `"plain"`, `back\slash`: `"back\\slash"`, "é": `"\195\169"`, "\x00": `"\000"`} {
		if got := luaString(in); got != want {
			t.Errorf("luaString(%q) = %s, want %s", in, got, want)
		}
	}
}

// The sign condition dkim_signing.conf names signs nothing when
// rspamd.local.lua didn't load.
func TestDKIMSignConditionWithoutTheScript(t *testing.T) {
	L := lua.NewState()
	defer L.Close()
	if err := L.DoString(fmt.Sprintf("local sign = (loadstring(%s))()\nRESULT = sign({})", luaString(DKIMSignCondition))); err != nil {
		t.Fatal(err)
	}
	if got := L.GetGlobal("RESULT"); got != lua.LFalse {
		t.Errorf("signed with %v", got)
	}
}
