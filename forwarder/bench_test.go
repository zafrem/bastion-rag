package main

import (
	"io"
	"net"
	"testing"
)

const sampleEvent = `{"event_id":"b1","schema_version":"1.0","trace_id":"tr-88f1a09c","span_id":"s1","module":"sentinel","event_type":"input_validated","severity":"info","category":"operational","timestamp":1796259723004005006,"tenant_id":"acme","user_id":"john","request_id":"req-001","data":{"risk_score":0.02,"method":"regex+keyword+ml"},"pipeline_type":"full","duration_ms":1,"status":"passed","signature":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`

func BenchmarkFormat(b *testing.B) {
	f := testFormatter()
	raw := []byte(sampleEvent)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := f.format(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkToLocalTCP measures format, queue and send to a collector that discards everything.
func BenchmarkToLocalTCP(b *testing.B) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go io.Copy(io.Discard, c)
		}
	}()
	d, _ := parseDest("tcp://" + ln.Addr().String())
	st := &stats{}
	s, _ := newSink(d, options{records: b.N + 1, bytes: 1 << 40}, st)
	f := testFormatter()
	raw := []byte(sampleEvent)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m, _ := f.format(raw)
		s.enqueue(m)
	}
	for st.sent.Load() < uint64(b.N) {
		// wait for the sender to catch up so the time includes delivery
	}
	b.StopTimer()
	s.close(b.Context())
}
