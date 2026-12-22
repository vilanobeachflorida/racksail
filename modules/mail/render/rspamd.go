package render

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Rspamd's configuration: the local.d files that make it Postfix's milter,
// keep its statistics in Valkey, sign mail with the domains' DKIM keys,
// hold mail over the quarantine score, refuse mail over the reject score,
// apply the server's allow and block lists, and tag mail sites send with
// their account, which their sending rate is counted by. Who sent a
// message, and so whether it may claim a domain and be signed as it, is
// worked out in rspamd.local.lua (RspamdLua).

// RspamdMaps are the maps Rspamd reads, which reconcilers assemble from
// files each resource keeps in the directory of the same name with .d.
const (
	RspamdMapDir      = Generated + "/rspamd"
	DKIMSelectors     = DKIMDir + "/selectors.map"
	DKIMSelectorsDir  = DKIMDir + "/selectors.d"
	AccountUIDs       = RspamdMapDir + "/uids.map"
	DomainOwners      = RspamdMapDir + "/domains.map"
	DomainOwnersDir   = RspamdMapDir + "/domains.d"
	AllowedSenders    = RspamdMapDir + "/allow_from.map"
	AllowedDomains    = RspamdMapDir + "/allow_domain.map"
	BlockedSenders    = RspamdMapDir + "/block_from.map"
	BlockedDomains    = RspamdMapDir + "/block_domain.map"
	RspamdLocalLua    = "/etc/rspamd/rspamd.local.lua"
	rspamdLuaComment  = "--"
	rspamdConfComment = "#"
)

// ServerOwner stands for the server in Rspamd's maps: the owner of the
// mail domains no account has, and of the mail hostname while no account
// has it. No account's short name starts with an underscore.
const ServerOwner = "_server"

// AccountHeader is the header Rspamd tags what a site sends with the
// sendmail command with, naming its account.
const AccountHeader = "X-Racksail-Account"

// DKIMSignCondition is dkim_signing's sign_condition: whether, and with
// which key, a message is signed is racksail_dkim_sign's to say, which
// rspamd.local.lua defines. Without it nothing is signed.
const DKIMSignCondition = `return function(task) if type(racksail_dkim_sign) ~= "function" then return false end ` +
	`return racksail_dkim_sign(task) end`

// DKIMKeyPath is where a domain's key for a selector is kept.
func DKIMKeyPath(domain, selector string) string {
	return DKIMDir + "/" + domain + "." + selector + ".key"
}

// RspamdDoc is Rspamd's local settings as a document: each local.d file's
// settings by its name.
func RspamdDoc(s Server) Patched {
	actions := Patched{
		"add_header": s.Spam.JunkScore,
		"quarantine": s.Spam.QuarantineScore,
		"reject":     s.Spam.RejectScore,
		"greylist":   nil,
	}
	if s.Spam.Greylisting {
		actions["greylist"] = max(s.Spam.JunkScore-2, 1)
	}
	// The condition decides every signature; should it be missing,
	// Rspamd's own rules would sign nothing either.
	signing := Patched{
		"enabled": true, "sign_condition": DKIMSignCondition,
		"sign_authenticated": false, "sign_local": false, "sign_inbound": false,
		"use_redis": false, "try_fallback": false,
		"path": DKIMDir + "/$domain.$selector.key", "selector_map": DKIMSelectors,
	}
	arc := Patched{
		"enabled": true, "sign_authenticated": false, "sign_local": false, "sign_inbound": true, "use_domain": "recipient",
		"use_redis": false, "try_fallback": false, "allow_username_mismatch": true, "use_esld": false,
		"path": DKIMDir + "/$domain.$selector.key", "selector_map": DKIMSelectors,
	}
	multimap := Patched{}
	for name, m := range map[string]struct{ filter, file, action string }{
		"RACKSAIL_ALLOWED_SENDER": {"email:addr", AllowedSenders, "accept"},
		"RACKSAIL_ALLOWED_DOMAIN": {"email:domain", AllowedDomains, "accept"},
		"RACKSAIL_BLOCKED_SENDER": {"email:addr", BlockedSenders, "reject"},
		"RACKSAIL_BLOCKED_DOMAIN": {"email:domain", BlockedDomains, "reject"},
	} {
		multimap[name] = Patched{
			"type": "from", "filter": m.filter, "map": "file://" + m.file, "prefilter": true, "action": m.action,
			"description": "The mail server's " + strings.ToLower(strings.TrimPrefix(name, "RACKSAIL_")) + " list",
		}
	}
	return Patched{
		// Times are seconds: a string with a unit is a time only without
		// quotes, and Rspamd refuses its whole configuration over a quoted
		// one.
		"redis.conf": Patched{"servers": s.Valkey, "timeout": 5},
		"worker-proxy.inc": Patched{
			"bind_socket": milterBind, "milter": true, "timeout": 120, "count": 2,
			"discard_on_reject": false, "quarantine_on_reject": false, "reject_message": "Spam message rejected",
			"upstream": Patched{"local": Patched{"default": true, "self_scan": true}},
		},
		"worker-controller.inc": Patched{"bind_socket": RspamdController + " mode=0600 owner=_rspamd"},
		// The milter scans for itself; the normal worker would answer
		// anyone on the server, signatures included.
		"worker-normal.inc": Patched{"enabled": false},
		"actions.conf":      actions,
		"milter_headers.conf": Patched{
			"use":                   []any{"x-spamd-bar", "x-spam-level", "x-spam-status", "authentication-results"},
			"extended_spam_headers": false, "skip_local": false, "skip_authenticated": true,
			"authenticated_headers": []any{"authentication-results"},
			"routines":              Patched{"x-spam-level": Patched{"char": "*"}},
		},
		"classifier-bayes.conf": Patched{"backend": "redis", "autolearn": true, "new_schema": true, "expire": 8640000},
		"greylist.conf":         Patched{"enabled": s.Spam.Greylisting},
		"dkim_signing.conf":     signing,
		"arc.conf":              arc,
		"multimap.conf":         multimap,
		"ratelimit.conf": Patched{"rates": Patched{"racksail_local": Patched{
			"selector": "racksail_account",
			"bucket":   Patched{"burst": max(s.LocalPerHour/10, 5), "rate": fmt.Sprintf("%d / 1h", s.LocalPerHour)},
		}}},
	}
}

// milterBind is where Rspamd's milter listens: for whoever reaches it,
// which its directory leaves to Postfix.
const milterBind = RspamdMilterSocket + " mode=0666"

var (
	rspamdFilePattern = lazyregexp.New(`^[a-z][a-z0-9_-]{0,60}\.(conf|inc)$`)
	uclKeyPattern     = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,100}$`)
)

// CheckRspamd checks Rspamd's settings as a hook left them: file names
// local.d has, keys UCL reads, the milter and the controller where
// Postfix and the panel expect them, and DKIM signing as the module
// decides it.
func CheckRspamd(doc Patched) error {
	var errs []error
	for _, f := range sortedKeys(doc) {
		if !rspamdFilePattern.MatchString(f) {
			errs = append(errs, fmt.Errorf("%q isn't a file of Rspamd's local settings", f))
			continue
		}
		obj, ok := doc[f].(map[string]any)
		if !ok {
			errs = append(errs, fmt.Errorf("%s isn't a table", f))
			continue
		}
		if err := checkUCL(f, obj); err != nil {
			errs = append(errs, err)
		}
	}
	if p, ok := doc["worker-proxy.inc"].(map[string]any); !ok || scalar(p["bind_socket"]) != milterBind {
		errs = append(errs, errors.New("the milter has to listen where Postfix asks it, for Postfix alone"))
	}
	if n, ok := doc["worker-normal.inc"].(map[string]any); !ok || scalar(n["enabled"]) != "no" {
		errs = append(errs, errors.New("rspamd's normal worker stays off: it would check and sign messages for anyone on the server"))
	}
	// Who may sign as a domain isn't a setting to patch: a hook could let
	// one account sign as another's domain.
	if d, ok := doc["dkim_signing.conf"].(map[string]any); !ok || scalar(d["sign_condition"]) != DKIMSignCondition ||
		scalar(d["sign_authenticated"]) != "no" || scalar(d["sign_local"]) != "no" || scalar(d["sign_inbound"]) != "no" ||
		d["sign_networks"] != nil || d["signing_table"] != nil || d["use_http_headers"] != nil {
		errs = append(errs, errors.New("dkim_signing.conf decides who may sign as which domain as the module writes it"))
	}
	// Rspamd signs in to its Valkey with a password the plan adds after
	// the hooks, which must not send it anywhere else.
	if r, ok := doc["redis.conf"].(map[string]any); ok {
		if scalar(r["servers"]) != ValkeySocket {
			errs = append(errs, errors.New("rspamd has to keep its statistics in the mail server's own Valkey"))
		}
		if _, set := r["password"]; set {
			errs = append(errs, errors.New("the password of Rspamd's Valkey isn't a setting to patch"))
		}
	}
	return errors.Join(errs...)
}

// WithValkeyPassword adds the password of Rspamd's Valkey to its
// settings once the system hooks have patched them, so no hook sees it.
func WithValkeyPassword(doc Patched, password string) Patched {
	out := maps.Clone(doc)
	redis, _ := doc["redis.conf"].(map[string]any)
	withPassword := Patched{"password": password}
	maps.Copy(withPassword, redis)
	withPassword["password"] = password
	out["redis.conf"] = withPassword
	return out
}

// RspamdSecretFile is the local.d file that holds a secret, which only
// Rspamd reads.
const RspamdSecretFile = "redis.conf"

func checkUCL(where string, obj map[string]any) error {
	for k, v := range obj {
		if !uclKeyPattern.MatchString(k) {
			return fmt.Errorf("%s: %q isn't a key Rspamd reads", where, k)
		}
		switch x := v.(type) {
		case map[string]any:
			if err := checkUCL(where+" "+k, x); err != nil {
				return err
			}
		case string:
			if strings.ContainsAny(x, "\r\n\x00") {
				return fmt.Errorf("%s: %s must be one line", where, k)
			}
		}
	}
	return nil
}

// uclValue writes a value as UCL.
func uclValue(b *strings.Builder, v any, indent string) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case string:
		b.WriteString(strconv.Quote(x))
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case []any:
		b.WriteString("[")
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			uclValue(b, item, indent)
		}
		b.WriteString("]")
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		uclValue(b, items, indent)
	case map[string]any:
		b.WriteString("{\n")
		writeUCL(b, x, indent+"  ")
		b.WriteString(indent + "}")
	default:
		b.WriteString(scalar(v))
	}
}

func writeUCL(b *strings.Builder, obj map[string]any, indent string) {
	for _, k := range sortedKeys(obj) {
		v := obj[k]
		b.WriteString(indent + k)
		if m, ok := v.(map[string]any); ok {
			b.WriteString(" ")
			uclValue(b, m, indent)
			b.WriteString("\n")
			continue
		}
		b.WriteString(" = ")
		uclValue(b, v, indent)
		b.WriteString(";\n")
	}
}

// WriteRspamd writes each local.d file, by its name.
func WriteRspamd(doc Patched) map[string][]byte {
	out := map[string][]byte{}
	for _, f := range sortedKeys(doc) {
		obj, _ := doc[f].(map[string]any)
		var b strings.Builder
		b.WriteString(patchableHeader(rspamdConfComment))
		writeUCL(&b, obj, "")
		out[f] = []byte(b.String())
	}
	return out
}

// SenderMaps are the server's allow and block lists as Rspamd's maps: the
// addresses and the domains of each list, by map file.
func SenderMaps(allow, block []string) map[string][]byte {
	split := func(list []string) (addrs, domains []string) {
		for _, s := range list {
			if d, ok := strings.CutPrefix(s, "@"); ok {
				domains = append(domains, d)
			} else {
				addrs = append(addrs, s)
			}
		}
		slices.Sort(addrs)
		slices.Sort(domains)
		return addrs, domains
	}
	lines := func(list []string) []byte {
		var b strings.Builder
		b.WriteString(header(rspamdConfComment))
		for _, l := range list {
			b.WriteString(l + "\n")
		}
		return []byte(b.String())
	}
	aa, ad := split(allow)
	ba, bd := split(block)
	return map[string][]byte{AllowedSenders: lines(aa), AllowedDomains: lines(ad), BlockedSenders: lines(ba), BlockedDomains: lines(bd)}
}

// MapEntry is one line of a map an assembled file holds, such as a
// domain's signing selector.
func MapEntry(key, value string) []byte { return []byte(key + " " + value + "\n") }

// LuaInput is what rspamd.local.lua depends on.
type LuaInput struct {
	// Hostname is the mail hostname, where sites' default senders are.
	Hostname string
	// Platform is the sign-in the panel sends its own mail with, and
	// PanelAddresses the addresses it sends from and takes reports at,
	// which nobody else may send from.
	Platform       string
	PanelAddresses []string
}

// luaString writes s as a Lua string, every byte outside printable ASCII
// as an escape.
func luaString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' || c == '"':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c > 0x7e:
			fmt.Fprintf(&b, "\\%03d", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// RspamdLua is rspamd.local.lua. It works out who sent each message, from
// what only the server writes: a mailbox or the panel signed in; Cyrus
// signed in for the mailbox the policy service names in the first header;
// the user who ran Postfix's sendmail, whom Postfix names in the first
// header (LocalHeaderChecksFile); or the user of an account who ran
// Racksail's sendmail, whom the mail service, signed in as
// mailauth.SitesSender, names there (mailauth.Sendmail). A site's mail is
// tagged with its account, counted toward its rate and refused when its
// envelope or its From header claims a domain of another account or of
// the server; a mailbox's, and what Cyrus writes for it, is refused a From
// header at another account's domain; only the panel sends from its own
// addresses.
// racksail_dkim_sign then signs a message as its From domain only when
// whoever sent it may send as that domain; what came from elsewhere, and
// what a filter redirects, isn't signed.
func RspamdLua(in LuaInput) []byte {
	var panel strings.Builder
	addrs := make([]string, len(in.PanelAddresses))
	for i, a := range in.PanelAddresses {
		addrs[i] = strings.ToLower(a)
	}
	slices.Sort(addrs)
	for _, a := range slices.Compact(addrs) {
		panel.WriteString("  [" + luaString(a) + "] = true,\n")
	}
	return []byte(header(rspamdLuaComment) + `
local lua_selectors = require "lua_selectors"

local uids = rspamd_config:add_map({
  type = "map", url = ` + luaString("file://"+AccountUIDs) + `,
  description = "Racksail accounts by Linux user ID",
})
local owners = rspamd_config:add_map({
  type = "map", url = ` + luaString("file://"+DomainOwners) + `,
  description = "Racksail accounts by mail domain",
})
local selectors = rspamd_config:add_map({
  type = "map", url = ` + luaString("file://"+DKIMSelectors) + `,
  description = "The DKIM selector each mail domain signs with",
})

local ACCOUNT_UID_MIN, ACCOUNT_UID_MAX = ` + fmt.Sprint(system.AccountUIDMin) + `, ` + fmt.Sprint(system.AccountUIDMax) + `
local SERVER = ` + luaString(ServerOwner) + `
local HOSTNAME = ` + luaString(strings.ToLower(in.Hostname)) + `
local PLATFORM = ` + luaString(strings.ToLower(in.Platform)) + `
local SIEVE = ` + luaString(mailauth.SieveSender) + `
local JMAP = ` + luaString(mailauth.JMAPSender) + `
local SITES = ` + luaString(mailauth.SitesSender) + `
local UID_HEADER = ` + luaString(UIDHeader) + `
local MAILBOX_HEADER = ` + luaString(mailauth.MailboxHeader) + `
local ACCOUNT_HEADER = ` + luaString(AccountHeader) + `
local DKIM_KEYS = ` + luaString(DKIMDir) + `
-- The panel's own addresses, which only the panel sends from.
local PANEL = {
` + panel.String() + `}

-- The value of the message's first header, when it has the name given.
-- Only the server writes there: what Postfix adds goes ahead of the
-- message's own headers, and the Received header it writes first is the
-- one milters never see.
local function first_header(task, name)
  local headers = task:get_headers()
  local first = headers and headers[1]
  if not first or string.lower(first.name or "") ~= string.lower(name) then
    return nil
  end
  local value = string.match(first.value or "", "^%s*(.-)%s*$")
  if value == "" then
    return nil
  end
  return value
end

local function domain_of(address)
  return string.match(address or "", "@([^@]+)$")
end

-- The account a domain belongs to: its mail domain's, or the server's for
-- the mail hostname while no account has it.
local function owner_of(domain)
  if not domain or domain == "" then
    return nil
  end
  domain = string.lower(domain)
  local owner = owners:get_key(domain)
  if owner then
    return owner
  end
  if domain == HOSTNAME then
    return SERVER
  end
  return nil
end

-- The login of the user with an ID, from /etc/passwd.
local function login_of(uid)
  local f = io.open("/etc/passwd", "r")
  if not f then
    return nil
  end
  for line in f:lines() do
    local name, id = string.match(line, "^([^:]+):[^:]*:(%d+):")
    if name and id == uid then
      f:close()
      return name
    end
  end
  f:close()
  return nil
end

-- Whether an address is the server's own loopback, which Postfix gives
-- what the sendmail command sends. Rspamd calls every private address
-- local, among them other machines on the server's network.
local function is_loopback(ip)
  local text = ip:to_string()
  return text == "::1" or string.match(text, "^127%.") ~= nil
end

-- Who ran a sendmail command, by the user the message's first header
-- names.
local function ran_sendmail(task)
  local uid = first_header(task, UID_HEADER)
  if not uid or not string.match(uid, "^%d+$") then
    return { kind = "unknown" }
  end
  if uid == "0" then
    return { kind = "root", uid = uid }
  end
  local account = uids:get_key(uid)
  local n = tonumber(uid)
  if not account and n >= ACCOUNT_UID_MIN and n <= ACCOUNT_UID_MAX then
    -- An account the map doesn't list yet is an account all the same.
    account = "uid-" .. uid
  end
  local kind = "system"
  if account then
    kind = "site"
  end
  return { kind = kind, account = account, uid = uid, login = login_of(uid) }
end

-- Who sent a message, as a table whose kind is
--   "platform": the panel, signed in;
--   "mailbox": a mailbox signed in, or Cyrus sending what the mailbox's
--     automatic reply or filters wrote, or what a mail app submitted over
--     JMAP, as mailbox of account;
--   "relayed": Cyrus passing on what someone else wrote, which a filter
--     of mailbox redirects;
--   "site": Postfix's sendmail run by an account's user, or Racksail's,
--     which the mail service hands over for them alone;
--   "root": Postfix's sendmail, run by root;
--   "system": Postfix's sendmail, run by another of the server's users;
--   "inbound": another server;
--   "unknown": the server didn't say, which it always does.
local function classify(task)
  local user = task:get_user()
  if user then
    user = string.lower(user)
    if user == PLATFORM then
      return { kind = "platform" }
    end
    if user == SITES then
      local s = ran_sendmail(task)
      local n = tonumber(s.uid or "")
      if s.kind ~= "site" or not n or n < ACCOUNT_UID_MIN or n > ACCOUNT_UID_MAX then
        return { kind = "unknown" }
      end
      return s
    end
    if user == SIEVE or user == JMAP then
      local mailbox = first_header(task, MAILBOX_HEADER)
      if not mailbox or not string.match(mailbox, "^[^@%s]+@[^@%s]+$") then
        return { kind = "unknown" }
      end
      mailbox = string.lower(mailbox)
      local s = { kind = "mailbox", mailbox = mailbox, account = owner_of(domain_of(mailbox)) }
      -- A redirected message carries the Received headers of its way here;
      -- one Cyrus wrote has none milters see.
      if user == SIEVE and task:get_header_full("Received") then
        s.kind = "relayed"
      end
      return s
    end
    return { kind = "mailbox", mailbox = user, account = owner_of(domain_of(user)) }
  end
  -- Port 25 refuses the server's own addresses, and its other ports take
  -- sign-ins alone, so what comes from here unsigned is the sendmail
  -- command's.
  local ip = task:get_from_ip()
  if ip and ip:is_valid() and not is_loopback(ip) then
    return { kind = "inbound" }
  end
  return ran_sendmail(task)
end

local function sender_of(task)
  local s = task:cache_get("racksail_sender")
  if not s then
    s = classify(task)
    task:cache_set("racksail_sender", s)
  end
  return s
end

local function addresses(task, kinds)
  local out = {}
  for _, kind in ipairs(kinds) do
    for _, addr in ipairs(task:get_from(kind) or {}) do
      table.insert(out, addr)
    end
  end
  return out
end

-- The domain of another account, or of the server, that mail run from the
-- sendmail command claims in its envelope or its From header. A message
-- without a sender gets its user's own address at the mail hostname,
-- which stays the user's whoever has the hostname. The server's users
-- other than accounts' have no domain of their own.
local function claimed_by_site(task, s)
  for _, addr in ipairs(addresses(task, { "smtp", "mime" })) do
    local domain = string.lower(addr.domain or "")
    local owner = owner_of(domain)
    if owner and owner ~= s.account then
      local own = domain == HOSTNAME and s.login and string.lower(addr.user or "") == string.lower(s.login)
      if not own then
        return domain
      end
    end
  end
  return nil
end

-- The domain of another account than its mailbox's that a mailbox's From
-- header claims. Postfix holds a signed-in mailbox's envelope to its own
-- addresses, and the policy service what Cyrus submits for JMAP.
local function claimed_by_mailbox(task, s)
  for _, addr in ipairs(addresses(task, { "mime" })) do
    local owner = owner_of(addr.domain)
    if owner and owner ~= s.account then
      return string.lower(addr.domain)
    end
  end
  return nil
end

local function claims_panel(task)
  for _, addr in ipairs(addresses(task, { "smtp", "mime" })) do
    if PANEL[string.lower(addr.addr or "")] then
      return true
    end
  end
  return false
end

-- Why a message is refused, as the action and the reply, or nil.
local function refusal(task, s)
  if s.kind == "unknown" then
    return "soft reject", "The server couldn't tell who sent this message; it will be tried again"
  end
  if s.kind == "inbound" then
    if claims_panel(task) then
      return "reject", "This server's own addresses don't send from elsewhere"
    end
    return nil
  end
  if s.kind ~= "platform" and s.kind ~= "root" and s.kind ~= "relayed" and claims_panel(task) then
    return "reject", "Only the panel sends from its own addresses"
  end
  if s.kind == "mailbox" and claimed_by_mailbox(task, s) then
    return "reject", "The From header's domain belongs to another account"
  end
  if (s.kind == "site" or s.kind == "system") and claimed_by_site(task, s) then
    return "reject", "The sender's domain belongs to another account"
  end
  return nil
end

-- The key dkim_signing signs a message with (its sign_condition): its From
-- domain's, when whoever sent it may send as that domain, which is a
-- domain of its own account for a mailbox and a site, and the envelope's
-- for the panel and root. What came from elsewhere, and what a filter
-- redirects, keeps the signatures it came with; what is refused gets none.
function racksail_dkim_sign(task)
  local s = sender_of(task)
  if refusal(task, s) then
    return false
  end
  local from = task:get_from("mime")
  if not from or #from ~= 1 or not from[1].domain or from[1].domain == "" then
    return false
  end
  local domain = string.lower(from[1].domain)
  local may = false
  if s.kind == "mailbox" or s.kind == "site" then
    may = s.account ~= nil and owner_of(domain) == s.account
  elseif s.kind == "platform" or s.kind == "root" then
    local envelope = task:get_from("smtp")
    may = envelope ~= nil and envelope[1] ~= nil and string.lower(envelope[1].domain or "") == domain
  end
  if not may then
    return false
  end
  local selector = selectors:get_key(domain)
  if not selector then
    return false
  end
  return { domain = domain, selector = selector, key = DKIM_KEYS .. "/" .. domain .. "." .. selector .. ".key" }
end

lua_selectors.register_extractor(rspamd_config, "racksail_account", {
  get_value = function(task, args)
    local s = sender_of(task)
    if s.kind == "site" then
      return s.account, "string"
    end
    return nil
  end,
  description = "The Racksail account whose site sent the message",
})

rspamd_config:register_symbol({
  name = "RACKSAIL_LOCAL_ACCOUNT",
  type = "prefilter",
  priority = 10,
  score = 0.0,
  group = "racksail",
  description = "Who sent the message: mail a site sent is tagged with its account",
  callback = function(task)
    -- Only the server says who sent a message, and what says so goes
    -- before the message leaves.
    local reply = { remove_headers = { [ACCOUNT_HEADER] = 0, [UID_HEADER] = 0, [MAILBOX_HEADER] = 0 } }
    local s = sender_of(task)
    if s.kind == "site" then
      task:insert_result("RACKSAIL_LOCAL_ACCOUNT", 1.0, s.account)
      reply.add_headers = { [ACCOUNT_HEADER] = s.account }
    end
    task:set_milter_reply(reply)
    local action, message = refusal(task, s)
    if action then
      task:set_pre_result(action, message)
    end
  end,
})
`)
}

// RspamdFiles lists the local.d files Racksail writes for Rspamd.
func RspamdFiles() []string { return sortedKeys(RspamdDoc(Server{})) }
