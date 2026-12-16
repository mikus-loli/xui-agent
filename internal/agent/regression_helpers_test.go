package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mikus-loli/xui-agent/internal/xray"
	statsService "github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
)

type fakeStatsClient struct {
	emptyStatsClient
	mu      sync.Mutex
	inbound map[string][2]int64
	queries int
}

func (f *fakeStatsClient) QueryStats(_ context.Context, req *statsService.QueryStatsRequest, _ ...grpc.CallOption) (*statsService.QueryStatsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries++
	resp := &statsService.QueryStatsResponse{}
	if req.GetPattern() == "inbound>>>" {
		for tag, v := range f.inbound {
			resp.Stat = append(resp.Stat,
				&statsService.Stat{Name: "inbound>>>" + tag + ">>>traffic>>>uplink", Value: v[0]},
				&statsService.Stat{Name: "inbound>>>" + tag + ">>>traffic>>>downlink", Value: v[1]},
			)
		}
	}
	return resp, nil
}

func (f *fakeStatsClient) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.queries
}

func newFakeSampler(t *testing.T, fake *fakeStatsClient, now func() time.Time) *Sampler {
	t.Helper()
	var api xray.XrayAPI
	if err := api.Init(1); err != nil {
		t.Fatalf("init stats api: %v", err)
	}
	t.Cleanup(api.Close)
	var client statsService.StatsServiceClient = fake
	api.StatsServiceClient = &client
	return &Sampler{
		api:      api,
		port:     1,
		started:  true,
		counters: map[string]int64{},
		now:      now,
	}
}

func newSyncAgent(t *testing.T, serverURL string, st *State) *Agent {
	t.Helper()
	cfg := testConfig(t)
	cfg.Server = serverURL
	cfg.Token = "enroll-token"
	client, err := NewAPIClient(cfg)
	if err != nil {
		t.Fatalf("api client: %v", err)
	}
	return &Agent{
		cfg:      cfg,
		st:       st,
		api:      client,
		xray:     &Xray{cfg: cfg},
		interval: 5 * time.Second,
	}
}

func containsInt64(s []int64, want int64) bool {
	for _, v := range s {
		if v == want {
			return true
		}
	}
	return false
}

func countInt64(s []int64, want int64) int {
	n := 0
	for _, v := range s {
		if v == want {
			n++
		}
	}
	return n
}

func containsString(s []string, want string) bool {
	for _, v := range s {
		if v == want {
			return true
		}
	}
	return false
}
