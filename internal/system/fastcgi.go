package system

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// FastCGIRequest is one request to a FastCGI server listening on a Unix
// socket of the machine, such as the status page of a PHP-FPM pool. The
// socket must belong to Owner and be a socket itself, never a link, so a
// request can't be led to another service's socket by whoever controls the
// directory it is in.
type FastCGIRequest struct {
	// Socket is the server's socket, below /run.
	Socket string `json:"socket" doc:"The server's Unix socket, below /run"`
	// Owner is the user the socket belongs to, such as the account whose
	// PHP-FPM pool listens on it.
	Owner string `json:"owner" doc:"The user the socket must belong to"`
	// Params are the request's FastCGI parameters, such as SCRIPT_FILENAME
	// and QUERY_STRING. REQUEST_METHOD is GET when left out.
	Params map[string]string `json:"params" doc:"The request's FastCGI parameters"`
	// Timeout bounds the whole request; zero means DefaultFastCGITimeout.
	Timeout time.Duration `json:"timeout,omitempty" doc:"How long the request may take, in nanoseconds"`
}

// FastCGIResponse is what a FastCGI server answered.
type FastCGIResponse struct {
	// Status is the HTTP status the server set, 200 when it set none.
	Status int `json:"status" doc:"The HTTP status the server answered with"`
	// Headers are the response's headers, by their canonical names.
	Headers map[string]string `json:"headers,omitempty" doc:"The response's headers"`
	Body    []byte            `json:"body,omitempty" doc:"The response's body"`
	// Stderr is what the server wrote to its error stream.
	Stderr string `json:"stderr,omitempty" doc:"What the server wrote to its error stream"`
}

// Limits of FastCGI requests.
const (
	DefaultFastCGITimeout = 5 * time.Second
	MaxFastCGITimeout     = 30 * time.Second
	// MaxFastCGIResponse is the most of a response's body and error stream
	// a request keeps; status pages are a few kilobytes.
	MaxFastCGIResponse = 1 << 20
	maxFastCGIParams   = 16 << 10
)

var (
	fastCGISocketPattern = lazyregexp.New(`^/run/[A-Za-z0-9._/-]+\.sock$`)
	fastCGIParamPattern  = lazyregexp.New(`^[A-Z][A-Z0-9_]{0,63}$`)
	fastCGIOwnerPattern  = lazyregexp.New(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// Validate checks a request before anything is sent.
func (r FastCGIRequest) Validate() error {
	if !fastCGISocketPattern.MatchString(r.Socket) || path.Clean(r.Socket) != r.Socket {
		return fmt.Errorf("socket %q must be a .sock file below /run: %w", r.Socket, ErrInvalid)
	}
	if !fastCGIOwnerPattern.MatchString(r.Owner) || r.Owner == "root" {
		return fmt.Errorf("socket owner %q: %w", r.Owner, ErrInvalid)
	}
	size := 0
	for k, v := range r.Params {
		if !fastCGIParamPattern.MatchString(k) {
			return fmt.Errorf("FastCGI parameter %q: %w", k, ErrInvalid)
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("FastCGI parameter %s holds a control character: %w", k, ErrInvalid)
		}
		size += len(k) + len(v)
	}
	if size > maxFastCGIParams {
		return fmt.Errorf("FastCGI parameters of %d bytes: %w", size, ErrTooLarge)
	}
	if r.Timeout < 0 || r.Timeout > MaxFastCGITimeout {
		return fmt.Errorf("timeout %s: %w", r.Timeout, ErrInvalid)
	}
	return nil
}

// EffectiveTimeout is the timeout a request uses.
func (r FastCGIRequest) EffectiveTimeout() time.Duration {
	if r.Timeout == 0 {
		return DefaultFastCGITimeout
	}
	return r.Timeout
}

// FastCGI record types and roles, from the FastCGI specification.
const (
	fcgiVersion       = 1
	fcgiBeginRequest  = 1
	fcgiEndRequest    = 3
	fcgiParams        = 4
	fcgiStdin         = 5
	fcgiStdout        = 6
	fcgiStderr        = 7
	fcgiResponder     = 1
	fcgiMaxContent    = 65535
	fcgiHeaderLength  = 8
	fcgiRequestID     = 1
	fcgiRequestStatus = 0
)

// EncodeFastCGIRequest writes a request as a responder's records: its
// beginning, its parameters sorted by name, and an empty body. The
// connection isn't kept, so the server closes it once it answered.
func EncodeFastCGIRequest(params map[string]string) []byte {
	var b bytes.Buffer
	writeRecord(&b, fcgiBeginRequest, []byte{0, fcgiResponder, 0, 0, 0, 0, 0, 0})
	full := map[string]string{"REQUEST_METHOD": "GET", "SERVER_PROTOCOL": "HTTP/1.1", "GATEWAY_INTERFACE": "CGI/1.1"}
	for k, v := range params {
		full[k] = v
	}
	var body bytes.Buffer
	keys := make([]string, 0, len(full))
	for k := range full {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		writeLength(&body, len(k))
		writeLength(&body, len(full[k]))
		body.WriteString(k)
		body.WriteString(full[k])
	}
	for data := body.Bytes(); len(data) > 0; {
		n := min(len(data), fcgiMaxContent)
		writeRecord(&b, fcgiParams, data[:n])
		data = data[n:]
	}
	writeRecord(&b, fcgiParams, nil)
	writeRecord(&b, fcgiStdin, nil)
	return b.Bytes()
}

func writeLength(b *bytes.Buffer, n int) {
	if n < 128 {
		b.WriteByte(byte(n))
		return
	}
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(n)|1<<31)
	b.Write(l[:])
}

func writeRecord(b *bytes.Buffer, typ byte, content []byte) {
	pad := (8 - len(content)%8) % 8
	h := [fcgiHeaderLength]byte{fcgiVersion, typ, 0, fcgiRequestID}
	binary.BigEndian.PutUint16(h[4:], uint16(len(content)))
	h[6] = byte(pad)
	b.Write(h[:])
	b.Write(content)
	b.Write(make([]byte, pad))
}

// ErrFastCGIProtocol reports an answer that isn't FastCGI.
var ErrFastCGIProtocol = errors.New("the server's answer isn't FastCGI")

// ReadFastCGIResponse reads a responder's answer to EncodeFastCGIRequest
// until the end of the request, keeping at most max bytes of its output
// and of its error stream.
func ReadFastCGIResponse(r io.Reader, max int) (FastCGIResponse, error) {
	if max <= 0 {
		max = MaxFastCGIResponse
	}
	var stdout, stderr bytes.Buffer
	keep := func(b *bytes.Buffer, data []byte) error {
		if b.Len()+len(data) > max {
			return fmt.Errorf("the answer is larger than %d bytes: %w", max, ErrTooLarge)
		}
		b.Write(data)
		return nil
	}
	var header [fcgiHeaderLength]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return FastCGIResponse{}, fmt.Errorf("the server closed the connection before it answered: %w", ErrFastCGIProtocol)
			}
			return FastCGIResponse{}, err
		}
		if header[0] != fcgiVersion {
			return FastCGIResponse{}, fmt.Errorf("record version %d: %w", header[0], ErrFastCGIProtocol)
		}
		length := int(binary.BigEndian.Uint16(header[4:]))
		content := make([]byte, length+int(header[6]))
		if _, err := io.ReadFull(r, content); err != nil {
			return FastCGIResponse{}, fmt.Errorf("reading a record: %w", ErrFastCGIProtocol)
		}
		content = content[:length]
		switch header[1] {
		case fcgiStdout:
			if err := keep(&stdout, content); err != nil {
				return FastCGIResponse{}, err
			}
		case fcgiStderr:
			if err := keep(&stderr, content); err != nil {
				return FastCGIResponse{}, err
			}
		case fcgiEndRequest:
			if len(content) >= 5 && content[4] != fcgiRequestStatus {
				return FastCGIResponse{}, fmt.Errorf("the server refused the request with status %d: %w", content[4], ErrFastCGIProtocol)
			}
			resp, err := ParseCGIOutput(stdout.Bytes())
			resp.Stderr = stderr.String()
			return resp, err
		}
	}
}

// ParseCGIOutput splits what a CGI or FastCGI responder printed into its
// status, headers and body.
func ParseCGIOutput(out []byte) (FastCGIResponse, error) {
	resp := FastCGIResponse{Status: 200, Headers: map[string]string{}}
	br := bufio.NewReader(bytes.NewReader(out))
	mime, err := textproto.NewReader(br).ReadMIMEHeader()
	if err != nil && !errors.Is(err, io.EOF) {
		return resp, fmt.Errorf("reading the answer's headers: %w", ErrFastCGIProtocol)
	}
	for k, v := range mime {
		if len(v) > 0 {
			resp.Headers[k] = v[0]
		}
	}
	if s := resp.Headers["Status"]; s != "" {
		code, _, _ := strings.Cut(s, " ")
		n, err := strconv.Atoi(code)
		if err != nil || n < 100 || n > 599 {
			return resp, fmt.Errorf("status %q: %w", s, ErrFastCGIProtocol)
		}
		resp.Status = n
		delete(resp.Headers, "Status")
	}
	resp.Body, _ = io.ReadAll(br)
	return resp, nil
}
