package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Syslog severities (RFC 5424 section 6.2.1) and the facilities a deployment would use.
const (
	sevCritical = 2
	sevError    = 3
	sevWarning  = 4
	sevNotice   = 5
	sevInfo     = 6
)

// sdID names the structured-data element. 32473 is the enterprise number RFC 5612 reserves for documentation:
// replace it with one of your own if you register one. Collectors treat the element as opaque.
const sdID = "bastion@32473"

var facilities = map[string]int{
	"user": 1, "daemon": 3, "auth": 4, "authpriv": 10,
	"local0": 16, "local1": 17, "local2": 18, "local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23,
}

// event holds the parts of a Bastion event that the syslog header and structured data need. The whole event is
// forwarded as the message body, so nothing here has to be complete.
type event struct {
	EventID   string `json:"event_id"`
	TraceID   string `json:"trace_id"`
	Module    string `json:"module"`
	EventType string `json:"event_type"`
	Severity  string `json:"severity"`
	TenantID  string `json:"tenant_id"`
	Timestamp any    `json:"timestamp"`
}

// when returns the event's own time, or the fallback when it has none that can be read.
func (e event) when(fallback time.Time) time.Time {
	switch v := e.Timestamp.(type) {
	case float64: // nanoseconds since 1970, as every module publishes it
		if v > 0 {
			return time.Unix(0, int64(v))
		}
	case string:
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t
		}
	}
	return fallback
}

func severityOf(s string) int {
	switch strings.ToLower(s) {
	case "critical":
		return sevCritical
	case "error":
		return sevError
	case "warning":
		return sevWarning
	case "info":
		return sevInfo
	}
	return sevNotice
}

// header turns a value into a header field: printable ASCII without spaces, at most max long, "-" when empty.
func header(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= max {
			break
		}
		if r > 32 && r < 127 {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}

// sdValue escapes a structured-data value (RFC 5424 section 6.3.3).
func sdValue(s string) string {
	return sdEscaper.Replace(strings.ToValidUTF8(s, "\uFFFD"))
}

var sdEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `]`, `\]`)

// formatter builds RFC 5424 messages.
type formatter struct {
	facility int
	host     string
	procID   string
	now      func() time.Time
}

// format returns one message for the JSON event. The event is the body, unchanged except that whitespace is
// removed so that it stays on one line. It reports an error for anything that is not a JSON object.
func (f formatter) format(raw []byte) ([]byte, error) {
	var ev event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, fmt.Errorf("not a JSON event: %w", err)
	}
	var body bytes.Buffer
	if err := json.Compact(&body, raw); err != nil {
		return nil, err
	}
	if body.Bytes()[0] != '{' {
		return nil, fmt.Errorf("not a JSON object")
	}

	var sd strings.Builder
	sd.WriteString("[" + sdID)
	for _, kv := range [][2]string{{"event_id", ev.EventID}, {"trace_id", ev.TraceID}, {"tenant_id", ev.TenantID}, {"event_type", ev.EventType}} {
		if kv[1] != "" {
			fmt.Fprintf(&sd, ` %s="%s"`, kv[0], sdValue(kv[1]))
		}
	}
	sd.WriteString("]")

	ts := ev.when(f.now()).UTC().Format("2006-01-02T15:04:05.000000Z")
	pri := f.facility*8 + severityOf(ev.Severity)
	msg := fmt.Sprintf("<%d>1 %s %s %s %s %s %s %s",
		pri, ts, header(f.host, 255), header(ev.Module, 48), header(f.procID, 128), header(ev.EventType, 32), sd.String(), body.String())
	return []byte(msg), nil
}
