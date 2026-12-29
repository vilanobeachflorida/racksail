package shellhost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ReadLine reads one line without its line break, at most limit bytes long.
func ReadLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > limit {
			return nil, fmt.Errorf("a line longer than %d bytes: %w", limit, system.ErrTooLarge)
		}
		switch {
		case err == nil:
			return bytes.TrimRight(line, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF) && len(line) > 0:
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

// FormatMessage is a message as it goes between a program's host and the
// panel's tools: one line of JSON.
func FormatMessage(m system.ProgramMessage) ([]byte, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// ParseMessage reads such a line.
func ParseMessage(line []byte) (system.ProgramMessage, error) {
	var m system.ProgramMessage
	err := json.Unmarshal(line, &m)
	return m, err
}
