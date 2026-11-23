package system

import "context"

// Edge reaches the machine's edge over its admin socket, EdgeSocket, as the
// panel of a cluster does for the edge of another server, which serves the
// sites and apps that run there. systemd starts the edge on the first
// request. Requests and answers are the admin API's JSON, unchanged; the
// edge checks what it is given.
type Edge interface {
	// Request sends one request to the admin API and returns the status
	// and body of the answer.
	Request(ctx context.Context, method, path string, body []byte) (status int, answer []byte, err error)
}
