package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type fakeLink struct {
	mu     sync.Mutex
	sent   [][]byte
	in     chan []byte
	closed chan struct{}
	once   sync.Once
	broken bool
}

func newFake() *fakeLink { return &fakeLink{in: make(chan []byte, 10), closed: make(chan struct{})} }

func (f *fakeLink) Send(buf []byte, n int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken {
		return nil, errors.New("broken")
	}
	f.sent = append(f.sent, bytes.Clone(buf[headroom:headroom+n]))
	return nil, nil
}

func (f *fakeLink) Receive() ([]byte, error) {
	select {
	case p := <-f.in:
		return p, nil
	case <-f.closed:
		return nil, io.EOF
	}
}

func (f *fakeLink) Close() error { f.once.Do(func() { close(f.closed) }); return nil }

func (f *fakeLink) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

type harness struct {
	t     *testing.T
	in    *io.PipeWriter
	out   *io.PipeReader
	links []*fakeLink
	mu    sync.Mutex
	fail  bool
	done  chan struct{}
}

func start(t *testing.T) *harness {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	h := &harness{t: t, in: inW, out: outR, done: make(chan struct{})}
	dial := func(context.Context) (link, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.fail {
			return nil, errors.New("no network")
		}
		l := newFake()
		h.links = append(h.links, l)
		return l, nil
	}
	first, _ := dial(context.Background())
	go func() { newTunnel(dial, inR, outW).run(context.Background(), first); close(h.done) }()
	t.Cleanup(func() { inW.Close(); outR.Close() })
	return h
}

func (h *harness) send(p []byte) {
	h.t.Helper()
	b := binary.BigEndian.AppendUint16(nil, uint16(len(p)))
	if _, err := h.in.Write(append(b, p...)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) receive() []byte {
	h.t.Helper()
	var l [2]byte
	if _, err := io.ReadFull(h.out, l[:]); err != nil {
		h.t.Fatal(err)
	}
	p := make([]byte, binary.BigEndian.Uint16(l[:]))
	io.ReadFull(h.out, p)
	return p
}

func (h *harness) link(i int) *fakeLink {
	h.t.Helper()
	for range 200 {
		h.mu.Lock()
		n := len(h.links)
		h.mu.Unlock()
		if n > i {
			return h.links[i]
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("connection %d was never opened", i)
	return nil
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(what)
}

func packet(b byte) []byte { return bytes.Repeat([]byte{b}, 40) }

func TestCarriesPacketsBothWays(t *testing.T) {
	h := start(t)
	l := h.link(0)
	h.send(packet(1))
	eventually(t, "packet not sent", func() bool { return l.count() == 1 })
	if !bytes.Equal(l.sent[0], packet(1)) {
		t.Error("packet changed on the way")
	}
	l.in <- packet(2)
	if got := h.receive(); !bytes.Equal(got, packet(2)) {
		t.Errorf("got %v", got)
	}
}

func TestAnswersPingsWithoutTraffic(t *testing.T) {
	h := start(t)
	l := h.link(0)
	go h.send([]byte{framePing})
	if got := h.receive(); !bytes.Equal(got, []byte{framePong}) {
		t.Errorf("got %v", got)
	}
	if l.count() != 0 {
		t.Error("the ping left the phone")
	}
}

func TestReopensOnThePacketThatWakesIt(t *testing.T) {
	h := start(t)
	h.link(0).Close() // the server closed it while idle
	time.Sleep(50 * time.Millisecond)
	if len(h.links) != 1 {
		t.Error("reconnected without any traffic")
	}
	h.send(packet(3))
	l := h.link(1)
	eventually(t, "the packet was lost", func() bool { return l.count() == 1 })
}

func TestResendsWhenAWriteFindsItDead(t *testing.T) {
	h := start(t)
	l := h.link(0)
	l.mu.Lock()
	l.broken = true
	l.mu.Unlock()
	h.send(packet(4))
	fresh := h.link(1)
	eventually(t, "the packet was lost", func() bool { return fresh.count() == 1 })
}

func TestRecoversAfterFailingToConnect(t *testing.T) {
	h := start(t)
	h.mu.Lock()
	h.fail = true
	h.mu.Unlock()
	h.link(0).Close()
	time.Sleep(50 * time.Millisecond)
	h.send(packet(5))
	h.mu.Lock()
	h.fail = false
	h.mu.Unlock()
	time.Sleep(retryDelay + 100*time.Millisecond)
	h.send(packet(6))
	l := h.link(1)
	eventually(t, "didn't recover", func() bool { return l.count() == 1 })
}

func TestSilenceMeansAReconnectButNotTooOften(t *testing.T) {
	first, fresh := newFake(), newFake()
	dials := 0
	tun := newTunnel(func(context.Context) (link, error) { dials++; return fresh, nil }, nil, io.Discard)
	tun.conn = first
	if tun.ready(context.Background()) != first {
		t.Fatal("replaced a healthy connection")
	}
	tun.firstQuiet = time.Now().Add(-silenceLimit)
	if tun.ready(context.Background()) != fresh || dials != 1 {
		t.Fatal("kept a silent connection")
	}
	tun.firstQuiet = time.Now().Add(-silenceLimit)
	if tun.ready(context.Background()) != fresh || dials != 1 {
		t.Fatal("reconnected again too soon")
	}
}

func TestEndsWithItsInput(t *testing.T) {
	h := start(t)
	l := h.link(0)
	h.in.Close()
	select {
	case <-h.done:
	case <-time.After(time.Second):
		t.Fatal("still running")
	}
	<-l.closed
}

func TestRejectsBadAccounts(t *testing.T) {
	for _, a := range []account{{}, {PrivateKey: "!!"}, {PrivateKey: "AAAA", PeerKey: "x", Endpoint: "1.1.1.1", IPv4: "172.16.0.2"}} {
		if _, err := newDialer(&a); err == nil {
			t.Errorf("accepted %+v", a)
		}
	}
}
