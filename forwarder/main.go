// Command forwarder reads Bastion events from NATS and writes them as syslog (RFC 5424), so that any syslog
// collector, SIEM or log shipper can take them without Tracker.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func main() {
	var (
		natsURL  = flag.String("nats", env("FORWARDER_NATS_URL", "nats://127.0.0.1:4222"), "NATS server (env FORWARDER_NATS_URL); the token comes from FORWARDER_NATS_TOKEN")
		subject  = flag.String("subject", env("FORWARDER_SUBJECT", "bastion.events.>"), "subject to read")
		group    = flag.String("group", "", "NATS queue group: with several forwarders in one group each event goes to one of them")
		to       = flag.String("to", env("FORWARDER_TO", ""), "destination (env FORWARDER_TO): tcp://host:514, tls://host:6514, udp://host:514, unix:///path, unixgram:///dev/log or stdout://")
		facility = flag.String("facility", "local0", "syslog facility")
		host     = flag.String("hostname", "", "HOSTNAME field (default: this machine's name)")
		framing  = flag.String("framing", framingOctet, "framing on tcp, tls and unix: octet (RFC 6587) or newline")
		ca       = flag.String("ca", "", "CA certificate (PEM) for tls://")
		cert     = flag.String("cert", "", "client certificate (PEM) for tls://, with -key")
		key      = flag.String("key", "", "client key (PEM)")
		qRecords = flag.Int("queue-records", 10000, "most messages waiting for the destination")
		qMB      = flag.Int("queue-mb", 64, "most megabytes waiting for the destination")
		drain    = flag.Duration("drain", 10*time.Second, "how long to try sending what is queued when stopping")
	)
	flag.Parse()

	if *to == "" {
		log.Fatal("set the destination with -to or FORWARDER_TO, for example -to tcp://logs.example:514")
	}
	d, err := parseDest(*to)
	if err != nil {
		log.Fatal(err)
	}
	fac, ok := facilities[strings.ToLower(*facility)]
	if !ok {
		log.Fatalf("unknown facility %q", *facility)
	}
	if *host == "" {
		*host, _ = os.Hostname()
	}

	st := &stats{}
	out, err := newSink(d, options{records: *qRecords, bytes: *qMB << 20, framing: *framing,
		tls: tlsFiles{*ca, *cert, *key}}, st)
	if err != nil {
		log.Fatal(err)
	}
	f := formatter{facility: fac, host: *host, procID: fmt.Sprint(os.Getpid()), now: time.Now}
	fw, err := connect(natsOptions{url: *natsURL, subject: *subject, group: *group, token: os.Getenv("FORWARDER_NATS_TOKEN")}, f, out, st)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("[forwarder] %s -> %s://%s", *subject, d.scheme, d.addr)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			report(st, out)
		case <-stop:
			ctx, cancel := context.WithTimeout(context.Background(), *drain)
			left := fw.stop(ctx)
			cancel()
			report(st, out)
			if left > 0 {
				log.Printf("[forwarder] stopped with %d messages unsent", left)
			}
			return
		}
	}
}

func report(st *stats, out *sink) {
	log.Printf("[forwarder] received=%d sent=%d queued=%d dropped=%d malformed=%d send_failures=%d",
		st.received.Load(), st.sent.Load(), out.queued(), st.dropped.Load(), st.malformed.Load(), st.failures.Load())
}
