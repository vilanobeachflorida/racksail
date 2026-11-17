package remote

import (
	"errors"
	"strings"
)

// remotePrefix starts every command line RemoteCommand writes.
var remotePrefix = []string{"exec", "/usr/bin/env", "LC_ALL=C", "LANG=C"}

// maxCommandLine bounds a command line SplitCommand reads.
const maxCommandLine = 1 << 20

// SplitCommand reads a command line as a POSIX shell splits it into words:
// single quotes keep everything up to the next one, double quotes keep
// everything but the backslash escapes of ", \, $ and `, and a backslash
// outside quotes keeps the next character. Expansions aren't performed:
// a line that would need them, with $, `, a glob or a redirection outside
// quotes, isn't one RemoteCommand writes and is refused.
func SplitCommand(line string) ([]string, error) {
	if len(line) > maxCommandLine {
		return nil, errors.New("the command line is too long")
	}
	var (
		words   []string
		cur     strings.Builder
		inWord  bool
		inQuote rune
	)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case inQuote == '\'':
			if c == '\'' {
				inQuote = 0
				continue
			}
			cur.WriteByte(c)
		case inQuote == '"':
			switch c {
			case '"':
				inQuote = 0
			case '\\':
				if i+1 < len(line) && strings.IndexByte("\"\\$`", line[i+1]) >= 0 {
					i++
					cur.WriteByte(line[i])
				} else {
					cur.WriteByte(c)
				}
			case '$', '`':
				return nil, errors.New("the command line expands something")
			default:
				cur.WriteByte(c)
			}
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		case c == '\'' || c == '"':
			inQuote, inWord = rune(c), true
		case c == '\\':
			if i+1 >= len(line) {
				return nil, errors.New("the command line ends with a backslash")
			}
			i++
			cur.WriteByte(line[i])
			inWord = true
		case strings.IndexByte("$`*?[<>|;&(){}\n\r#~", c) >= 0:
			return nil, errors.New("the command line has characters a shell would read as more than words")
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inQuote != 0 {
		return nil, errors.New("the command line has a quote that isn't closed")
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

// ParseRemoteCommand reads back the argument vector of a command line
// RemoteCommand wrote.
func ParseRemoteCommand(line string) ([]string, error) {
	words, err := SplitCommand(line)
	if err != nil {
		return nil, err
	}
	if len(words) <= len(remotePrefix) {
		return nil, errors.New("the command line runs nothing")
	}
	for i, w := range remotePrefix {
		if words[i] != w {
			return nil, errors.New("the command line isn't one the migration writes")
		}
	}
	return words[len(remotePrefix):], nil
}
