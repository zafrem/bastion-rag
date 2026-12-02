package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// dest says where messages go: tcp://host:514, tls://host:6514, udp://host:514, unix:///path (stream),
// unixgram:///dev/log (datagram) or stdout:// (for trying things out).
type dest struct {
	scheme string
	addr   string
}

func parseDest(s string) (dest, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" {
		return dest{}, fmt.Errorf("destination %q: want scheme://address, for example tcp://logs.example:514", s)
	}
	switch u.Scheme {
	case "tcp", "tls", "udp":
		if u.Port() == "" || u.Hostname() == "" {
			return dest{}, fmt.Errorf("destination %q: needs host and port", s)
		}
		return dest{u.Scheme, u.Host}, nil
	case "unix", "unixgram":
		if u.Path == "" {
			return dest{}, fmt.Errorf("destination %q: needs a socket path", s)
		}
		return dest{u.Scheme, u.Path}, nil
	case "stdout":
		return dest{"stdout", ""}, nil
	}
	return dest{}, fmt.Errorf("destination %q: scheme must be tcp, tls, udp, unix, unixgram or stdout", s)
}

// tlsFiles are the optional certificate files for a tls:// destination.
type tlsFiles struct{ ca, cert, key string }

func (t tlsFiles) config(host string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if t.ca != "" {
		pem, err := os.ReadFile(t.ca)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s holds no certificate", t.ca)
		}
		cfg.RootCAs = pool
	}
	if (t.cert == "") != (t.key == "") {
		return nil, errors.New("set both the client certificate and its key, or neither")
	}
	if t.cert != "" {
		c, err := tls.LoadX509KeyPair(t.cert, t.key)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{c}
	}
	return cfg, nil
}

// Framing of messages on a stream. Octet counting (RFC 6587) is safe for any content; newline suits collectors
// that split on lines.
const (
	framingOctet   = "octet"
	framingNewline = "newline"
)

// options bounds the queue and sets the pace of retries.
type options struct {
	records  int
	bytes    int
	framing  string
	tls      tlsFiles
	retryMin time.Duration
	retryMax time.Duration
	timeout  time.Duration
	out      func([]byte) // stdout:// writes here
}

// stats are counted for the life of the process.
type stats struct {
	received, malformed, sent, dropped, failures atomic.Uint64
}

// sink queues messages and sends them in order from one goroutine. A full queue drops the newest message, so a
// slow or absent destination never holds up the NATS subscription.
type sink struct {
	d   dest
	opt options

	connMu sync.Mutex // guards conn, which close may need to cut while a send waits on it
	conn   net.Conn

	mu     sync.Mutex
	cond   *sync.Cond
	q      [][]byte
	qBytes int
	closed bool
	done   chan struct{}

	st *stats
}

func newSink(d dest, opt options, st *stats) (*sink, error) {
	if opt.records <= 0 {
		opt.records = 10000
	}
	if opt.bytes <= 0 {
		opt.bytes = 64 << 20
	}
	if opt.framing == "" {
		opt.framing = framingOctet
	}
	if opt.framing != framingOctet && opt.framing != framingNewline {
		return nil, fmt.Errorf("framing must be %q or %q", framingOctet, framingNewline)
	}
	if opt.retryMin <= 0 {
		opt.retryMin = time.Second
	}
	if opt.retryMax <= 0 {
		opt.retryMax = 30 * time.Second
	}
	if opt.timeout <= 0 {
		opt.timeout = 10 * time.Second
	}
	if d.scheme == "tls" {
		if _, err := opt.tls.config("x"); err != nil { // fail at start, not at the first send
			return nil, err
		}
	}
	if d.scheme == "stdout" && opt.out == nil {
		opt.out = func(b []byte) { _, _ = os.Stdout.Write(append(b, '\n')) }
	}
	s := &sink{d: d, opt: opt, st: st, done: make(chan struct{})}
	s.cond = sync.NewCond(&s.mu)
	go s.run()
	return s, nil
}

// enqueue adds a message without waiting. It reports false when the message was dropped.
func (s *sink) enqueue(m []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.q) >= s.opt.records || s.qBytes+len(m) > s.opt.bytes {
		s.st.dropped.Add(1)
		return false
	}
	s.q = append(s.q, m)
	s.qBytes += len(m)
	s.cond.Signal()
	return true
}

func (s *sink) queued() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.q)
}

// close stops accepting messages and gives the queue until ctx ends to drain. It reports how many were left.
func (s *sink) close(ctx context.Context) int {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
	left := 0
	select {
	case <-s.done:
	case <-ctx.Done():
		s.mu.Lock()
		left = len(s.q)
		s.q, s.qBytes = nil, 0 // the sender stops at its next message
		s.cond.Broadcast()
		s.mu.Unlock()
		s.dropConn() // unblocks a send that is waiting on the network
		<-s.done
	}
	return left
}

func (s *sink) run() {
	defer close(s.done)
	defer s.dropConn()
	pause := s.opt.retryMin
	for {
		s.mu.Lock()
		for len(s.q) == 0 && !s.closed {
			s.cond.Wait()
		}
		if len(s.q) == 0 {
			s.mu.Unlock()
			return
		}
		m := s.q[0]
		s.mu.Unlock()

		if err := s.send(m); err != nil {
			s.st.failures.Add(1)
			log.Printf("[forwarder] send to %s://%s failed: %v (retrying in %s)", s.d.scheme, s.d.addr, err, pause)
			s.dropConn()
			s.mu.Lock()
			stop := s.closed && len(s.q) == 0
			s.mu.Unlock()
			if stop {
				return
			}
			time.Sleep(pause)
			if pause *= 2; pause > s.opt.retryMax {
				pause = s.opt.retryMax
			}
			continue
		}
		pause = s.opt.retryMin
		s.mu.Lock()
		if len(s.q) > 0 { // the queue may have been cleared by a close that ran out of time
			s.qBytes -= len(s.q[0])
			s.q = s.q[1:]
		}
		s.mu.Unlock()
		s.st.sent.Add(1)
	}
}

func (s *sink) dropConn() {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
}

func (s *sink) current() net.Conn {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return s.conn
}

func (s *sink) dial() (net.Conn, error) {
	d := net.Dialer{Timeout: s.opt.timeout}
	switch s.d.scheme {
	case "tcp":
		return d.Dial("tcp", s.d.addr)
	case "udp":
		return d.Dial("udp", s.d.addr)
	case "unix":
		return d.Dial("unix", s.d.addr)
	case "unixgram":
		return d.Dial("unixgram", s.d.addr)
	case "tls":
		host, _, _ := net.SplitHostPort(s.d.addr)
		cfg, err := s.opt.tls.config(host)
		if err != nil {
			return nil, err
		}
		return (&tls.Dialer{NetDialer: &d, Config: cfg}).Dial("tcp", s.d.addr)
	}
	return nil, fmt.Errorf("unknown scheme %q", s.d.scheme)
}

// stream reports whether the destination is a byte stream that needs framing.
func (s *sink) stream() bool {
	return s.d.scheme == "tcp" || s.d.scheme == "tls" || s.d.scheme == "unix"
}

func (s *sink) send(m []byte) error {
	if s.d.scheme == "stdout" {
		s.opt.out(m)
		return nil
	}
	conn := s.current()
	if conn == nil {
		c, err := s.dial()
		if err != nil {
			return err
		}
		s.connMu.Lock()
		s.conn = c
		s.connMu.Unlock()
		conn = c
		if s.stream() {
			// A stream collector never writes back. A read that ends means it has gone, which a write alone
			// would not report until the second attempt.
			go func(c net.Conn) {
				buf := make([]byte, 512)
				for {
					if _, err := c.Read(buf); err != nil {
						_ = c.Close()
						return
					}
				}
			}(c)
		}
	}
	out := m
	if s.stream() {
		if s.opt.framing == framingOctet {
			out = append([]byte(strconv.Itoa(len(m))+" "), m...)
		} else {
			out = append(append([]byte{}, m...), '\n')
		}
	}
	_ = conn.SetWriteDeadline(time.Now().Add(s.opt.timeout))
	_, err := conn.Write(out)
	return err
}
