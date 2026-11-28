package tests

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Tracker and the modules that report to it are developed separately. This test builds events with each module's
// own code and sends them to a running Tracker, which must accept all of them and recognise what they report.

type sample struct {
	raw     json.RawMessage
	ID      string         `json:"event_id"`
	Type    string         `json:"event_type"`
	Module  string         `json:"module"`
	Status  string         `json:"status"`
	TraceID string         `json:"trace_id"`
	Data    map[string]any `json:"data"`
}

// honeyDetections are the module events that report someone touching a honey-token. Creating or planting one is
// not among them.
var honeyDetections = map[string]bool{
	"honey_token_referenced": true, "honey_token_leaked": true, "honey_token_accessed": true, "honey_token_retrieved": true,
}

func run(t *testing.T, dir string, env []string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v in %s: %v\n%s", name, args, dir, err, out)
	}
}

func moduleSamples(t *testing.T) []sample {
	t.Helper()
	dir := t.TempDir()
	files := []string{filepath.Join(dir, "sentinel.jsonl"), filepath.Join(dir, "vault.jsonl"), filepath.Join(dir, "python.jsonl")}
	for i, pkg := range [][2]string{{"../sentinel", "./server"}, {"../vault", "./internal/events"}} {
		run(t, pkg[0], []string{"BASTION_EVENT_SAMPLES=" + files[i]}, "go", "test", "-count=1", "-run", "^TestEventSamples$", pkg[1])
	}
	run(t, ".", nil, "python3", "-I", "contract/dump_events.py", files[2],
		"navigator=../navigator/navigator/events.py", "anchor=../anchor/anchor/events.py")

	var out []sample
	seen := map[string]int{}
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("no samples written: %v", err)
		}
		lines := bufio.NewScanner(f)
		for lines.Scan() {
			s := sample{raw: bytes.Clone(lines.Bytes())}
			if err := json.Unmarshal(s.raw, &s); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			out = append(out, s)
			seen[s.Module]++
		}
		_ = f.Close()
	}
	for _, module := range []string{"sentinel", "vault", "navigator", "anchor"} {
		if seen[module] == 0 {
			t.Fatalf("no samples from %s", module)
		}
	}
	t.Logf("samples per module: %v", seen)
	return out
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startTracker runs a real Tracker without NATS and returns its base URL.
func startTracker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "tracker")
	run(t, "../tracker", nil, "go", "build", "-o", binary, "./cmd/tracker-cli")

	rest := freePort(t)
	config := filepath.Join(dir, "config.yaml")
	yaml := fmt.Sprintf("server: {rest_port: %d, grpc_port: %d}\nnats: {url: \"\"}\nmetrics: {enabled: false}\n", rest, freePort(t))
	if err := os.WriteFile(config, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	cmd := exec.Command(binary, "server")
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &log, &log
	cmd.Env = append(os.Environ(), "CONFIG_PATH="+config, "TRACKER_AUDIT_SECRET=contract-test-secret-of-32-bytes!!")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("tracker log:\n%s", log.String())
		}
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", rest)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if resp, err := http.Get(base + "/v1/health/live"); err == nil {
			_ = resp.Body.Close()
			return base
		}
		if time.Now().After(deadline) {
			t.Fatal("tracker did not start")
		}
	}
}

func get(t *testing.T, url string, into any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK && into != nil {
		if err := json.Unmarshal(body, into); err != nil {
			t.Fatalf("%s: %v: %s", url, err, body)
		}
	}
	return resp.StatusCode
}

func TestEventContract(t *testing.T) {
	samples := moduleSamples(t)
	base := startTracker(t)

	for _, s := range samples {
		body, _ := json.Marshal(map[string]any{"events": []json.RawMessage{s.raw}})
		resp, err := http.Post(base+"/v1/events/batch", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s.%s: HTTP %d", s.Module, s.Type, resp.StatusCode)
		}
	}

	var rejected []struct {
		Reason string `json:"reason"`
		Raw    sample `json:"raw"`
	}
	if code := get(t, base+"/v1/dead-letter", &rejected); code != http.StatusOK {
		t.Fatalf("dead letters: HTTP %d", code)
	}
	for _, r := range rejected {
		t.Errorf("Tracker rejected %s.%s: %s", r.Raw.Module, r.Raw.Type, r.Reason)
	}

	detections := 0
	for _, s := range samples {
		if code := get(t, base+"/v1/events/"+s.ID, nil); code != http.StatusOK {
			t.Errorf("%s.%s (status %q) was not stored: HTTP %d", s.Module, s.Type, s.Status, code)
		}
		if honeyDetections[s.Type] {
			detections++
		}
		if s.Type == "chunk_retrieved" {
			var sources json.RawMessage
			chunk, _ := s.Data["chunk_id"].(string)
			code := get(t, base+"/v1/lineage/"+s.TraceID+"/sources", &sources)
			if code != http.StatusOK || chunk == "" || !bytes.Contains(sources, []byte(`"`+chunk+`"`)) {
				t.Errorf("no lineage for the retrieved chunk %q: HTTP %d %s", chunk, code, sources)
			}
		}
	}

	var triggers []struct {
		EventID string `json:"event_id"`
	}
	get(t, base+"/v1/honey-tokens/HT-0001/triggers", &triggers)
	if detections != len(honeyDetections) || len(triggers) != detections {
		t.Errorf("%d honey-token detections among the samples (want %d kinds), %d triggers recorded", detections, len(honeyDetections), len(triggers))
	}
}
