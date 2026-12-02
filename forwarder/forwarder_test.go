package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeNATS speaks just enough of the NATS protocol to accept a subscriber and push messages to it.
type fakeNATS struct {
	ln   net.Listener
	mu   sync.Mutex
	conn net.Conn
	subs map[string]string // subject -> sid
	got  chan struct{}
}

func newFakeNATS(t *testing.T) *fakeNATS {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeNATS{ln: ln, subs: map[string]string{}, got: make(chan struct{}, 10)}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conn = c
			f.mu.Unlock()
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeNATS) serve(c net.Conn) {
	fmt.Fprint(c, `INFO {"server_id":"fake","version":"2.10.0","proto":1,"max_payload":1048576,"headers":true}`+"\r\n")
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		switch {
		case len(fields) == 0:
		case fields[0] == "PING":
			f.write(c, "PONG\r\n")
		case fields[0] == "SUB" && len(fields) >= 3:
			f.mu.Lock()
			f.subs[fields[1]] = fields[len(fields)-1]
			f.mu.Unlock()
			f.got <- struct{}{}
		}
	}
}

func (f *fakeNATS) write(c net.Conn, s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fmt.Fprint(c, s)
}

func (f *fakeNATS) publish(t *testing.T, subject, payload string) {
	t.Helper()
	f.mu.Lock()
	sid, c := f.subs[subject], f.conn
	f.mu.Unlock()
	if sid == "" || c == nil {
		t.Fatalf("no subscription for %s", subject)
	}
	f.write(c, fmt.Sprintf("MSG %s %s %d\r\n%s\r\n", subject, sid, len(payload), payload))
}

func (f *fakeNATS) waitSub(t *testing.T) {
	t.Helper()
	select {
	case <-f.got:
	case <-time.After(5 * time.Second):
		t.Fatal("the forwarder never subscribed")
	}
}

func TestForwarder_EndToEnd(t *testing.T) {
	nats := newFakeNATS(t)
	ln, ch := listenTCP(t)
	st := &stats{}
	d, _ := parseDest("tcp://" + ln.Addr().String())
	out, err := newSink(d, fastOpts(), st)
	if err != nil {
		t.Fatal(err)
	}
	fw, err := connect(natsOptions{url: "nats://" + nats.ln.Addr().String(), subject: "bastion.events.>"}, testFormatter(), out, st)
	if err != nil {
		t.Fatal(err)
	}
	nats.waitSub(t)

	nats.publish(t, "bastion.events.>", `{"event_id":"e1","module":"sentinel","event_type":"injection_blocked","severity":"critical","tenant_id":"acme","timestamp":1796259723004005006}`)
	nats.publish(t, "bastion.events.>", `this is not json`)
	nats.publish(t, "bastion.events.>", `{"event_id":"e2","module":"vault","event_type":"transform_executed","severity":"info"}`)

	got := take(t, ch, 2)
	if !strings.HasPrefix(got[0], "<130>1 2026-12-03T01:02:03.004005Z bastion-host sentinel 42 injection_blocked ") || !strings.Contains(got[0], `event_id="e1"`) {
		t.Errorf("first: %s", got[0])
	}
	if !strings.HasPrefix(got[1], "<134>1 ") || !strings.Contains(got[1], " vault ") {
		t.Errorf("second: %s", got[1])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if left := fw.stop(ctx); left != 0 {
		t.Errorf("%d unsent", left)
	}
	if st.received.Load() != 3 || st.malformed.Load() != 1 || st.sent.Load() != 2 {
		t.Errorf("received=%d malformed=%d sent=%d", st.received.Load(), st.malformed.Load(), st.sent.Load())
	}
}

func TestForwarder_StartsBeforeNATSIsUp(t *testing.T) {
	st := &stats{}
	d, _ := parseDest("stdout://")
	out, _ := newSink(d, options{out: func([]byte) {}}, st)
	fw, err := connect(natsOptions{url: "nats://127.0.0.1:1", subject: "x"}, testFormatter(), out, st)
	if err != nil {
		t.Fatalf("an absent NATS should not stop the start: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	fw.stop(ctx)
}
