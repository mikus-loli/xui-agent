package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeXrayScript is a stand-in core: it accepts `run -test -c config` (failing
// for a config marked INVALID) and runs as a long-lived process otherwise.
const fakeXrayScript = `#!/bin/sh
cfg=""
test_mode=0
for arg in "$@"; do
  cfg="$arg"
  if [ "$arg" = "-test" ]; then test_mode=1; fi
done
if [ "$test_mode" = 1 ]; then
  if grep -q INVALID "$cfg"; then
    echo "invalid config" >&2
    exit 1
  fi
  exit 0
fi
dir=$(dirname "$0")
echo $$ >> "$dir/starts"
trap 'echo $$ >> "'"$dir"'/stops"; exit 0' INT
while :; do sleep 0.05; done
`

func installFakeXray(t *testing.T, cfg *Config) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(cfg.XrayPath), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(cfg.XrayPath, []byte(fakeXrayScript), 0o755); err != nil {
		t.Fatalf("write fake xray: %v", err)
	}
}

func apiConfig(marker string) []byte {
	return []byte(fmt.Sprintf(`{"mark":%q,"log":{},"inbounds":[{"tag":"api","port":62789,"listen":"127.0.0.1","protocol":"dokodemo-door"}]}`, marker))
}

func readStartPIDs(t *testing.T, cfg *Config) []int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(cfg.XrayPath), "starts"))
	if err != nil {
		return nil
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			t.Fatalf("parse pid %q: %v", line, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func waitForStartPID(t *testing.T, cfg *Config, count int) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pids := readStartPIDs(t, cfg)
		if len(pids) >= count {
			return pids[count-1]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fake xray never started %d time(s)", count)
	return 0
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func waitForProcessExit(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d is still alive after %v", pid, within)
}

func TestStopReturnsBeforeGracefulTimeoutAndReapsCore(t *testing.T) {
	cfg := testConfig(t)
	installFakeXray(t, cfg)
	x := NewXray(cfg)
	defer x.Stop()
	if err := x.Apply(apiConfig("rev-1"), "rev-1"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	pid := waitForStartPID(t, cfg, 1)

	start := time.Now()
	x.Stop()
	elapsed := time.Since(start)
	if elapsed >= time.Second {
		t.Fatalf("Stop took %v; graceful stop should be far faster than the 3s timeout", elapsed)
	}
	waitForProcessExit(t, pid, time.Second)
	if state, _, _, apiPort := x.Status(); state == "running" || apiPort != 0 {
		t.Fatalf("after Stop status = (%q, port %d), want not running with port 0", state, apiPort)
	}
}

func TestApplyAndRestartReplaceRunningCorePromptly(t *testing.T) {
	cfg := testConfig(t)
	installFakeXray(t, cfg)
	x := NewXray(cfg)
	defer x.Stop()
	if err := x.Apply(apiConfig("rev-1"), "rev-1"); err != nil {
		t.Fatalf("apply rev-1: %v", err)
	}
	pid1 := waitForStartPID(t, cfg, 1)

	start := time.Now()
	if err := x.Apply(apiConfig("rev-2"), "rev-2"); err != nil {
		t.Fatalf("apply rev-2: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("Apply took %v; old core was not stopped promptly", elapsed)
	}
	pid2 := waitForStartPID(t, cfg, 2)
	if pid2 == pid1 {
		t.Fatal("Apply did not replace the running core process")
	}
	waitForProcessExit(t, pid1, time.Second)
	if state, _, rev, port := x.Status(); state != "running" || rev != "rev-2" || port != 62789 {
		t.Fatalf("after Apply status = (%q, %q, port %d), want running rev-2 port 62789", state, rev, port)
	}

	start = time.Now()
	if err := x.Restart(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("Restart took %v; old core was not stopped promptly", elapsed)
	}
	pid3 := waitForStartPID(t, cfg, 3)
	if pid3 == pid2 {
		t.Fatal("Restart did not spawn a fresh core process")
	}
	waitForProcessExit(t, pid2, time.Second)
}

func TestApplyRejectsInvalidConfigWithoutTouchingDiskOrCore(t *testing.T) {
	cfg := testConfig(t)
	installFakeXray(t, cfg)
	x := NewXray(cfg)
	defer x.Stop()
	if err := x.Apply(apiConfig("rev-1"), "rev-1"); err != nil {
		t.Fatalf("apply good config: %v", err)
	}
	pid := waitForStartPID(t, cfg, 1)
	goodOnDisk, err := os.ReadFile(cfg.configPath())
	if err != nil {
		t.Fatalf("read config: %v", err)
	}

	if err := x.Apply(apiConfig("INVALID"), "rev-2"); err == nil {
		t.Fatal("Apply accepted a config xray -test rejected")
	}
	onDisk, err := os.ReadFile(cfg.configPath())
	if err != nil {
		t.Fatalf("read config after failed apply: %v", err)
	}
	if string(onDisk) != string(goodOnDisk) {
		t.Fatalf("failed Apply left the rejected config on disk: %s", onDisk)
	}
	if state, _, rev, port := x.Status(); state != "running" || rev != "rev-1" || port != 62789 {
		t.Fatalf("failed Apply changed state = (%q, %q, port %d), want the old running core", state, rev, port)
	}
	if !processAlive(pid) {
		t.Fatal("failed Apply killed the running core")
	}
}
