package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/mikus-loli/xui-agent/agentproto"
)

func TestRunCommandsAcksOnlyAfterSuccessAndSkipsAcked(t *testing.T) {
	cfg := testConfig(t)
	a := &Agent{cfg: cfg, st: &State{NodeId: 1, Guid: "g", Secret: "s"}}
	restartCalls := 0
	a.restartXray = func() error {
		restartCalls++
		return errors.New("restart boom")
	}
	commands := []agentproto.Command{{Id: 7, Kind: agentproto.CommandRestartXray}}
	if err := a.runCommands(commands); err == nil {
		t.Fatal("runCommands hid the restart failure")
	}
	if containsInt64(a.ackedCommands, 7) {
		t.Fatalf("failed command 7 was acked: %v", a.ackedCommands)
	}
	if loaded, err := LoadState(cfg.statePath()); err != nil {
		t.Fatalf("load state: %v", err)
	} else if containsInt64(loaded.AckedCommands, 7) {
		t.Fatalf("failed command 7 was persisted as acked: %v", loaded.AckedCommands)
	}

	a.restartXray = func() error {
		restartCalls++
		return nil
	}
	if err := a.runCommands(commands); err != nil {
		t.Fatalf("retry runCommands: %v", err)
	}
	if !containsInt64(a.ackedCommands, 7) {
		t.Fatalf("successful command was not acked: %v", a.ackedCommands)
	}
	loaded, err := LoadState(cfg.statePath())
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if !containsInt64(loaded.AckedCommands, 7) {
		t.Fatalf("acked command was not persisted: %+v", loaded)
	}

	callsBefore := restartCalls
	if err := a.runCommands(commands); err != nil {
		t.Fatalf("duplicate runCommands: %v", err)
	}
	if restartCalls != callsBefore {
		t.Fatal("already acked command was executed again")
	}
	if got := countInt64(a.ackedCommands, 7); got != 1 {
		t.Fatalf("acked list contains %d copies of command 7, want 1", got)
	}

	loaded, err = LoadState(cfg.statePath())
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	restarted := &Agent{cfg: cfg, st: loaded, ackedCommands: append([]int64(nil), loaded.AckedCommands...)}
	restartedCalls := 0
	restarted.restartXray = func() error {
		restartedCalls++
		return nil
	}
	if err := restarted.runCommands(commands); err != nil {
		t.Fatalf("runCommands after restart: %v", err)
	}
	if restartedCalls != 0 {
		t.Fatal("persisted acked command was executed again after an agent restart")
	}
}

func TestSyncSendsAcksOnNextRequestAndClearsAfterResponse(t *testing.T) {
	var mu sync.Mutex
	var acksPerRequest [][]int64
	call := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		call++
		n := call
		mu.Unlock()
		var req agentproto.SyncRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode sync: %v", err)
		}
		mu.Lock()
		acksPerRequest = append(acksPerRequest, append([]int64(nil), req.AckedCommandIds...))
		mu.Unlock()
		resp := agentproto.SyncResponse{NodeId: 1, Guid: "g", Enabled: true}
		if n == 1 {
			resp.Commands = []agentproto.Command{{Id: 9, Kind: agentproto.CommandRestartXray}}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	a := newSyncAgent(t, srv.URL, &State{NodeId: 1, Guid: "g", Secret: "secret"})
	a.restartXray = func() error { return nil }
	if err := a.syncOnce(context.Background()); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if !containsInt64(a.ackedCommands, 9) {
		t.Fatalf("after successful command ackedCommands = %v, want command 9", a.ackedCommands)
	}
	if err := a.syncOnce(context.Background()); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	mu.Lock()
	acks := append([][]int64(nil), acksPerRequest...)
	mu.Unlock()
	if len(acks) != 2 {
		t.Fatalf("server saw %d sync requests, want 2", len(acks))
	}
	if containsInt64(acks[0], 9) {
		t.Fatalf("first request carried command ack 9 before execution: %v", acks[0])
	}
	if !containsInt64(acks[1], 9) {
		t.Fatal("command ack 9 was never sent to the panel")
	}
	if containsInt64(a.ackedCommands, 9) {
		t.Fatalf("delivered command ack was not cleared: %v", a.ackedCommands)
	}
	loaded, err := LoadState(a.cfg.statePath())
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if containsInt64(loaded.AckedCommands, 9) {
		t.Fatalf("delivered command ack stayed persisted: %v", loaded.AckedCommands)
	}
}
