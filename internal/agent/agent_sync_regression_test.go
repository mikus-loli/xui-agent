package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mikus-loli/xui-agent/agentproto"
)

func TestDisabledNodeDropsPendingSample(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(agentproto.SyncResponse{NodeId: 9, Guid: "guid-9", Enabled: false})
	}))
	defer srv.Close()

	a := newSyncAgent(t, srv.URL, &State{
		NodeId:       9,
		Guid:         "guid-9",
		Secret:       "secret",
		LastSampleId: 4,
		Counters:     map[string]int64{"in:edge:up": 10},
		PendingSample: &agentproto.Sample{
			Id:              5,
			OnlineEmails:    []string{"user@example.com"},
			InboundTraffics: []agentproto.TrafficEntry{{Tag: "edge", Up: 1, Down: 2}},
		},
	})
	if err := a.syncOnce(context.Background()); err != nil {
		t.Fatalf("syncOnce: %v", err)
	}
	if a.st.PendingSample != nil {
		t.Fatalf("disabled node kept a pending sample %+v; re-enabling would replay stale traffic", a.st.PendingSample)
	}
	if !a.st.Disabled {
		t.Fatal("node was not marked disabled")
	}
	loaded, err := LoadState(a.cfg.statePath())
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if loaded.PendingSample != nil {
		t.Fatalf("persisted state kept the stale pending sample %+v", loaded.PendingSample)
	}
}

func TestSyncReenrollsAfterUnauthorized(t *testing.T) {
	var mu sync.Mutex
	syncCalls, enrollCalls := 0, 0
	var secrets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent-api/enroll":
			mu.Lock()
			enrollCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(agentproto.EnrollResponse{
				NodeId: 12, Guid: "guid-12", Secret: "new-secret", SyncIntervalSecs: 5,
			})
		case "/agent-api/sync":
			mu.Lock()
			syncCalls++
			call := syncCalls
			secrets = append(secrets, r.Header.Get("Authorization"))
			mu.Unlock()
			if call == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":"agent credential was rotated"}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer new-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":"stale secret"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(agentproto.SyncResponse{NodeId: 12, Guid: "guid-12", Enabled: true, SyncIntervalSecs: 5})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := newSyncAgent(t, srv.URL, &State{
		NodeId: 11, Guid: "guid-11", Secret: "old-secret", LastSampleId: 4,
		PendingSample: &agentproto.Sample{Id: 5, InboundTraffics: []agentproto.TrafficEntry{{Tag: "edge", Up: 1, Down: 2}}},
	})
	if err := a.syncOnce(context.Background()); err != nil {
		t.Fatalf("syncOnce after 401: %v, want transparent re-enroll and retry", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if a.st.PendingSample != nil || a.st.LastSampleId != 0 {
		t.Fatalf("re-enroll kept old sample epoch: pending=%+v lastId=%d", a.st.PendingSample, a.st.LastSampleId)
	}
	if syncCalls != 2 || enrollCalls != 1 {
		t.Fatalf("sync calls = %d, enroll calls = %d; want 2 sync and 1 enroll", syncCalls, enrollCalls)
	}
	if len(secrets) < 2 || secrets[0] != "Bearer old-secret" || secrets[1] != "Bearer new-secret" {
		t.Fatalf("auth headers = %v, want old secret then new secret", secrets)
	}
	if a.st.Secret != "new-secret" || a.st.NodeId != 12 {
		t.Fatalf("state = secret %q node %d, want re-enrolled credentials", a.st.Secret, a.st.NodeId)
	}
	loaded, err := LoadState(a.cfg.statePath())
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if loaded.Secret != "new-secret" {
		t.Fatalf("persisted secret = %q, want new-secret", loaded.Secret)
	}
}

func TestSyncDoesNotLoopWhenReenrollFails(t *testing.T) {
	syncCalls, enrollCalls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/agent-api/enroll" {
			enrollCalls++
			http.Error(w, "enroll down", http.StatusInternalServerError)
			return
		}
		syncCalls++
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"agent credential was rotated"}`)
	}))
	defer srv.Close()

	a := newSyncAgent(t, srv.URL, &State{NodeId: 11, Guid: "guid-11", Secret: "old-secret"})
	if err := a.syncOnce(context.Background()); err == nil {
		t.Fatal("syncOnce succeeded even though re-enroll failed")
	}
	if syncCalls != 1 || enrollCalls != 1 {
		t.Fatalf("sync calls = %d, enroll calls = %d; want one attempt each without a tight loop", syncCalls, enrollCalls)
	}
}

func TestSyncSkipsSamplingWhenCoreIsStoppedEvenWithStalePort(t *testing.T) {
	var got *agentproto.SyncRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentproto.SyncRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode sync: %v", err)
		}
		got = &req
		_ = json.NewEncoder(w).Encode(agentproto.SyncResponse{NodeId: 1, Guid: "g", Enabled: true})
	}))
	defer srv.Close()

	fake := &fakeStatsClient{inbound: map[string][2]int64{"edge": {100, 200}}}
	s := newFakeSampler(t, fake, time.Now)
	a := newSyncAgent(t, srv.URL, &State{NodeId: 1, Guid: "g", Secret: "secret"})
	a.xray = &Xray{cfg: a.cfg, running: false, apiPort: 1}
	a.sampler = *s
	if err := a.syncOnce(context.Background()); err != nil {
		t.Fatalf("syncOnce: %v", err)
	}
	if fake.queryCount() != 0 {
		t.Fatalf("sampler queried the stopped core %d time(s)", fake.queryCount())
	}
	if a.st.PendingSample != nil {
		t.Fatalf("stopped core produced a pending sample: %+v", a.st.PendingSample)
	}
	if got == nil || got.Sample != nil {
		t.Fatalf("sync request sample = %+v, want none while the core is stopped", got)
	}
}

func TestSamplerKeepsActiveTagsForTwentySecondGrace(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fake := &fakeStatsClient{inbound: map[string][2]int64{"edge": {100, 200}}}
	s := newFakeSampler(t, fake, func() time.Time { return now })

	_, _, _, active, err := s.Collect(1)
	if err != nil {
		t.Fatalf("collect t0: %v", err)
	}
	if !containsString(active, "edge") {
		t.Fatalf("active tags at t0 = %v, want edge", active)
	}

	now = now.Add(19 * time.Second)
	inbounds, _, _, active, err := s.Collect(1)
	if err != nil {
		t.Fatalf("collect t+19s: %v", err)
	}
	if len(inbounds) != 0 {
		t.Fatalf("inbounds at t+19s = %+v, want no new traffic", inbounds)
	}
	if !containsString(active, "edge") {
		t.Fatalf("active tags at t+19s = %v, want edge kept within the 20s grace", active)
	}

	now = now.Add(time.Second)
	_, _, _, active, err = s.Collect(1)
	if err != nil {
		t.Fatalf("collect t+20s: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("active tags at t+20s = %v, want the tag dropped after grace", active)
	}
}
