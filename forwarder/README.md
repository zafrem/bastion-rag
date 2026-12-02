# Bastion forwarder

Reads Bastion events from NATS and writes them as **syslog** (RFC 5424), so that rsyslog, syslog-ng, Splunk, Elastic,
Graylog, Fluent Bit or any other collector can take them. It needs no Tracker: run it beside any combination of
modules that publish to NATS.

```
Sentinel / Vault / Navigator / Anchor ──► NATS (bastion.events.>) ──► forwarder ──► syslog collector
```

It is a separate program with its own `go.mod`; no module imports it and it imports no module.

## Run it

```bash
make forwarder FORWARDER_TO=tcp://logs.example:514     # from the repository root
# or
cd forwarder && go run . -nats nats://127.0.0.1:4222 -to tls://logs.example:6514 -ca ca.pem
```

Try it without a collector: `-to stdout://` prints each message.

| Flag | Environment | Default | |
|---|---|---|---|
| `-nats` | `FORWARDER_NATS_URL` | `nats://127.0.0.1:4222` | NATS token: `FORWARDER_NATS_TOKEN` |
| `-subject` | `FORWARDER_SUBJECT` | `bastion.events.>` | |
| `-to` | `FORWARDER_TO` | none, required | `tcp://`, `tls://`, `udp://`, `unix://` (stream), `unixgram://` (datagram, such as `/dev/log`), `stdout://` |
| `-facility` | | `local0` | |
| `-hostname` | | this machine | HOSTNAME field |
| `-framing` | | `octet` | on tcp, tls and unix: `octet` (RFC 6587) or `newline` |
| `-ca`, `-cert`, `-key` | | | trust for `tls://`; a client certificate for mutual TLS |
| `-queue-records`, `-queue-mb` | | 10000, 64 | most waiting for the collector |
| `-group` | | none | NATS queue group, so that several forwarders share the work |
| `-drain` | | `10s` | time allowed to send what is queued when stopping |

## What it sends

One message per event:

```
<130>1 2026-12-03T01:02:03.004005Z host sentinel 4242 injection_blocked [bastion@32473 event_id="e1" trace_id="t1" tenant_id="acme" event_type="injection_blocked"] {"event_id":"e1", ...the whole event... }
```

| Part | From |
|---|---|
| Priority | facility, and the event's `severity`: critical 2, error 3, warning 4, info 6, anything else 5 |
| Time | the event's own `timestamp`, else the time it arrived |
| APP-NAME | `module` |
| MSGID | `event_type` |
| Structured data | `event_id`, `trace_id`, `tenant_id` and `event_type`, so that a collector can filter without reading JSON. The element name uses `32473`, the number reserved for documentation: replace it with your own enterprise number if you have one |
| Message | the event as it arrived, JSON on one line, including its audit `signature` |

A message that is not a JSON object is skipped and counted as malformed.

## What to know

- **Delivery is at most once.** NATS core does not keep messages for a subscriber that is not there: events published
  while the forwarder is stopped are lost. While the collector is away the forwarder keeps trying, with pauses growing to
  30 seconds, and holds up to 10,000 messages (64 MB). Beyond that **new messages are dropped** and counted. A stream
  connection can lose the few messages written just before it breaks, which TCP does not report.
- **UDP** drops silently and has no framing; a message larger than the path allows may not arrive. Use `tcp://` or
  `tls://` for anything you must keep.
- **The signature is not checked here.** It travels in the message; whoever needs to trust the events must check it
  with Tracker's key. A syslog collector accepts messages from anyone who can reach it.
- **Events can hold personal data** (user names, source addresses, whatever a module put in `data`). Protect the
  collector as you would Tracker's own files, and use `tls://` outside a private network.
- Every minute it logs `received`, `sent`, `queued`, `dropped`, `malformed` and `send_failures`. Watch `dropped`.
- Stopping with SIGTERM or SIGINT sends what is queued for `-drain`, then reports how many were left.

## Speed

On one Apple M6 core, formatting an event takes about 2 µs, and formatting, queuing and sending it to a local TCP
collector about 2.4 µs: roughly 400,000 events per second (`go test -bench . ./forwarder`). It runs off the request path,
in its own process, so it adds nothing to a request's latency.

## Tests

`make test-forwarder` runs the format, framing, UDP, Unix socket, TLS (including refusing an untrusted collector),
queue limit, recovery and shutdown tests, and an end-to-end test against a small fake NATS server. It has **not** been
run against a real NATS server or a real syslog collector.
