package mailauth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The reports address takes DMARC aggregate and SMTP TLS reports that
// other servers send about the domains here. Postfix hands their mail to
// the service over LMTP, which keeps each message in ReportsDir for the
// panel to collect, parse and file under the domains they're about.

// MaxReport bounds one report's message; compressed reports are small,
// and anything this large isn't one.
const MaxReport = 20 << 20

// Reports takes reports over LMTP.
type Reports struct {
	Store *Store
	// Dir is where messages are kept; ReportsDir when empty.
	Dir string
	// MaxQueued bounds how many messages wait, so a flood can't fill the
	// disk while the panel is away.
	MaxQueued int
	Log       *slog.Logger
}

func (rp *Reports) dir() string {
	if rp.Dir != "" {
		return rp.Dir
	}
	return ReportsDir
}

func (rp *Reports) log() *slog.Logger {
	if rp.Log != nil {
		return rp.Log
	}
	return slog.Default()
}

// queued counts the messages waiting.
func (rp *Reports) queued() int {
	entries, err := os.ReadDir(rp.dir())
	if err != nil {
		return 0
	}
	return len(entries)
}

// keep writes a message, first under a temporary name so the panel never
// collects half of one.
func (rp *Reports) keep(data []byte) error {
	if err := os.MkdirAll(rp.dir(), 0o750); err != nil {
		return err
	}
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	name := fmt.Sprintf("%d-%s.eml", time.Now().UnixNano(), hex.EncodeToString(suffix))
	tmp := filepath.Join(rp.dir(), "."+name)
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(rp.dir(), name))
}

type lmtpSession struct {
	rp     *Reports
	w      *bufio.Writer
	r      *bufio.Reader
	from   string
	rcpts  []string
	accept string
}

func (s *lmtpSession) reply(format string, args ...any) error {
	if _, err := fmt.Fprintf(s.w, format+"\r\n", args...); err != nil {
		return err
	}
	return s.w.Flush()
}

// serveLMTP answers one connection.
func serveLMTP(ctx context.Context, rp *Reports, conn net.Conn) {
	defer conn.Close()
	s := &lmtpSession{rp: rp, w: bufio.NewWriter(conn), r: bufio.NewReader(io.LimitReader(conn, 4*MaxReport))}
	if srv, err := rp.Store.Server(); err == nil {
		s.accept = strings.ToLower(srv.ReportsAddress)
	}
	if s.reply("220 Racksail report collector LMTP") != nil {
		return
	}
	for ctx.Err() == nil {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
		line, err := s.r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "LHLO":
			if s.reply("250-Racksail\r\n250-PIPELINING\r\n250-ENHANCEDSTATUSCODES\r\n250 SIZE %d", MaxReport) != nil {
				return
			}
		case "MAIL":
			s.from, s.rcpts = arg, nil
			if s.reply("250 2.1.0 Ok") != nil {
				return
			}
		case "RCPT":
			if addr := pathArg(arg, "TO:"); s.accept == "" || addr != s.accept {
				if s.reply("550 5.1.1 No such recipient") != nil {
					return
				}
				continue
			}
			s.rcpts = append(s.rcpts, s.accept)
			if s.reply("250 2.1.5 Ok") != nil {
				return
			}
		case "DATA":
			if len(s.rcpts) == 0 {
				if s.reply("503 5.5.1 No valid recipients") != nil {
					return
				}
				continue
			}
			if s.reply("354 Go ahead") != nil {
				return
			}
			data, tooLarge, err := readDotted(s.r, MaxReport)
			if err != nil {
				return
			}
			status := "250 2.0.0 Ok"
			switch {
			case tooLarge:
				status = "552 5.3.4 Message too large for a report"
			case rp.MaxQueued > 0 && rp.queued() >= rp.MaxQueued:
				status = "452 4.3.1 Too many reports waiting; try again later"
			default:
				if err := rp.keep(data); err != nil {
					rp.log().Error("keeping a report", "error", err)
					status = "451 4.3.0 Can't keep the report now; try again later"
				}
			}
			// LMTP answers once per recipient.
			for range s.rcpts {
				if s.reply("%s", status) != nil {
					return
				}
			}
			s.rcpts = nil
		case "RSET":
			s.from, s.rcpts = "", nil
			if s.reply("250 2.0.0 Ok") != nil {
				return
			}
		case "NOOP":
			if s.reply("250 2.0.0 Ok") != nil {
				return
			}
		case "QUIT":
			_ = s.reply("221 2.0.0 Bye")
			return
		default:
			if s.reply("500 5.5.1 Command unrecognized") != nil {
				return
			}
		}
	}
}

// pathArg reads the address of a MAIL FROM:<...> or RCPT TO:<...>
// argument, in lowercase, without its parameters.
func pathArg(arg, prefix string) string {
	if len(arg) < len(prefix) || !strings.EqualFold(arg[:len(prefix)], prefix) {
		return ""
	}
	rest := strings.TrimSpace(arg[len(prefix):])
	if strings.HasPrefix(rest, "<") {
		if end := strings.IndexByte(rest, '>'); end > 0 {
			return strings.ToLower(rest[1:end])
		}
		return ""
	}
	addr, _, _ := strings.Cut(rest, " ")
	return strings.ToLower(addr)
}

// readDotted reads a message ended by a line with a single dot, undoing
// dot-stuffing. tooLarge says it went over limit, in which case the rest
// is read and dropped.
func readDotted(r *bufio.Reader, limit int) ([]byte, bool, error) {
	var buf bytes.Buffer
	tooLarge := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, false, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "." {
			return buf.Bytes(), tooLarge, nil
		}
		if strings.HasPrefix(trimmed, "..") {
			line = line[1:]
		}
		if buf.Len()+len(line) > limit {
			tooLarge = true
			continue
		}
		if !tooLarge {
			buf.WriteString(strings.TrimRight(line, "\r\n") + "\n")
		}
	}
}
