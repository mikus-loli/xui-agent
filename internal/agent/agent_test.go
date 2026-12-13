package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mikus-loli/xui-agent/agentproto"
)

func testConfig(t *testing.T) *Config {
	t.Helper()
	dir := t.TempDir()
	return &Config{
		Server:   "https://panel.example.com",
		DataDir:  dir,
		XrayPath: filepath.Join(dir, "bin", "xray"),
		LogLevel: "warning",
	}
}

func TestPrepareRewritesLogsAndFindsAPIPort(t *testing.T) {
	cfg := testConfig(t)
	x := NewXray(cfg)
	raw := []byte(`{
		"log": {"access": "/var/log/xray/access.log", "error": "/var/log/xray/error.log", "loglevel": "info"},
		"inbounds": [
			{"tag": "api", "port": 62789, "listen": "127.0.0.1", "protocol": "dokodemo-door"},
			{"tag": "edge-vless", "port": 20001, "protocol": "vless"}
		]
	}`)
	sanitized, apiPort, err := x.prepare(raw)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if apiPort != 62789 {
		t.Fatalf("api port = %d, want 62789", apiPort)
	}
	var doc struct {
		Log struct {
			Access   string `json:"access"`
			Error    string `json:"error"`
			LogLevel string `json:"loglevel"`
		} `json:"log"`
	}
	if err := json.Unmarshal(sanitized, &doc); err != nil {
		t.Fatalf("decode sanitized config: %v", err)
	}
	if doc.Log.Access != filepath.Join(cfg.logDir(), "access.log") {
		t.Fatalf("access log = %q, want under agent log dir", doc.Log.Access)
	}
	if doc.Log.Error != filepath.Join(cfg.logDir(), "error.log") {
		t.Fatalf("error log = %q, want under agent log dir", doc.Log.Error)
	}
	if doc.Log.LogLevel != "warning" {
		t.Fatalf("log level = %q, want agent config to win", doc.Log.LogLevel)
	}
}

func TestPrepareRejectsConfigWithoutAPIInbound(t *testing.T) {
	x := NewXray(testConfig(t))
	_, _, err := x.prepare([]byte(`{"inbounds":[{"tag":"edge-vless","port":20001}]}`))
	if err == nil || !strings.Contains(err.Error(), "api inbound") {
		t.Fatalf("error = %v, want a missing api inbound error", err)
	}
}

func TestPrepareRejectsMalformedMasterPayload(t *testing.T) {
	x := NewXray(testConfig(t))
	if _, _, err := x.prepare([]byte("<html>bad gateway</html>")); err == nil {
		t.Fatal("malformed master payload was accepted; the running core would be replaced")
	}
}

func TestStateRoundTripKeepsSampleSequence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	original := &State{
		NodeId: 7, Guid: "guid-7", Secret: "secret", LastSampleId: 41,
		Counters: map[string]int64{"in:edge-vless:up": 900},
		PendingSample: &agentproto.Sample{
			Id:              42,
			InboundTraffics: []agentproto.TrafficEntry{{Tag: "edge-vless", Up: 100, Down: 50}},
		},
	}
	if err := original.save(path); err != nil {
		t.Fatalf("save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o, want 600", info.Mode().Perm())
	}
	loaded, err := LoadState(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.NodeId != 7 || loaded.LastSampleId != 41 || loaded.PendingSample == nil || loaded.PendingSample.Id != 42 {
		t.Fatalf("loaded state = %+v, want node 7 with samples 41/42", loaded)
	}
	if loaded.Counters["in:edge-vless:up"] != 900 {
		t.Fatalf("counters = %v, want the persisted cumulative total", loaded.Counters)
	}
	if got := loaded.PendingSample.InboundTraffics; len(got) != 1 || got[0].Up != 100 || got[0].Down != 50 {
		t.Fatalf("pending batch = %+v, want the unacked 100/50 sample", got)
	}
}

func TestLoadStateMissingFileStartsUnenrolled(t *testing.T) {
	state, err := LoadState(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("load missing state: %v", err)
	}
	if state.NodeId != 0 || state.Secret != "" {
		t.Fatalf("missing state = %+v, want zero value", state)
	}
}

func TestRoundUpLatencyMs(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want int64
	}{
		{0, 0},
		{time.Nanosecond, 1},
		{time.Millisecond, 1},
		{time.Millisecond + time.Nanosecond, 2},
	}
	for _, tc := range cases {
		if got := roundUpLatencyMs(tc.d); got != tc.want {
			t.Fatalf("roundUpLatencyMs(%v) = %d, want %d", tc.d, got, tc.want)
		}
	}
}
