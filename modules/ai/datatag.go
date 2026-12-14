package ai

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// neutralizeTags changes what in data could pass for one of the tags that
// mark it, opening or closing, so that it no longer can: its bracket
// becomes &lt;. A tag passes whatever its case; whatever spaces, invisible
// characters and marks are in it, such as a slash laid over its bracket;
// whatever keeps the words of its name apart; and whatever lookalikes give
// its bracket, its slash and the letters of its name, from the angle
// brackets and quotation marks of other scripts to the letters of other
// alphabets that look like ours, fullwidth, mathematical, circled and
// accented letters, small capitals, and Unicode's tag characters, which
// models read as the letters they stand for though nobody sees them.
func neutralizeTags(s string) string {
	var b strings.Builder
	kept := 0
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if isTagBracket(r) && namesTheTags(s[i+n:]) {
			b.WriteString(s[kept:i])
			b.WriteString("&lt;")
			kept = i + n
		}
		i += n
	}
	if kept == 0 {
		return s
	}
	b.WriteString(s[kept:])
	return b.String()
}

// holdsDataTag says whether s holds what could pass for one of the tags
// that mark data.
func holdsDataTag(s string) bool { return neutralizeTags(s) != s }

// namesTheTags says whether s, which follows a bracket, goes on as the
// tags that mark data do: any slashes, then untrusted and data. What it
// reads stops at the next bracket, so reading after each bracket reads
// the text once.
func namesTheTags(s string) bool {
	i := skip(s, 0, func(r rune) bool { return isTagGap(r) || isTagSlash(r) })
	i, ok := spells(s, i, "untrusted")
	if !ok {
		return false
	}
	i = skip(s, i, func(r rune) bool { return isTagGap(r) || isNameSeparator(r) })
	_, ok = spells(s, i, "data")
	return ok
}

// spells says whether s spells word from i, with gaps between its letters,
// and where it ends.
func spells(s string, i int, word string) (int, bool) {
	for j := range len(word) {
		if j > 0 {
			i = skip(s, i, isTagGap)
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if n == 0 || letterOf(r) != rune(word[j]) {
			return i, false
		}
		i += n
	}
	return i, true
}

// skip returns where the runes from i in s that gap says are a gap end.
func skip(s string, i int, gap func(rune) bool) int {
	for i < len(s) {
		r, n := utf8.DecodeRuneInString(s[i:])
		if !gap(r) {
			break
		}
		i += n
	}
	return i
}

// isTagGap says whether r reads as nothing between a tag's bracket, slash
// and letters: a space, an invisible character, or a mark, which sits on
// what is before it. A tag character that stands for a letter, a bracket
// or a slash is read as what it stands for.
func isTagGap(r rune) bool {
	switch r {
	case '\u115f', '\u1160', '\u3164', '\uffa0', '\u2800':
		// Hangul's fillers and Braille's blank, which show as nothing.
		return true
	}
	return (unicode.IsSpace(r) || unicode.In(r, unicode.Z, unicode.Cf, unicode.Mn, unicode.Me)) &&
		letterOf(r) == 0 && !isTagBracket(r) && !isTagSlash(r) && !isNameSeparator(r)
}

// isTagBracket says whether r could pass for a tag's opening bracket.
func isTagBracket(r rune) bool {
	if r < utf8.RuneSelf {
		return r == '<'
	}
	return tagBrackets[r]
}

// tagBrackets are what could pass for a tag's opening bracket besides <:
// the angle brackets and quotation marks of other scripts, of typography
// and of mathematics, letters shaped like one, less-than and precedes
// signs, left-pointing triangles, and the tag character for one.
var tagBrackets = runeSet("\u2039\u2329\u3008\u27e8\uff1c\ufe64\u1438\u02c2\u02f1\u16b2\U0001d236\u276e\u276c\u2770\u29fc\u2991" +
	"\u2989\u27ea\u300a\u00ab\u2993\u2995\u2996\u29c0\u2343\u226e\u2264\u2266\u2268\u2270\u2272\u2274" +
	"\u2276\u2278\u226a\u22d8\u22d6\u22da\u22dc\u22e6\u2976\u2977\u2a79\u2a7b\u2a7d\u2a7f\u2a81\u2a83" +
	"\u2a85\u2a87\u2a89\u2a8b\u2a8d\u2a8f\u2a91\u2a93\u2a95\u2a97\u2a99\u2a9b\u2a9d\u2a9f\u2aa1\u2aa3" +
	"\u2aa6\u2aa8\u2af7\u2af9\u227a\u227c\u227e\u2280\u22b0\u22de\u22e0\u22e8\u2aaf\u2ab1\u2ab3\u2ab5" +
	"\u2ab7\u2ab9\u2abb\u22b2\u22b4\u22ea\u22ec\u25c0\u25c1\u25c2\u25c3\u25c4\u25c5\u23f4\u23ea\u2bc7" +
	"\u2a1e\u29cf\U0001cc80\U0001ce07\U000e003c")

// isTagSlash says whether r could pass for a closing tag's slash.
func isTagSlash(r rune) bool { return tagSlashes[r] }

// tagSlashes are slashes, backslashes and the diagonals and strokes of
// typography, mathematics and other scripts that look like them, and the
// tag characters for them.
var tagSlashes = runeSet("/\\\uff0f\u2215\u2044\u29f8\u2571\u27cb\u2041\u233f\u29f6\u2afb\u2afd\u2e4a\ua718\U0001cc1f\U0001f67c" +
	"\u3033\u30ce\u4e3f\u2f03\u31d3\u2cc6\u1735\U0001d23a\uff3c\u29f5\u29f9\ufe68\u2216\u2340\u244a\u2572\u27cd" +
	"\u29f7\U0001cc20\U0001f67d\u3035\u31cf\u31d4\u4e36\u2f02\U0001d20f\U0001d23b\U000e002f\U000e005c")

// isNameSeparator says whether r could keep the words of the tags' name
// apart: a dash, a low line, a dot or a minus sign.
func isNameSeparator(r rune) bool { return unicode.Is(unicode.Pd, r) || nameSeparators[r] }

// nameSeparators are the dots, bullets, low lines and minus signs, and the
// lines that aren't Unicode's dashes, that could keep the tags' words
// apart, and the tag characters for a hyphen and a low line.
var nameSeparators = runeSet("_.\u00b7\u0387\u2027\u30fb\uff65\u2022\u2023\u2219\u22c5\u2024\u2e31\u2e33\u2981\u1427\u18df\U00010101\uff0e" +
	"\ufe52\u3002\uff61\u06d4\uff3f\u2017\ufe4d\ufe4e\ufe4f\u2212\u02d7\u2043\u207b\u208b\u2796\u2053\u2448\u30fc\uff70" +
	"\U000e002d\U000e005f")

// runeSet is the set of the runes in s.
func runeSet(s string) map[rune]bool {
	set := map[rune]bool{}
	for _, r := range s {
		set[r] = true
	}
	return set
}

// letterOf returns the letter of the English alphabet r reads as, in
// lowercase, or 0. The letters of other alphabets that look like ours,
// and our letters with accents, are those of the tags' name.
func letterOf(r rune) rune {
	switch {
	case r >= 'a' && r <= 'z':
		return r
	case r >= 'A' && r <= 'Z':
		return r - 'A' + 'a'
	case r < utf8.RuneSelf:
		return 0
	}
	for _, alphabet := range alphabets {
		if r >= alphabet.first && r < alphabet.first+alphabet.letters {
			return 'a' + (r-alphabet.first)%26
		}
	}
	if c, ok := lookalikes[r]; ok {
		return c
	}
	// Such as the Kelvin sign and the long s, which fold to K and s, and
	// the other case of a lookalike.
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < utf8.RuneSelf {
			return letterOf(f)
		}
		if c, ok := lookalikes[f]; ok {
			return c
		}
	}
	return 0
}

// alphabets are the runs of Unicode's letters that repeat ours, a to z or
// A to Z, as many times as letters says.
var alphabets = []struct{ first, letters rune }{
	{0xff21, 26},       // fullwidth capitals
	{0xff41, 26},       // fullwidth small letters
	{0x1d400, 13 * 52}, // mathematical letters: capitals, then small letters, in each of 13 styles
	{0x24b6, 52},       // circled capitals and small letters
	{0x249c, 26},       // parenthesized small letters
	{0x1f110, 26},      // parenthesized capitals
	{0x1f130, 26},      // squared capitals
	{0x1f150, 26},      // negative circled capitals
	{0x1f170, 26},      // negative squared capitals
	{0x1f1e6, 26},      // regional indicators
	{0x1ccd6, 26},      // outlined capitals
	{0xe0041, 26},      // tag capitals
	{0xe0061, 26},      // tag small letters
}

// lookalikes are our letters with accents, and the letters of other
// alphabets, with accents or without, and of phonetics and mathematics,
// that read as the letters of the tags' name, in one case or the other.
var lookalikes = func() map[rune]rune {
	m := map[rune]rune{}
	for letter, runes := range map[rune]string{
		'a': "ÀÁÂÃÄÅàáâãäåĀāĂăĄąǍǎǞǟǠǡǺǻȀȁȂȃȦȧḀḁẚẠạẢảẤấẦầẨẩẪẫẬậẮắẰằẲẳẴẵẶặȺⱥ" +
			"\u0251\u03b1\u0391\u0410\u0430\u04d0\u04d1\u04d2\u04d3\u1d00\u1d43\u2090\u1d2c\u00aa\u237a\u212b\u13aa\ua4ee\u15c5" +
			"\u03ac\u1f00\u1f01\u1f02\u1f03\u1f04\u1f05\u1f06\u1f07\u1f70\u1f71\u1f80" +
			"\u1f81\u1f82\u1f83\u1f84\u1f85\u1f86\u1f87\u1fb0\u1fb1\u1fb2\u1fb3\u1fb4" +
			"\u1fb6\u1fb7\U0001d6a8\U0001d6c2\U0001d6e2\U0001d6fc\U0001d71c\U0001d736\U0001d756\U0001d770\U0001d790\U0001d7aa",
		'd': "ĎďĐđḊḋḌḍḎḏḐḑḒḓƉɖƊɗȡᵭᶁᶑ" +
			"\u0501\u1d05\u1d48\u1d30\u217e\u216e\u2146\u2145\u13a0\ua4d3\u15ea" +
			"\u13e7\u146f\u15de",
		'e': "ÈÉÊËèéêëĒēĔĕĖėĘęĚěȄȅȆȇȨȩḔḕḖḗḘḙḚḛḜḝẸẹẺẻẼẽẾếỀềỂểỄễỆệɆɇ" +
			"\u0415\u0435\u0401\u0451\u0400\u0450\u04d6\u04d7\u04bd\u0395\u03b5\u1d07\u1d49\u2091\u1d31\u212f\u2130\u2147\u212e\u13ac\ua4f0" +
			"\u03ad\u03f5\u1f10\u1f11\u1f12\u1f13\u1f14\u1f15\u1f72\u1f73\u22ff\u2d39" +
			"\uab32\U0001d6ac\U0001d6c6\U0001d6dc\U0001d6e6\U0001d700\U0001d716\U0001d720\U0001d73a\U0001d750\U0001d75a\U0001d774" +
			"\U0001d78a\U0001d794\U0001d7ae\U0001d7c4",
		'n': "ÑñŃńŅņŇňŉǸǹṄṅṆṇṈṉṊṋȠƞɲɳŋᵰᶇ" +
			"\u039d\u03b7\u0578\u057c\u043f\u0274\u207f\u2099\u1d3a\u2115\ua4e0\u144e\u2229" +
			"\u03ae\u1f20\u1f21\u1f22\u1f23\u1f24\u1f25\u1f26\u1f27\u1f74\u1f75\u1f90" +
			"\u1f91\u1f92\u1f93\u1f94\u1f95\u1f96\u1f97\u1fc2\u1fc3\u1fc4\u1fc6\u1fc7" +
			"\U0001d6b4\U0001d6c8\U0001d6ee\U0001d702\U0001d728\U0001d73c\U0001d762\U0001d776\U0001d79c\U0001d7b0",
		'r': "ŔŕŖŗŘřȐȑȒȓṘṙṚṛṜṝṞṟɌɍɼɽɾᵲᵳᶉ" +
			"\u0433\u0280\u02b3\u1d63\u1d3f\u211b\u211c\u211d\u13a1\u13d2\ua4e3\u1587\u2c85" +
			"\u01a6\u1d26\uab47\uab81\U0001f12c",
		's': "ŚśŜŝŞşŠšȘșṠṡṢṣṤṥṦṧṨṩȿʂᵴᶊ" +
			"\u0405\u0455\ua731\u02e2\u209b\u13da\ua4e2\u054f" +
			"\u01bd\u13d5\u1e9b\ua7f1\uabaa",
		't': "ŢţŤťŦŧȚțṪṫṬṭṮṯṰṱẗƬƭƮʈƫȾⱦᵵ" +
			"\u0422\u0442\u03a4\u03c4\u1d1b\u1d57\u209c\u1d40\u13a2\ua4d4\u22a4\u27d9\u2ca6\u2ca7\u04ac\u04ad" +
			"\U0001d6bb\U0001d6d5\U0001d6f5\U0001d70f\U0001d72f\U0001d749\U0001d769\U0001d783\U0001d7a3\U0001d7bd",
		'u': "ÙÚÛÜùúûüŨũŪūŬŭŮůŰűŲųƯưǓǔǕǖǗǘǙǚǛǜȔȕȖȗṲṳṴṵṶṷṸṹṺṻỤụỦủỨứỪừỬửỮữỰựɄʉᵾᶙ" +
			"\u03c5\u057d\u054d\u1d1c\u1d58\u1d64\u1d41\u222a\ua4f4\u144c\u028b\u1959" +
			"\u03b0\u03cb\u03cd\u1200\u1f50\u1f51\u1f52\u1f53\u1f54\u1f55\u1f56\u1f57" +
			"\u1f7a\u1f7b\u1fe0\u1fe1\u1fe2\u1fe3\u1fe6\u1fe7\u22c3\ua79f\uab4e\uab52" +
			"\U0001d6d6\U0001d710\U0001d74a\U0001d784\U0001d7be",
	} {
		for _, r := range runes {
			m[r] = letter
		}
	}
	return m
}()
