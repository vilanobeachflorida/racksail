package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// explain adds to each failed job the error racksail dev logged for it,
// from the panel's log at logPath. A job that fails through an error of
// the panel's own only says that something went wrong on the server; the
// panel logs the error itself, which is what tells one fault from another.
func explain(failed []failedJob, logPath string) error {
	if len(failed) == 0 {
		return nil
	}
	f, err := os.Open(logPath)
	if err != nil {
		return err
	}
	defer f.Close()
	logged, err := loggedErrors(f)
	if err != nil {
		return fmt.Errorf("reading %s: %w", logPath, err)
	}
	for i := range failed {
		failed[i].Logged = logged[failed[i].ID]
	}
	return nil
}

// loggedErrors reads the errors a log of racksail dev gives for the jobs
// that failed, by job: the jobs manager logs "job failed" with the job's ID
// and the error. Lines that aren't the panel's records, such as the
// harness's own between two starts, are passed over.
func loggedErrors(log io.Reader) (map[string]string, error) {
	out := map[string]string{}
	r := bufio.NewReader(log)
	for {
		line, err := r.ReadString('\n')
		if record := logRecord(strings.TrimRight(line, "\r\n")); record["msg"] == "job failed" && record["job"] != "" {
			out[record["job"]] = record["error"]
		}
		switch {
		case errors.Is(err, io.EOF):
			return out, nil
		case err != nil:
			return nil, err
		}
	}
}

// logRecord reads the string fields of a record slog wrote on one line: a
// JSON object, as the panel logs with [log] format = "json", or key=value
// pairs, as it does by default, where a value holding a space, a quote or
// an = is quoted as Go quotes strings. Anything else reads as no fields.
func logRecord(line string) map[string]string {
	out := map[string]string{}
	if strings.HasPrefix(line, "{") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			return out
		}
		for k, v := range record {
			if s, ok := v.(string); ok {
				out[k] = s
			}
		}
		return out
	}
	for line = strings.TrimLeft(line, " "); line != ""; line = strings.TrimLeft(line, " ") {
		key, rest, ok := strings.Cut(line, "=")
		if !ok || key == "" || strings.ContainsAny(key, " \"") {
			return out
		}
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return out
			}
			value, _ = strconv.Unquote(quoted)
			rest = rest[len(quoted):]
		} else {
			value, rest, _ = strings.Cut(rest, " ")
		}
		out[key] = value
		line = rest
	}
	return out
}
