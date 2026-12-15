package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mikus-loli/xui-agent/agentproto"
	"github.com/mikus-loli/xui-agent/internal/xray"
	statsService "github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
)

// emptyStatsClient is a reached-and-idle core: the API works and reports no
// traffic and no logged-in users.
type emptyStatsClient struct{}

func (emptyStatsClient) GetStats(context.Context, *statsService.GetStatsRequest, ...grpc.CallOption) (*statsService.GetStatsResponse, error) {
	return &statsService.GetStatsResponse{}, nil
}

func (emptyStatsClient) GetStatsOnline(context.Context, *statsService.GetStatsRequest, ...grpc.CallOption) (*statsService.GetStatsResponse, error) {
	return &statsService.GetStatsResponse{}, nil
}

func (emptyStatsClient) QueryStats(context.Context, *statsService.QueryStatsRequest, ...grpc.CallOption) (*statsService.QueryStatsResponse, error) {
	return &statsService.QueryStatsResponse{}, nil
}

func (emptyStatsClient) GetSysStats(context.Context, *statsService.SysStatsRequest, ...grpc.CallOption) (*statsService.SysStatsResponse, error) {
	return &statsService.SysStatsResponse{}, nil
}

func (emptyStatsClient) GetStatsOnlineIpList(context.Context, *statsService.GetStatsRequest, ...grpc.CallOption) (*statsService.GetStatsOnlineIpListResponse, error) {
	return &statsService.GetStatsOnlineIpListResponse{}, nil
}

func (emptyStatsClient) GetAllOnlineUsers(context.Context, *statsService.GetAllOnlineUsersRequest, ...grpc.CallOption) (*statsService.GetAllOnlineUsersResponse, error) {
	return &statsService.GetAllOnlineUsersResponse{}, nil
}

func (emptyStatsClient) GetUsersStats(context.Context, *statsService.GetUsersStatsRequest, ...grpc.CallOption) (*statsService.GetUsersStatsResponse, error) {
	return &statsService.GetUsersStatsResponse{}, nil
}

// An idle core still proves nobody is online; without an empty sample the
// panel cannot tell "zero users" from "never sampled" and shows unknown.
func TestSyncSendsEmptySampleWhenCoreHasNoActivity(t *testing.T) {
	var got *agentproto.SyncRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent-api/sync" {
			t.Errorf("path = %q, want /agent-api/sync", r.URL.Path)
		}
		var req agentproto.SyncRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode sync request: %v", err)
		}
		got = &req
		_ = json.NewEncoder(w).Encode(agentproto.SyncResponse{
			NodeId: 9, Guid: "guid-9", Enabled: true, SyncIntervalSecs: 5,
			Revision: "rev-1", AckedSampleId: 1, ServerTime: time.Now().Unix(),
		})
	}))
	defer srv.Close()

	var api xray.XrayAPI
	if err := api.Init(1); err != nil {
		t.Fatalf("init stats api: %v", err)
	}
	stats := statsService.StatsServiceClient(emptyStatsClient{})
	api.StatsServiceClient = &stats

	cfg := testConfig(t)
	cfg.Server = srv.URL
	apiClient, err := NewAPIClient(cfg)
	if err != nil {
		t.Fatalf("api client: %v", err)
	}
	a := &Agent{
		cfg:  cfg,
		st:   &State{NodeId: 9, Guid: "guid-9", Secret: "secret"},
		xray: &Xray{cfg: cfg, running: true, apiPort: 1},
		api:  apiClient,
	}
	a.sampler.api = api
	a.sampler.started = true
	a.sampler.port = 1
	a.interval = 5 * time.Second

	if err := a.syncOnce(context.Background()); err != nil {
		t.Fatalf("syncOnce: %v", err)
	}
	if got == nil {
		t.Fatal("panel never received a sync request")
	}
	if got.Sample == nil {
		t.Fatal("empty core activity produced no sample; the panel can only report online as unknown")
	}
	if got.Sample.Id != 1 {
		t.Fatalf("sample id = %d, want 1", got.Sample.Id)
	}
	if len(got.Sample.OnlineEmails) != 0 || len(got.Sample.InboundTraffics) != 0 || len(got.Sample.ClientTraffics) != 0 {
		t.Fatalf("sample = %+v, want an empty heartbeat sample", got.Sample)
	}
}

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
