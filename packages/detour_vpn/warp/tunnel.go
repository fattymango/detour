package main

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"sync"
	"time"
)

const (
	framePing = 1
	framePong = 2

	maxPacket = 1500
	headroom  = 1 // for the CONNECT-IP context ID, added in place

	// A packet unanswered for this long may mean the network changed.
	silenceLimit = 5 * time.Second
	// Not more often, since some packets are never answered.
	redialGap  = 30 * time.Second
	retryDelay = 2 * time.Second
)

// link is a connection that carries IP packets.
type link interface {
	// Send writes the n bytes of packet at buf[headroom:]. It may return an
	// ICMP reply to deliver locally.
	Send(buf []byte, n int) ([]byte, error)
	Receive() ([]byte, error)
	Close() error
}

type tunnel struct {
	dial func(context.Context) (link, error)
	in   io.Reader
	out  io.Writer

	outMu sync.Mutex

	mu         sync.Mutex
	conn       link      // nil while idle
	firstQuiet time.Time // when the oldest unanswered packet was sent
	lastRedial time.Time
	lastFail   time.Time
}

func newTunnel(dial func(context.Context) (link, error), in io.Reader, out io.Writer) *tunnel {
	return &tunnel{dial: dial, in: in, out: out}
}

// run moves packets until the input ends. It holds no keep-alives: the server
// closes an idle connection, and the next packet opens a new one.
func (t *tunnel) run(ctx context.Context, conn link) {
	t.attach(conn)
	defer t.drop(nil)
	buf := make([]byte, headroom+maxPacket)
	var header [2]byte
	for {
		if _, err := io.ReadFull(t.in, header[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(header[:]))
		if n > maxPacket {
			return
		}
		if _, err := io.ReadFull(t.in, buf[headroom:headroom+n]); err != nil {
			return
		}
		if n == 1 && buf[headroom] == framePing {
			t.write([]byte{framePong})
			continue
		}
		if n < 20 {
			continue
		}
		conn := t.ready(ctx)
		if conn == nil {
			continue // the packet is lost; whoever sent it will retry
		}
		icmp, err := conn.Send(buf, n)
		if err != nil {
			log.Printf("send: %v", err)
			// Once more on a fresh connection, so waking up loses nothing.
			t.drop(conn)
			if conn = t.ready(ctx); conn == nil {
				continue
			}
			if icmp, err = conn.Send(buf, n); err != nil {
				t.drop(conn)
				continue
			}
		}
		if len(icmp) > 0 {
			t.write(icmp)
		}
	}
}

// ready returns a connection, opening one if needed, or nil if it can't.
func (t *tunnel) ready(ctx context.Context) link {
	now := time.Now()
	t.mu.Lock()
	conn := t.conn
	if conn != nil {
		if t.firstQuiet.IsZero() {
			t.firstQuiet = now
		}
		if now.Sub(t.firstQuiet) < silenceLimit || now.Sub(t.lastRedial) < redialGap {
			t.mu.Unlock()
			return conn
		}
		t.lastRedial = now
	} else if now.Sub(t.lastFail) < retryDelay {
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()
	if conn != nil {
		t.drop(conn)
	}
	fresh, err := t.dial(ctx)
	if err != nil {
		log.Printf("connect: %v", err)
		t.mu.Lock()
		t.lastFail = time.Now()
		t.mu.Unlock()
		return nil
	}
	t.attach(fresh)
	t.mu.Lock()
	t.firstQuiet = time.Now()
	t.mu.Unlock()
	return fresh
}

func (t *tunnel) attach(conn link) {
	t.mu.Lock()
	t.conn = conn
	t.firstQuiet = time.Time{}
	t.mu.Unlock()
	go func() {
		for {
			pkt, err := conn.Receive()
			if err != nil {
				t.drop(conn)
				return
			}
			t.mu.Lock()
			t.firstQuiet = time.Time{}
			t.mu.Unlock()
			t.write(pkt)
		}
	}()
}

// drop closes conn, or whatever is open if conn is nil.
func (t *tunnel) drop(conn link) {
	t.mu.Lock()
	if conn == nil {
		conn = t.conn
	}
	if t.conn == conn {
		t.conn = nil
	}
	t.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

func (t *tunnel) write(pkt []byte) {
	if len(pkt) > 65535 {
		return
	}
	frame := make([]byte, 2+len(pkt))
	binary.BigEndian.PutUint16(frame, uint16(len(pkt)))
	copy(frame[2:], pkt)
	t.outMu.Lock()
	defer t.outMu.Unlock()
	t.out.Write(frame)
}
