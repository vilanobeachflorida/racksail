package source

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// spfTerms are an SPF policy's terms after its version, or ok false when
// value isn't a TXT record's SPF policy.
func spfTerms(value string) (terms []string, ok bool) {
	terms = strings.Fields(value)
	if len(terms) == 0 || !strings.EqualFold(terms[0], "v=spf1") {
		return nil, false
	}
	return terms, true
}

// qualified splits a term into its qualifier, if it has one, and the rest.
func qualified(term string) (string, string) {
	if term != "" && strings.IndexByte("+-~?", term[0]) >= 0 {
		return term[:1], term[1:]
	}
	return "", term
}

// spfAddress is the address an ip4 or ip6 term names when it names one
// alone, written bare or with its full prefix length.
func spfAddress(mech, arg string) (netip.Addr, bool) {
	addr, bits, prefixed := strings.Cut(arg, "/")
	a, err := netip.ParseAddr(addr)
	switch {
	case err != nil || a.Zone() != "":
		return netip.Addr{}, false
	case mech == "ip4" && !a.Is4(), mech == "ip6" && (!a.Is6() || a.Is4In6()), mech != "ip4" && mech != "ip6":
		return netip.Addr{}, false
	case prefixed && bits != strconv.Itoa(a.BitLen()):
		return netip.Addr{}, false
	}
	return a, true
}

// SPFPointedAt is an SPF policy with its ip4 and ip6 terms of an address
// in from naming the addresses of to of the same family instead, so the
// policy lets the server a domain moves to send its mail, as its A
// records lead there; a term of a family to has no address of goes. Terms
// of networks wider than one address stay. ok is false, and value comes
// back as it was, when it isn't an SPF policy or names none of from.
func SPFPointedAt(value string, from, to []netip.Addr) (string, bool) {
	terms, ok := spfTerms(value)
	if !ok {
		return value, false
	}
	out := []string{terms[0]}
	changed := false
	for i, t := range terms[1:] {
		q, rest := qualified(t)
		mech, arg, _ := strings.Cut(rest, ":")
		mech = strings.ToLower(mech)
		a, ok := spfAddress(mech, arg)
		if !ok || !slices.ContainsFunc(from, func(f netip.Addr) bool { return f.Unmap() == a }) {
			out = append(out, t)
			continue
		}
		changed = true
		for _, n := range to {
			if n = n.Unmap(); n.Is4() != (mech == "ip4") {
				continue
			}
			// Two old addresses may lead to one new one, or the policy
			// may name it already; it names it once.
			term := q + mech + ":" + n.String()
			same := func(o string) bool { return strings.EqualFold(o, term) }
			if !slices.ContainsFunc(out, same) && !slices.ContainsFunc(terms[i+2:], same) {
				out = append(out, term)
			}
		}
	}
	if !changed {
		return value, false
	}
	return strings.Join(out, " "), true
}

// spfNamed are the mechanisms and modifiers whose argument is a domain.
var spfNamed = map[string]byte{"a": ':', "mx": ':', "ptr": ':', "include": ':', "exists": ':', "redirect": '=', "exp": '='}

// SPFRenamed is an SPF policy with the domains its terms name, such as
// include:example.com or a:mail.example.com/24, as rename calls them. ok
// is false, and value comes back as it was, when it isn't an SPF policy or
// rename changes none of them.
func SPFRenamed(value string, rename func(string) string) (string, bool) {
	terms, ok := spfTerms(value)
	if !ok {
		return value, false
	}
	changed := false
	for i, t := range terms[1:] {
		q, rest := qualified(t)
		at := strings.IndexAny(rest, ":=")
		if at < 0 || spfNamed[strings.ToLower(rest[:at])] != rest[at] {
			continue
		}
		domain, cidr := rest[at+1:], ""
		if j := strings.IndexByte(domain, '/'); j >= 0 {
			domain, cidr = domain[:j], domain[j:]
		}
		if to := rename(domain); to != domain && to != "" {
			terms[i+1] = q + rest[:at+1] + to + cidr
			changed = true
		}
	}
	if !changed {
		return value, false
	}
	return strings.Join(terms, " "), true
}

// txtStrings splits a TXT record's value into the strings of at most 255
// bytes a zone file writes it as.
func txtStrings(value string) []string {
	var out []string
	for len(value) > 255 {
		out = append(out, value[:255])
		value = value[255:]
	}
	return append(out, value)
}
