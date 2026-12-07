package help

import (
	"regexp"
	"strings"
)

// The documentation is written in Markdown, which the panel's help shows
// as text: what a search finds, and the words around it, are the pages'
// words without their markup. Code keeps its words as they are.

var (
	imagePattern    = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	emptyLink       = regexp.MustCompile(`\[\s*\]\([^)]*\)`)
	linkPattern     = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	refLinkPattern  = regexp.MustCompile(`\[([^\]]+)\]\[[^\]]*\]`)
	autolinkPattern = regexp.MustCompile(`<((?:https?|mailto):[^>\s]+)>`)
	codeSpan        = regexp.MustCompile("(`+)(.*?)(`+)")
	tagPattern      = regexp.MustCompile(`</?[A-Za-z][A-Za-z0-9-]*(\s[^<>]*?)?/?>`)
	tagText         = regexp.MustCompile(`\b(?:title|description)="([^"]*)"`)
	strongStars     = regexp.MustCompile(`\*\*(\S(?:.*?\S)?)\*\*`)
	strongLines     = regexp.MustCompile(`(^|[^\p{L}\p{N}_])__(\S(?:.*?\S)?)__($|[^\p{L}\p{N}_])`)
	emStar          = regexp.MustCompile(`(^|[^\p{L}\p{N}*])\*([^*\s](?:[^*]*?[^*\s])?)\*($|[^\p{L}\p{N}*])`)
	emLine          = regexp.MustCompile(`(^|[^\p{L}\p{N}_])_([^_\s](?:[^_]*?[^_\s])?)_($|[^\p{L}\p{N}_])`)
	struck          = regexp.MustCompile(`~~(\S(?:.*?\S)?)~~`)
	escaped         = regexp.MustCompile(`\\[` + regexp.QuoteMeta(escapable) + `]`)
	headingMarks    = regexp.MustCompile(`^#{1,6}\s+(.*?)\s*#*$`)
	quoteMark       = regexp.MustCompile(`^\s*>\s?`)
	listMark        = regexp.MustCompile(`^(\s*)(?:[-*+]|\d{1,9}[.)])\s+`)
	tableRule       = regexp.MustCompile(`^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$`)
	ruleLine        = regexp.MustCompile(`^\s*([-*_])(\s*([-*_]))+\s*$`)
	asideLine       = regexp.MustCompile(`^\s*:::\s*([a-z]+)?\s*(?:\[(.*)\])?\s*$`)
	refDefinition   = regexp.MustCompile(`^\s*\[[^\]]+\]:\s+\S+`)
	spaces          = regexp.MustCompile(`[ \t]{2,}`)
)

// plain is a section's Markdown as text: headings, lists, quotes, asides
// and tables without their marks, links and emphasis without their
// syntax, tags without their brackets, images left out, and code blocks
// as they are without their fences.
func plain(markdown string) string {
	var out []string
	inCode := false
	fence := ""
	for line := range strings.SplitSeq(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if inCode {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				inCode = false
				continue
			}
			out = append(out, strings.TrimRight(line, " \t"))
			continue
		}
		if f := fenceOf(trimmed); f != "" {
			inCode, fence = true, f
			continue
		}
		switch {
		case trimmed == "":
			out = append(out, "")
			continue
		case tableRule.MatchString(line) && strings.Contains(line, "|"), ruleLine.MatchString(line), refDefinition.MatchString(line):
			continue
		}
		if m := asideLine.FindStringSubmatch(line); m != nil {
			if title := plainInline(m[2]); title != "" {
				out = append(out, title)
			}
			continue
		}
		line = quoteMark.ReplaceAllString(line, "")
		if m := headingMarks.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			line = m[1]
		}
		line = listMark.ReplaceAllString(line, "$1")
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "|") || strings.HasSuffix(t, "|") && strings.Count(t, "|") > 1 {
			line = tableRow(t)
		} else {
			line = plainInline(line)
		}
		out = append(out, strings.TrimRight(line, " \t"))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// fenceOf returns the fence a line opens a code block with, or nothing.
func fenceOf(line string) string {
	for _, mark := range []string{"```", "~~~"} {
		if strings.HasPrefix(line, mark) {
			n := len(line) - len(strings.TrimLeft(line, mark[:1]))
			return strings.Repeat(mark[:1], n)
		}
	}
	return ""
}

// tableRow is a table's row as text: its cells, each as text, apart.
func tableRow(row string) string {
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	var cells []string
	for _, cell := range splitCells(row) {
		if c := plainInline(cell); c != "" {
			cells = append(cells, c)
		}
	}
	return strings.Join(cells, " · ")
}

// splitCells splits a table's row at the pipes that end its cells, which
// leaves out those escaped and those in code. An escaped pipe is a pipe of
// its cell, in code too, as tables show one.
func splitCells(row string) []string {
	var cells []string
	var b strings.Builder
	ticks := 0
	for i := 0; i < len(row); i++ {
		c := row[i]
		switch {
		case c == '\\' && i+1 < len(row) && row[i+1] == '|':
			b.WriteByte('|')
			i++
			continue
		case c == '`':
			ticks ^= 1
		case c == '|' && ticks == 0:
			cells = append(cells, b.String())
			b.Reset()
			continue
		}
		b.WriteByte(c)
	}
	return append(cells, b.String())
}

// plainInline is a line's inline Markdown as text. What is in code stays
// as it is, without its backticks.
func plainInline(line string) string {
	line = imagePattern.ReplaceAllString(line, "")
	line = emptyLink.ReplaceAllString(line, "")
	line = linkPattern.ReplaceAllString(line, "$1")
	line = refLinkPattern.ReplaceAllString(line, "$1")
	line = autolinkPattern.ReplaceAllString(line, "$1")
	var b strings.Builder
	rest := line
	for {
		loc := codeSpan.FindStringSubmatchIndex(rest)
		// A span's backticks pair up only when there are as many on each
		// side.
		if loc == nil || loc[3]-loc[2] != loc[7]-loc[6] {
			b.WriteString(prose(rest))
			break
		}
		b.WriteString(prose(rest[:loc[0]]))
		b.WriteString(strings.TrimSpace(rest[loc[4]:loc[5]]))
		rest = rest[loc[1]:]
	}
	return strings.TrimSpace(spaces.ReplaceAllString(b.String(), " "))
}

// escapable are the characters a backslash escapes in Markdown, the dash
// last, where a character class takes it as itself.
const escapable = "\\`*_{}[]()#+.!|<>~-"

// stand is what stands for an escaped character while the rest of prose's
// marks are taken out, so an escaped star ends no emphasis: a character of
// Unicode's private use area, which no page holds.
func stand(c byte) string { return string(rune(0xE000 + strings.IndexByte(escapable, c))) }

// unescape puts back the characters stand stood for.
var unescape = strings.NewReplacer(func() []string {
	var pairs []string
	for i := range len(escapable) {
		pairs = append(pairs, stand(escapable[i]), escapable[i:i+1])
	}
	return pairs
}()...)

// prose is text outside code as text: tags, emphasis and escapes without
// their marks. A component's tag leaves its title and description, such
// as a link card's.
func prose(s string) string {
	s = escaped.ReplaceAllStringFunc(s, func(m string) string { return stand(m[1]) })
	s = tagPattern.ReplaceAllStringFunc(s, func(tag string) string {
		var words []string
		for _, m := range tagText.FindAllStringSubmatch(tag, -1) {
			words = append(words, m[1])
		}
		return strings.Join(words, " ")
	})
	for _, re := range []*regexp.Regexp{strongStars, struck} {
		s = re.ReplaceAllString(s, "$1")
	}
	for _, re := range []*regexp.Regexp{strongLines, emStar, emLine} {
		// Each pass takes every other neighbour, as matches can't overlap.
		for range 2 {
			s = re.ReplaceAllString(s, "$1$2$3")
		}
	}
	return unescape.Replace(s)
}
