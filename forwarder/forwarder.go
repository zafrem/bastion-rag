package main

import (
	"context"
	"log"
	"time"

	"github.com/nats-io/nats.go"
)

// forwarder subscribes to NATS and hands every event to the sink as a syslog message.
type forwarder struct {
	nc  *nats.Conn
	f   formatter
	out *sink
	st  *stats
}

// natsOptions are the settings for the NATS connection.
type natsOptions struct {
	url     string
	subject string
	group   string
	token   string
}

// connect subscribes. NATS need not be up: the connection is retried for as long as the process runs.
func connect(o natsOptions, f formatter, out *sink, st *stats) (*forwarder, error) {
	fw := &forwarder{f: f, out: out, st: st}
	opts := []nats.Option{
		nats.Name("bastion-forwarder"),
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.IgnoreAuthErrorAbort(),
		nats.ReconnectWait(2 * time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { log.Printf("[nats] disconnected: %v", err) }),
		nats.ReconnectHandler(func(_ *nats.Conn) { log.Println("[nats] reconnected") }),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { log.Printf("[nats] error: %v", err) }),
	}
	if o.token != "" {
		opts = append(opts, nats.Token(o.token))
	}
	nc, err := nats.Connect(o.url, opts...)
	if err != nil {
		return nil, err
	}
	fw.nc = nc
	if o.group != "" {
		_, err = nc.QueueSubscribe(o.subject, o.group, fw.handle)
	} else {
		_, err = nc.Subscribe(o.subject, fw.handle)
	}
	if err != nil {
		nc.Close()
		return nil, err
	}
	return fw, nil
}

func (fw *forwarder) handle(m *nats.Msg) {
	fw.st.received.Add(1)
	msg, err := fw.f.format(m.Data)
	if err != nil {
		fw.st.malformed.Add(1)
		log.Printf("[forwarder] skipped a message on %s: %v", m.Subject, err)
		return
	}
	fw.out.enqueue(msg)
}

// stop ends the subscription, then lets the queue drain until ctx ends. It returns the messages left unsent.
func (fw *forwarder) stop(ctx context.Context) int {
	if err := fw.nc.Drain(); err != nil { // delivers what NATS already holds for us
		log.Printf("[nats] drain: %v", err)
		fw.nc.Close()
	}
	for !fw.nc.IsClosed() {
		select {
		case <-ctx.Done():
			return fw.out.close(ctx)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return fw.out.close(ctx)
}
