package main

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

var fixed = time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC)

func testFormatter() formatter {
	return formatter{facility: facilities["local0"], host: "bastion-host", procID: "42", now: func() time.Time { return fixed }}
}

func TestFormat_Header(t *testing.T) {
	raw := `{"event_id":"e1","trace_id":"t1","module":"sentinel","event_type":"injection_blocked","severity":"critical","tenant_id":"acme","timestamp":1796259723004005006,"data":{"score":0.98}}`
	got, err := testFormatter().format([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := `<130>1 2026-12-03T01:02:03.004005Z bastion-host sentinel 42 injection_blocked [bastion@32473 event_id="e1" trace_id="t1" tenant_id="acme" event_type="injection_blocked"] ` + raw
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestFormat_SeverityAndFacility(t *testing.T) {
	for sev, want := range map[string]int{"critical": 2, "error": 3, "warning": 4, "info": 6, "": 5, "weird": 5, "WARNING": 4} {
		f := testFormatter()
		f.facility = facilities["local7"]
		got, err := f.format([]byte(`{"module":"m","severity":"` + sev + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		if pri := "<" + itoa(23*8+want) + ">1 "; !strings.HasPrefix(string(got), pri) {
			t.Errorf("severity %q: %.12s, want prefix %s", sev, got, pri)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestFormat_EscapesStructuredData(t *testing.T) {
	got, err := testFormatter().format([]byte(`{"module":"m","tenant_id":"a\"b]c\\d"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `tenant_id="a\"b\]c\\d"`) {
		t.Errorf("not escaped: %s", got)
	}
}

func TestFormat_HeaderFieldsAreSanitised(t *testing.T) {
	f := testFormatter()
	f.host = "bad host\n"
	got, err := f.format([]byte(`{"module":"sen tinel","event_type":"` + strings.Repeat("x", 80) + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.SplitN(string(got), " ", 8)
	if fields[2] != "bad_host_" || fields[3] != "sen_tinel" || len(fields[5]) != 32 {
		t.Errorf("header %q", fields[:6])
	}
	if g, _ := testFormatter().format([]byte(`{}`)); !strings.Contains(string(g), " - 42 - ") {
		t.Errorf("empty fields should be '-': %s", g)
	}
}

func TestFormat_TimestampSources(t *testing.T) {
	cases := map[string]string{
		`{"timestamp":"2026-05-17T10:00:00.5Z"}`: "2026-05-17T10:00:00.500000Z",
		`{"timestamp":0}`:                        "2026-12-03T01:02:03.000000Z",
		`{"timestamp":"garbage"}`:                "2026-12-03T01:02:03.000000Z",
		`{}`:                                     "2026-12-03T01:02:03.000000Z",
	}
	for in, want := range cases {
		got, err := testFormatter().format([]byte(in))
		if err != nil || strings.Fields(string(got))[1] != want {
			t.Errorf("%s: %s %v, want %s", in, got, err, want)
		}
	}
}

func TestFormat_BodyStaysOnOneLine(t *testing.T) {
	got, err := testFormatter().format([]byte("{\n  \"module\": \"m\",\n  \"data\": {\"a\": \"line1\\nline2\"}\n}"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(string(got), "\r\n") {
		t.Errorf("newline in message: %q", got)
	}
	if !strings.HasSuffix(string(got), `{"module":"m","data":{"a":"line1\nline2"}}`) {
		t.Errorf("body changed: %s", got)
	}
}

func TestFormat_RejectsWhatIsNotAnEvent(t *testing.T) {
	for _, in := range []string{``, `not json`, `[1,2]`, `"text"`, `42`, `{"module":`} {
		if _, err := testFormatter().format([]byte(in)); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}
