package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// QMP is the socket QEMU takes commands on, which plug a machine's devices
// in and out while it runs.
type QMP struct {
	conn net.Conn
	in   *json.Decoder
}

// DialQMP connects to a machine that is starting, which makes its socket
// first.
func DialQMP(ctx context.Context, path string) (*QMP, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var d net.Dialer
	for {
		conn, err := d.DialContext(ctx, "unix", path)
		if err == nil {
			q := &QMP{conn: conn, in: json.NewDecoder(conn)}
			var greeting struct{ QMP json.RawMessage }
			if err := q.in.Decode(&greeting); err != nil {
				conn.Close()
				return nil, fmt.Errorf("QEMU's control socket: %w", err)
			}
			if err := q.Do(ctx, "qmp_capabilities", nil); err != nil {
				conn.Close()
				return nil, err
			}
			return q, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("QEMU has no control socket: %w", errors.Join(err, context.Cause(ctx)))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Do runs a command and waits until it is done.
func (q *QMP) Do(ctx context.Context, command string, args map[string]any) error {
	_, err := q.ask(ctx, command, args)
	return err
}

// Forward has a free port of 127.0.0.1 lead to one of the machine's while it
// runs, and returns it. Only QEMU's monitor for people can do that, which
// tells what went wrong in its answer.
func (q *QMP) Forward(ctx context.Context, port int) (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	from := l.Addr().(*net.TCPAddr).Port
	l.Close()
	said, err := q.ask(ctx, "human-monitor-command", map[string]any{"command-line": fmt.Sprintf("hostfwd_add net0 tcp:127.0.0.1:%d-:%d", from, port)})
	if err != nil {
		return 0, err
	}
	var trouble string
	if err := json.Unmarshal(said, &trouble); err != nil || trouble != "" {
		return 0, errors.Join(err, fmt.Errorf("forwarding the port %d: %s", port, strings.TrimSpace(trouble)))
	}
	return from, nil
}

// ask runs a command and returns its answer.
func (q *QMP) ask(ctx context.Context, command string, args map[string]any) (json.RawMessage, error) {
	deadline := time.Now().Add(30 * time.Second)
	if at, ok := ctx.Deadline(); ok && at.Before(deadline) {
		deadline = at
	}
	if err := q.conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	request := map[string]any{"execute": command}
	if len(args) > 0 {
		request["arguments"] = args
	}
	if err := json.NewEncoder(q.conn).Encode(request); err != nil {
		return nil, fmt.Errorf("%s: %w", command, err)
	}
	for {
		// What happens on the machine comes in between, as events.
		var answer struct {
			Event  string
			Return json.RawMessage
			Error  *struct{ Class, Desc string }
		}
		if err := q.in.Decode(&answer); err != nil {
			return nil, fmt.Errorf("%s: %w", command, err)
		}
		switch {
		case answer.Error != nil:
			return nil, fmt.Errorf("%s: %s", command, answer.Error.Desc)
		case answer.Event == "":
			return answer.Return, nil
		}
	}
}

// Close lets go of the socket.
func (q *QMP) Close() error { return q.conn.Close() }
