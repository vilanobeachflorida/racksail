package render

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Rspamd's configuration: the local.d files that make it Postfix's milter,
// keep its statistics in Valkey, sign mail with the domains' DKIM keys,
// hold mail over the quarantine score, refuse mail over the reject score,
// apply the server's allow and block lists, and tag mail sites send with
// their account, which their sending rate is counted by.

// RspamdMaps are the maps Rspamd reads, which reconcilers assemble from
// files each resource keeps in the directory of the same name with .d.
const (
	RspamdMapDir      = Generated + "/rspamd"
	DKIMSelectors     = DKIMDir + "/selectors.map"
	DKIMSelectorsDir  = DKIMDir + "/selectors.d"
	AccountUIDs       = RspamdMapDir + "/uids.map"
	AccountUIDsDir    = RspamdMapDir + "/uids.d"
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
	signing := Patched{
		"enabled": true, "sign_authenticated": true, "sign_local": true, "use_domain": "header", "use_redis": false,
		"try_fallback": false, "allow_hdrfrom_mismatch": false, "allow_username_mismatch": true,
		"path": DKIMDir + "/$domain.$selector.key", "selector_map": DKIMSelectors,
	}
	arc := Patched{
		"enabled": true, "sign_authenticated": false, "sign_local": false, "sign_inbound": true, "use_domain": "recipient",
		"use_redis": false, "try_fallback": false, "allow_username_mismatch": true,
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
		"options.inc": Patched{"local_addrs": []any{"127.0.0.0/8", "::1"}},
		"redis.conf":  Patched{"servers": s.Valkey, "timeout": "5s"},
		"worker-proxy.inc": Patched{
			"bind_socket": strings.TrimPrefix(RspamdMilter, "inet:"), "milter": true, "timeout": "120s", "count": 2,
			"discard_on_reject": false, "quarantine_on_reject": false, "reject_message": "Spam message rejected",
			"upstream": Patched{"local": Patched{"default": true, "self_scan": true}},
		},
		"worker-controller.inc": Patched{"bind_socket": RspamdController + " mode=0600 owner=_rspamd"},
		"actions.conf":          actions,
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

var (
	rspamdFilePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,60}\.(conf|inc)$`)
	uclKeyPattern     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,100}$`)
)

// CheckRspamd checks Rspamd's settings as a hook left them: file names
// local.d has, keys UCL reads, and the milter and the controller where
// Postfix and the panel expect them.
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
	if p, ok := doc["worker-proxy.inc"].(map[string]any); !ok || scalar(p["bind_socket"]) != strings.TrimPrefix(RspamdMilter, "inet:") {
		errs = append(errs, errors.New("the milter has to listen where Postfix asks it"))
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
		b.WriteString(header(rspamdConfComment))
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

// RspamdLua is rspamd.local.lua: it finds the account of mail a site sent
// through the local mail command, by the user Postfix's pickup recorded,
// tags it with the account, refuses senders at another account's domains,
// and offers the account to the rate limit as a selector.
func RspamdLua() []byte {
	return []byte(header(rspamdLuaComment) + `
local lua_selectors = require "lua_selectors"

local uids = rspamd_config:add_map({
  type = "map", url = "file://` + AccountUIDs + `",
  description = "Racksail accounts by Linux user ID",
})
local owners = rspamd_config:add_map({
  type = "map", url = "file://` + DomainOwners + `",
  description = "Racksail accounts by mail domain",
})

-- Postfix's pickup writes who submitted a message into the first Received
-- header: "by mail.example.com (Postfix, from userid 20001)".
local function local_account(task)
  if task:get_user() then
    return nil
  end
  local received = task:get_header_full("Received")
  if not received or not received[1] then
    return nil
  end
  local uid = string.match(received[1].decoded or received[1].value or "", "%(Postfix, from userid (%d+)%)")
  if not uid then
    return nil
  end
  return uids:get_key(uid)
end

lua_selectors.register_extractor(rspamd_config, "racksail_account", {
  get_value = function(task, args)
    local account = local_account(task)
    if account then
      return account, "string"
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
  description = "Mail a site sent, tagged with its account",
  callback = function(task)
    local account = local_account(task)
    if not account then
      return
    end
    task:insert_result("RACKSAIL_LOCAL_ACCOUNT", 1.0, account)
    task:set_milter_reply({ add_headers = { ["X-Racksail-Account"] = account } })
    local from = task:get_from("smtp")
    if from and from[1] and from[1].domain then
      local owner = owners:get_key(string.lower(from[1].domain))
      if owner and owner ~= account then
        task:set_pre_result("reject", "The sender's domain belongs to another account")
      end
    end
  end,
})
`)
}

// RspamdFiles lists the local.d files Racksail writes for Rspamd.
func RspamdFiles() []string { return sortedKeys(RspamdDoc(Server{})) }
