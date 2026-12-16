package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func xrayBinaryName() string {
	if os.PathSeparator == '\\' {
		return "xray.exe"
	}
	return "xray"
}

// Xray owns the single xray child process and the config it was started with.
type Xray struct {
	cfg *Config

	mu        sync.Mutex
	cmd       *exec.Cmd
	done      chan struct{}
	waitErr   error
	running   bool
	revision  string
	apiPort   int
	version   string
	logFile   *os.File
	startedAt time.Time
}

func NewXray(cfg *Config) *Xray { return &Xray{cfg: cfg} }

// Apply validates the master-rendered config, then swaps the running core.
// The old core keeps serving if the new config fails `xray run -test`.
func (x *Xray) Apply(raw []byte, revision string) error {
	sanitized, apiPort, err := x.prepare(raw)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(x.cfg.configPath()), 0o750); err != nil {
		return err
	}
	if err := os.MkdirAll(x.cfg.logDir(), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(x.cfg.configPath()), ".config-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(sanitized); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := x.testConfig(tmpPath); err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	oldPort := x.apiPort
	x.stopLocked()
	if err := os.Rename(tmpPath, x.cfg.configPath()); err != nil {
		_ = x.startLocked()
		x.apiPort = oldPort
		return err
	}
	if err := x.startLocked(); err != nil {
		return err
	}
	x.apiPort = apiPort
	x.revision = revision
	return nil
}

// EnsureRunning restarts a dead core with the config already on disk.
func (x *Xray) EnsureRunning() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.running {
		return nil
	}
	return x.startLocked()
}

// HasConfig reports whether a master-rendered config has ever been written.
func (x *Xray) HasConfig() bool {
	_, err := os.Stat(x.cfg.configPath())
	return err == nil
}

// Restart forces a fresh core, discarding in-flight connections.
func (x *Xray) Restart() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	apiPort := x.apiPort
	x.stopLocked()
	if err := x.startLocked(); err != nil {
		return err
	}
	x.apiPort = apiPort
	return nil
}

func (x *Xray) prepare(raw []byte) ([]byte, int, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, 0, fmt.Errorf("master sent invalid config: %w", err)
	}
	logSection, _ := doc["log"].(map[string]any)
	if logSection == nil {
		logSection = map[string]any{}
		doc["log"] = logSection
	}
	logSection["access"] = filepath.Join(x.cfg.logDir(), "access.log")
	logSection["error"] = filepath.Join(x.cfg.logDir(), "error.log")
	if x.cfg.LogLevel != "" {
		logSection["loglevel"] = x.cfg.LogLevel
	}
	inbounds, _ := doc["inbounds"].([]any)
	apiPort := 0
	for _, entry := range inbounds {
		inbound, _ := entry.(map[string]any)
		if inbound == nil || inbound["tag"] != "api" {
			continue
		}
		if port, ok := inbound["port"].(float64); ok {
			apiPort = int(port)
		}
		break
	}
	if apiPort <= 0 {
		return nil, 0, errors.New("master config has no api inbound; traffic and online accounting need it")
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(doc); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), apiPort, nil
}

func (x *Xray) testConfig(configPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, x.cfg.XrayPath, "run", "-test", "-c", configPath).CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(out))
		if len(message) > 600 {
			message = message[len(message)-600:]
		}
		return fmt.Errorf("xray rejected the config: %w: %s", err, message)
	}
	return nil
}

func (x *Xray) startLocked() error {
	logFile, err := os.OpenFile(filepath.Join(x.cfg.logDir(), "agent-xray.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	// The core's lifetime is explicit (stopLocked), not ctx-bound.
	cmd := exec.CommandContext(context.Background(), x.cfg.XrayPath, "run", "-c", x.cfg.configPath())
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = os.Environ()
	if os.Getenv("XRAY_LOCATION_ASSET") == "" {
		cmd.Env = append(cmd.Env, "XRAY_LOCATION_ASSET="+filepath.Dir(x.cfg.XrayPath))
	}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("start xray: %w", err)
	}
	if x.logFile != nil {
		_ = x.logFile.Close()
	}
	x.logFile = logFile
	x.cmd = cmd
	done := make(chan struct{})
	x.done = done
	x.running = true
	x.waitErr = nil
	x.startedAt = time.Now()
	cmdCopy := cmd
	go func() {
		waitErr := cmdCopy.Wait()
		close(done)
		x.mu.Lock()
		defer x.mu.Unlock()
		if x.cmd != cmdCopy {
			return
		}
		x.running = false
		x.waitErr = waitErr
	}()
	return nil
}

func (x *Xray) stopLocked() {
	if x.cmd == nil || x.cmd.Process == nil {
		x.running = false
		x.apiPort = 0
		return
	}
	cmd := x.cmd
	done := x.done
	_ = cmd.Process.Signal(os.Interrupt)
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	} else if x.running {
		_ = cmd.Process.Kill()
	}
	x.running = false
	x.cmd = nil
	x.done = nil
	x.waitErr = nil
	x.apiPort = 0
	if x.logFile != nil {
		_ = x.logFile.Close()
		x.logFile = nil
	}
}

func (x *Xray) Stop() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.stopLocked()
}

// Status returns the state and error text the master shows on the nodes page.
func (x *Xray) Status() (state, message, revision string, apiPort int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	switch {
	case x.running:
		state = "running"
	case x.waitErr != nil:
		state = "crashed"
		message = x.waitErr.Error()
	case x.cmd != nil:
		state = "stopped"
	default:
		state = "not_started"
	}
	return state, message, x.revision, x.apiPort
}

func (x *Xray) Revision() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.revision
}

// Version probes the binary once; failures are not fatal for syncing.
func (x *Xray) Version() string {
	x.mu.Lock()
	if x.version != "" {
		version := x.version
		x.mu.Unlock()
		return version
	}
	x.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, x.cfg.XrayPath, "-version").CombinedOutput()
	version := strings.TrimSpace(string(out))
	if err != nil {
		return ""
	}
	if idx := strings.IndexByte(version, '\n'); idx >= 0 {
		version = version[:idx]
	}
	if len(version) > 120 {
		version = version[:120]
	}
	x.mu.Lock()
	x.version = version
	x.mu.Unlock()
	return version
}
