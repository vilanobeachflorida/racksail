package render

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"sort"
	"strings"
)

// What other servers and mail clients fetch from the edge about a domain:
// its MTA-STS policy, Thunderbird's autoconfig, Outlook's autodiscover and
// Apple's configuration profiles.

// Mail client ports.
const (
	PortIMAPS       = 993
	PortIMAP        = 143
	PortPOP3S       = 995
	PortPOP3        = 110
	PortSubmission  = 587
	PortSubmissions = 465
	PortSieve       = 4190
)

// ClientSetup is what a mail client needs to know of a domain.
type ClientSetup struct {
	Domain   string
	Hostname string
	// DisplayName names the provider in the client's account screens.
	DisplayName string
	POP3        bool
}

// MTASTSPolicy renders a domain's MTA-STS policy (RFC 8461): other servers
// may only send to the MX, the mail hostname, over TLS with a valid
// certificate, or report when they can't in testing mode.
func MTASTSPolicy(mode, mx string, maxAgeDays int) []byte {
	return []byte(fmt.Sprintf("version: STSv1\nmode: %s\nmx: %s\nmax_age: %d\n", mode, mx, maxAgeDays*86400))
}

// MTASTSID is the policy's ID, which the _mta-sts TXT record carries and
// changes whenever the policy does.
func MTASTSID(policy []byte) string {
	sum := sha256.Sum256(policy)
	return hex.EncodeToString(sum[:])[:20]
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Autoconfig renders Thunderbird's config-v1.1.xml for a domain, which
// Thunderbird fetches from autoconfig.<domain> and fills the address into.
func Autoconfig(c ClientSetup) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<clientConfig version="1.1">` + "\n")
	fmt.Fprintf(&b, "  <emailProvider id=\"%s\">\n", xmlEscape(c.Domain))
	fmt.Fprintf(&b, "    <domain>%s</domain>\n", xmlEscape(c.Domain))
	fmt.Fprintf(&b, "    <displayName>%s</displayName>\n", xmlEscape(c.DisplayName))
	fmt.Fprintf(&b, "    <displayShortName>%s</displayShortName>\n", xmlEscape(c.Domain))
	server := func(direction, typ string, port int, socket string) {
		fmt.Fprintf(&b, "    <%sServer type=\"%s\">\n", direction, typ)
		fmt.Fprintf(&b, "      <hostname>%s</hostname>\n", xmlEscape(c.Hostname))
		fmt.Fprintf(&b, "      <port>%d</port>\n", port)
		fmt.Fprintf(&b, "      <socketType>%s</socketType>\n", socket)
		b.WriteString("      <authentication>password-cleartext</authentication>\n")
		b.WriteString("      <username>%EMAILADDRESS%</username>\n")
		fmt.Fprintf(&b, "    </%sServer>\n", direction)
	}
	server("incoming", "imap", PortIMAPS, "SSL")
	server("incoming", "imap", PortIMAP, "STARTTLS")
	if c.POP3 {
		server("incoming", "pop3", PortPOP3S, "SSL")
	}
	server("outgoing", "smtp", PortSubmissions, "SSL")
	server("outgoing", "smtp", PortSubmission, "STARTTLS")
	b.WriteString("  </emailProvider>\n")
	b.WriteString("</clientConfig>\n")
	return []byte(b.String())
}

// Autodiscover renders the plain old XML answer Outlook gets from
// autodiscover.<domain>. Outlook signs in with the address it asked about,
// so the answer is the same for every mailbox of the domain.
func Autodiscover(c ClientSetup) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString(`<Autodiscover xmlns="http://schemas.microsoft.com/exchange/autodiscover/responseschema/2006">` + "\n")
	b.WriteString(`  <Response xmlns="http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a">` + "\n")
	b.WriteString("    <Account>\n      <AccountType>email</AccountType>\n      <Action>settings</Action>\n")
	protocol := func(typ string, port int, ssl string) {
		b.WriteString("      <Protocol>\n")
		fmt.Fprintf(&b, "        <Type>%s</Type>\n        <Server>%s</Server>\n        <Port>%d</Port>\n", typ, xmlEscape(c.Hostname), port)
		b.WriteString("        <DomainRequired>off</DomainRequired>\n        <SPA>off</SPA>\n")
		fmt.Fprintf(&b, "        <SSL>%s</SSL>\n        <AuthRequired>on</AuthRequired>\n", ssl)
		b.WriteString("      </Protocol>\n")
	}
	protocol("IMAP", PortIMAPS, "on")
	protocol("SMTP", PortSubmissions, "on")
	b.WriteString("    </Account>\n  </Response>\n</Autodiscover>\n")
	return []byte(b.String())
}

// AutodiscoverJSON answers newer Outlooks, which ask where the XML answer
// is first.
func AutodiscoverJSON(domain string) []byte {
	return []byte(fmt.Sprintf(`{"Protocol":"AutodiscoverV1","Url":"https://autodiscover.%s/autodiscover/autodiscover.xml"}`+"\n", domain))
}

// AppleProfile is one mailbox's account in an Apple configuration profile.
type AppleProfile struct {
	ClientSetup
	// Address and Name fill the account in; empty asks on the device.
	Address string
	Name    string
	// Identifier is the profile's reverse-DNS identifier, and UUID its and
	// the account's UUIDs, chosen by the caller so a profile installed again
	// replaces the first.
	Identifier string
	UUID       string
	AccountID  string
}

func plistString(key, value string) string {
	return "    <key>" + key + "</key>\n    <string>" + xmlEscape(value) + "</string>\n"
}

// MobileConfig renders an Apple configuration profile that adds a mail
// account to an iPhone, iPad or Mac. The device asks for the password.
func MobileConfig(p AppleProfile) []byte {
	var account strings.Builder
	fields := map[string]string{
		"EmailAccountDescription":                p.Domain,
		"EmailAccountType":                       "EmailTypeIMAP",
		"IncomingMailServerAuthentication":       "EmailAuthPassword",
		"IncomingMailServerHostName":             p.Hostname,
		"OutgoingMailServerAuthentication":       "EmailAuthPassword",
		"OutgoingMailServerHostName":             p.Hostname,
		"PayloadDescription":                     "Mail for " + p.Domain,
		"PayloadDisplayName":                     "Mail",
		"PayloadIdentifier":                      p.Identifier + ".mail",
		"PayloadType":                            "com.apple.mail.managed",
		"PayloadUUID":                            p.AccountID,
		"EmailAccountName":                       p.Name,
		"EmailAddress":                           p.Address,
		"IncomingMailServerUsername":             p.Address,
		"OutgoingMailServerUsername":             p.Address,
		"OutgoingPasswordSameAsIncomingPassword": "",
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	account.WriteString("   <dict>\n")
	for _, k := range keys {
		switch {
		case k == "OutgoingPasswordSameAsIncomingPassword":
			account.WriteString("    <key>" + k + "</key>\n    <true/>\n")
		case fields[k] == "":
		default:
			account.WriteString(plistString(k, fields[k]))
		}
	}
	for _, kv := range []struct {
		key  string
		port int
	}{{"IncomingMailServerPortNumber", PortIMAPS}, {"OutgoingMailServerPortNumber", PortSubmissions}} {
		fmt.Fprintf(&account, "    <key>%s</key>\n    <integer>%d</integer>\n", kv.key, kv.port)
	}
	account.WriteString("    <key>IncomingMailServerUseSSL</key>\n    <true/>\n")
	account.WriteString("    <key>OutgoingMailServerUseSSL</key>\n    <true/>\n")
	account.WriteString("    <key>PayloadVersion</key>\n    <integer>1</integer>\n")
	account.WriteString("   </dict>\n")

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	b.WriteString("  <key>PayloadContent</key>\n  <array>\n" + account.String() + "  </array>\n")
	b.WriteString(strings.ReplaceAll(plistString("PayloadDescription", "Sets up mail for "+p.Domain), "    ", "  "))
	b.WriteString(strings.ReplaceAll(plistString("PayloadDisplayName", p.DisplayName+" mail"), "    ", "  "))
	b.WriteString(strings.ReplaceAll(plistString("PayloadIdentifier", p.Identifier), "    ", "  "))
	b.WriteString("  <key>PayloadRemovalDisallowed</key>\n  <false/>\n")
	b.WriteString(strings.ReplaceAll(plistString("PayloadType", "Configuration"), "    ", "  "))
	b.WriteString(strings.ReplaceAll(plistString("PayloadUUID", p.UUID), "    ", "  "))
	b.WriteString("  <key>PayloadVersion</key>\n  <integer>1</integer>\n")
	b.WriteString("</dict>\n</plist>\n")
	return []byte(b.String())
}

// ProfileUUID derives a stable UUID from parts, so a profile for the same
// mailbox keeps its identity.
func ProfileUUID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	h := hex.EncodeToString(sum[:16])
	// Version 5 style: the version and variant bits set as UUIDs have them.
	b := []byte(h)
	b[12] = '5'
	b[16] = "89ab"[sum[8]&3]
	return strings.ToUpper(fmt.Sprintf("%s-%s-%s-%s-%s", b[0:8], b[8:12], b[12:16], b[16:20], b[20:32]))
}
