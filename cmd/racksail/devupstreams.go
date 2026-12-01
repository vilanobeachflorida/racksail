package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// devUpstreams hands the edge's connections to what the simulated server
// runs. Each address the edge would dial an app at on a server gets a
// loopback listener of its own in racksail dev, whose connections go on
// to that address on the simulated server, where a container's published
// port or a unit's server answers, or nothing does and the connection
// closes, as a refused one would. The panel's own routes keep the address
// the panel listens on.
type devUpstreams struct {
	machine *sim.Machine
	log     *slog.Logger
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	mu        sync.Mutex
	listeners map[string]net.Listener
	closed    bool
}

func newDevUpstreams(machine *sim.Machine, log *slog.Logger) *devUpstreams {
	ctx, cancel := context.WithCancel(context.Background())
	return &devUpstreams{machine: machine, log: log, ctx: ctx, cancel: cancel, listeners: map[string]net.Listener{}}
}

// Map is the edge's MapUpstream: the loopback listener that stands for an
// upstream on the simulated server, the same one each time.
func (d *devUpstreams) Map(u edge.Upstream) edge.Upstream {
	network := u.Network
	if network == "" {
		network = "tcp"
	}
	key := network + " " + u.Address
	d.mu.Lock()
	defer d.mu.Unlock()
	ln, ok := d.listeners[key]
	if !ok {
		if d.closed {
			return u
		}
		var err error
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			d.log.Warn("reaching an app on the simulated server", "upstream", u.Address, "error", err)
			return u
		}
		d.listeners[key] = ln
		d.wg.Add(1)
		go d.serve(ln, network, u.Address)
	}
	return edge.Upstream{Network: "tcp", Address: ln.Addr().String(), Weight: u.Weight, TLS: u.TLS}
}

func (d *devUpstreams) serve(ln net.Listener, network, address string) {
	defer d.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go d.pass(conn, network, address)
	}
}

// pass carries one connection to the simulated server and back.
func (d *devUpstreams) pass(conn net.Conn, network, address string) {
	defer conn.Close()
	target, err := d.machine.Connect(d.ctx, network, address)
	if err != nil {
		return
	}
	defer target.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(target, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, target); done <- struct{}{} }()
	select {
	case <-done:
	case <-d.ctx.Done():
	}
}

// Close stops listening and ends the connections being carried.
func (d *devUpstreams) Close() {
	d.mu.Lock()
	d.closed = true
	for _, ln := range d.listeners {
		ln.Close()
	}
	d.mu.Unlock()
	d.cancel()
	d.wg.Wait()
}
