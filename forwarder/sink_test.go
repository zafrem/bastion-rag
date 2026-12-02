package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func fastOpts() options {
	return options{retryMin: 10 * time.Millisecond, retryMax: 50 * time.Millisecond, timeout: 2 * time.Second}
}

func mustSink(t *testing.T, to string, o options) (*sink, *stats) {
	t.Helper()
	d, err := parseDest(to)
	if err != nil {
		t.Fatal(err)
	}
	st := &stats{}
	s, err := newSink(d, o, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		s.close(ctx)
	})
	return s, st
}

// readOctet reads messages framed by octet counting until the connection ends.
func readOctet(r *bufio.Reader, out chan<- string) {
	for {
		n, err := r.ReadString(' ')
		if err != nil {
			return
		}
		size, err := strconv.Atoi(strings.TrimSpace(n))
		if err != nil {
			return
		}
		buf := make([]byte, size)
		if _, err := io.ReadFull(r, buf); err != nil {
			return
		}
		out <- string(buf)
	}
}

func listenTCP(t *testing.T) (net.Listener, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, serve(ln, nil)
}

func serve(ln net.Listener, wrap func(net.Conn) net.Conn) chan string {
	out := make(chan string, 1000)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if wrap != nil {
				c = wrap(c)
			}
			go readOctet(bufio.NewReader(c), out)
		}
	}()
	return out
}

func take(t *testing.T, ch <-chan string, n int) []string {
	t.Helper()
	var got []string
	for len(got) < n {
		select {
		case m := <-ch:
			got = append(got, m)
		case <-time.After(5 * time.Second):
			t.Fatalf("got %d of %d messages: %q", len(got), n, got)
		}
	}
	return got
}

func TestSink_TCPKeepsOrderAndFraming(t *testing.T) {
	ln, ch := listenTCP(t)
	s, st := mustSink(t, "tcp://"+ln.Addr().String(), fastOpts())
	want := []string{"first", "has\nnewline and spaces", strings.Repeat("x", 5000), "last"}
	for _, m := range want {
		s.enqueue([]byte(m))
	}
	got := take(t, ch, len(want))
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("message %d: %.30q, want %.30q", i, got[i], want[i])
		}
	}
	if st.sent.Load() != 4 {
		t.Errorf("sent=%d", st.sent.Load())
	}
}

func TestSink_NewlineFraming(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	lines := make(chan string, 10)
	go func() {
		c, _ := ln.Accept()
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	o := fastOpts()
	o.framing = framingNewline
	s, _ := mustSink(t, "tcp://"+ln.Addr().String(), o)
	s.enqueue([]byte("a"))
	s.enqueue([]byte("b"))
	if got := take(t, lines, 2); got[0] != "a" || got[1] != "b" {
		t.Errorf("%q", got)
	}
}

func TestSink_UDPSendsOneDatagramPerMessage(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s, _ := mustSink(t, "udp://"+pc.LocalAddr().String(), fastOpts())
	s.enqueue([]byte("one"))
	s.enqueue([]byte("two"))
	buf := make([]byte, 100)
	for _, want := range []string{"one", "two"} {
		pc.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := pc.ReadFrom(buf)
		if err != nil || string(buf[:n]) != want {
			t.Fatalf("got %q %v, want %q (no framing on UDP)", buf[:n], err, want)
		}
	}
}

func TestSink_UnixDatagram(t *testing.T) {
	dir, _ := os.MkdirTemp("", "fw")
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "log")
	pc, err := net.ListenPacket("unixgram", sock)
	if err != nil {
		t.Skip("unix datagram sockets unavailable:", err)
	}
	defer pc.Close()
	s, _ := mustSink(t, "unixgram://"+sock, fastOpts())
	s.enqueue([]byte("hello"))
	buf := make([]byte, 100)
	pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, _, err := pc.ReadFrom(buf); err != nil || string(buf[:n]) != "hello" {
		t.Fatalf("%q %v", buf[:n], err)
	}
}

func TestSink_FullQueueDropsNewestAndCounts(t *testing.T) {
	o := fastOpts()
	o.records = 3
	s, st := mustSink(t, "tcp://127.0.0.1:1", o) // nothing listens: the sender keeps retrying the first message
	var kept int
	for i := 0; i < 10; i++ {
		if s.enqueue([]byte(fmt.Sprint("m", i))) {
			kept++
		}
	}
	if kept != 3 || st.dropped.Load() != 7 || s.queued() != 3 {
		t.Errorf("kept=%d dropped=%d queued=%d", kept, st.dropped.Load(), s.queued())
	}
}

func TestSink_ByteLimit(t *testing.T) {
	o := fastOpts()
	o.bytes = 100
	s, st := mustSink(t, "tcp://127.0.0.1:1", o)
	if !s.enqueue(make([]byte, 60)) || s.enqueue(make([]byte, 60)) || st.dropped.Load() != 1 {
		t.Errorf("byte limit not applied (dropped=%d)", st.dropped.Load())
	}
}

func TestSink_RecoversWhenTheCollectorComesBack(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	var mu sync.Mutex
	var conns []net.Conn
	ch := serve(ln, func(c net.Conn) net.Conn { mu.Lock(); conns = append(conns, c); mu.Unlock(); return c })
	s, st := mustSink(t, "tcp://"+addr, fastOpts())
	s.enqueue([]byte("before"))
	take(t, ch, 1)

	ln.Close() // the collector goes away entirely; give the sink time to see the closed connection
	mu.Lock()
	for _, c := range conns {
		c.Close()
	}
	mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	for i := 0; i < 5; i++ {
		s.enqueue([]byte(fmt.Sprint("during", i)))
	}
	time.Sleep(200 * time.Millisecond)

	ln2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skip("port taken in the meantime:", err)
	}
	defer ln2.Close()
	ch2 := serve(ln2, nil)
	s.enqueue([]byte("after"))
	got := take(t, ch2, 6)
	if got[0] != "during0" || got[5] != "after" {
		t.Errorf("order after recovery: %q", got)
	}
	if st.failures.Load() == 0 {
		t.Error("no failure was counted")
	}
}

func TestSink_CloseDrainsTheQueue(t *testing.T) {
	ln, ch := listenTCP(t)
	s, _ := mustSink(t, "tcp://"+ln.Addr().String(), fastOpts())
	for i := 0; i < 200; i++ {
		s.enqueue([]byte(fmt.Sprint("m", i)))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if left := s.close(ctx); left != 0 {
		t.Errorf("%d left", left)
	}
	take(t, ch, 200)
	if s.enqueue([]byte("late")) {
		t.Error("accepted a message after close")
	}
}

func TestSink_CloseGivesUpAndSaysHowManyWereLost(t *testing.T) {
	s, _ := mustSink(t, "tcp://127.0.0.1:1", fastOpts())
	for i := 0; i < 5; i++ {
		s.enqueue([]byte("x"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if left := s.close(ctx); left != 5 {
		t.Errorf("left=%d, want 5", left)
	}
	if time.Since(start) > 3*time.Second {
		t.Error("close did not return when its time ran out")
	}
}

// selfSigned makes a certificate for 127.0.0.1 and writes its PEM to dir.
func selfSigned(t *testing.T, dir string) (tls.Certificate, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "collector"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, ca
}

func TestSink_TLS(t *testing.T) {
	dir := t.TempDir()
	cert, ca := selfSigned(t, dir)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := serve(ln, nil)

	o := fastOpts()
	o.tls = tlsFiles{ca: ca}
	s, _ := mustSink(t, "tls://"+ln.Addr().String(), o)
	s.enqueue([]byte("secret event"))
	if got := take(t, ch, 1); got[0] != "secret event" {
		t.Errorf("%q", got)
	}
}

func TestSink_TLSRefusesAnUntrustedCollector(t *testing.T) {
	cert, _ := selfSigned(t, t.TempDir())
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := serve(ln, nil)
	s, st := mustSink(t, "tls://"+ln.Addr().String(), fastOpts()) // no CA given: system roots do not know this one
	s.enqueue([]byte("must not arrive"))
	time.Sleep(500 * time.Millisecond)
	select {
	case m := <-ch:
		t.Errorf("delivered to an untrusted collector: %q", m)
	default:
	}
	if st.sent.Load() != 0 || st.failures.Load() == 0 {
		t.Errorf("sent=%d failures=%d", st.sent.Load(), st.failures.Load())
	}
}

func TestParseDest(t *testing.T) {
	for _, bad := range []string{"", "logs.example:514", "tcp://host", "tcp://:514", "ftp://h:1", "unix://", "http://x:1"} {
		if _, err := parseDest(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"tcp://h:514", "tls://h:6514", "udp://h:514", "unix:///var/run/x", "unixgram:///dev/log", "stdout://"} {
		if _, err := parseDest(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestNewSink_RejectsBadSettings(t *testing.T) {
	d, _ := parseDest("tls://h:1")
	if _, err := newSink(d, options{tls: tlsFiles{ca: "/nonexistent"}}, &stats{}); err == nil {
		t.Error("a missing CA file was accepted")
	}
	if _, err := newSink(d, options{tls: tlsFiles{cert: "only-cert"}}, &stats{}); err == nil {
		t.Error("a certificate without a key was accepted")
	}
	d, _ = parseDest("tcp://h:1")
	if _, err := newSink(d, options{framing: "bogus"}, &stats{}); err == nil {
		t.Error("unknown framing accepted")
	}
}

func TestSink_Stdout(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	o := fastOpts()
	o.out = func(b []byte) { mu.Lock(); lines = append(lines, string(b)); mu.Unlock() }
	s, _ := mustSink(t, "stdout://", o)
	s.enqueue([]byte("a"))
	s.close(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(lines) != 1 || lines[0] != "a" {
		t.Errorf("%q", lines)
	}
}
