package agent

import (
	"context"
	"fmt"
	"log"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/mikus-loli/xui-agent/agentproto"
)

// Version is stamped by the release build.
var Version = "dev"

type Agent struct {
	cfg     *Config
	st      *State
	api     *APIClient
	xray    *Xray
	sampler Sampler
	stat    SysStat

	ackedCommands []int64

	lastFailedRevision string
	lastFailedAt       time.Time
	lastXrayError      string
	lastLatency        time.Duration
	interval           time.Duration

	upd             updateDeps
	lastUpdateCheck time.Time
}

func New(cfg *Config) *Agent {
	return &Agent{
		cfg:      cfg,
		xray:     NewXray(cfg),
		interval: agentproto.SyncIntervalSecs * time.Second,
		upd:      defaultUpdateDeps(),
	}
}

func (a *Agent) Run(ctx context.Context) error {
	state, err := LoadState(a.cfg.statePath())
	if err != nil {
		return err
	}
	a.st = state
	a.sampler.Restore(a.st.Counters)
	// An orphaned child would keep the inbound and API ports after a restart.
	defer a.xray.Stop()
	client, err := NewAPIClient(a.cfg)
	if err != nil {
		return err
	}
	a.api = client
	if a.st.Secret == "" {
		if err := a.enroll(ctx); err != nil {
			return err
		}
	}
	backoff := 2 * time.Second
	for {
		started := time.Now()
		err := a.syncOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		// A rolling dev build tracks its channel; check on startup and every 6h.
		if time.Since(a.lastUpdateCheck) >= updateCheckInterval {
			a.lastUpdateCheck = time.Now()
			if updated, uerr := a.checkForUpdate(ctx); uerr != nil {
				a.logf("update check: %v", uerr)
			} else if updated {
				return ErrRestartRequired
			}
		}
		if err != nil {
			a.logf("sync failed: %v", err)
			if waitCtx(ctx, backoff) != nil {
				return nil
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 2 * time.Second
		elapsed := time.Since(started)
		wait := a.interval - elapsed
		if wait < time.Second {
			wait = time.Second
		}
		if waitCtx(ctx, wait) != nil {
			return nil
		}
	}
}

func (a *Agent) enroll(ctx context.Context) error {
	if strings.TrimSpace(a.cfg.Token) == "" {
		return fmt.Errorf("not enrolled and no enroll token configured")
	}
	guid := a.st.Guid
	if guid == "" {
		guid = uuid.NewString()
	}
	hostname, _ := os.Hostname()
	response, err := a.api.Enroll(ctx, &agentproto.EnrollRequest{
		Token:    a.cfg.Token,
		Hostname: hostname,
		Version:  Version,
		Commit:   Commit,
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		GUID:     guid,
	})
	if err != nil {
		return fmt.Errorf("enroll: %w", err)
	}
	a.st.NodeId = response.NodeId
	a.st.Guid = response.Guid
	a.st.Secret = response.Secret
	// A fresh credential starts a new sample epoch on both sides; carrying an
	// unacked sample across it would re-bill traffic the panel already reset.
	a.st.PendingSample = nil
	a.st.LastSampleId = 0
	a.st.Counters = nil
	if response.SyncIntervalSecs > 0 {
		a.interval = time.Duration(response.SyncIntervalSecs) * time.Second
	}
	if err := a.st.save(a.cfg.statePath()); err != nil {
		return err
	}
	a.logf("enrolled node %d (%s)", response.NodeId, response.Guid)
	return nil
}

func (a *Agent) syncOnce(ctx context.Context) error {
	if !a.st.Disabled && a.xray.HasConfig() {
		if err := a.xray.EnsureRunning(); err != nil {
			a.lastXrayError = err.Error()
		}
	}
	state, statusMessage, _, apiPort := a.xray.Status()
	running := state == "running"
	// A sample is written to state before it is sent and only replaced once the
	// master acknowledges it, so a crash or lost response can neither lose nor
	// re-bill the traffic in it.
	var sample *agentproto.Sample
	if apiPort > 0 && a.st.PendingSample == nil {
		inbounds, clients, online, active, err := a.sampler.Collect(apiPort)
		if err != nil {
			a.lastXrayError = strings.TrimSpace("stats: " + err.Error())
		} else {
			a.lastXrayError = ""
			if len(inbounds) > 0 || len(clients) > 0 || len(online) > 0 {
				a.st.PendingSample = &agentproto.Sample{
					Id:                a.st.LastSampleId + 1,
					OnlineEmails:      online,
					ActiveInboundTags: active,
					InboundTraffics:   inbounds,
					ClientTraffics:    clients,
				}
				a.st.Counters = a.sampler.Counters()
				if err := a.st.save(a.cfg.statePath()); err != nil {
					return err
				}
			}
		}
	}
	sample = a.st.PendingSample
	if state == "crashed" || state == "stopped" {
		a.lastXrayError = strings.TrimSpace(statusMessage)
	}
	xrayVersion := ""
	if running {
		xrayVersion = a.xray.Version()
	}
	cpuPct, memPct, uptime, netUp, netDown := a.stat.Sample()
	request := &agentproto.SyncRequest{
		NodeId:          a.st.NodeId,
		Guid:            a.st.Guid,
		Version:         Version,
		Commit:          Commit,
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		XrayVersion:     xrayVersion,
		XrayState:       state,
		XrayError:       a.lastXrayError,
		AppliedRevision: a.xray.Revision(),
		CpuPct:          cpuPct,
		MemPct:          memPct,
		UptimeSecs:      uptime,
		NetUp:           netUp,
		NetDown:         netDown,
		LatencyMs:       roundUpLatencyMs(a.lastLatency),
		Sample:          sample,
		AckedCommandIds: append([]int64(nil), a.ackedCommands...),
	}
	syncStarted := time.Now()
	response, err := a.api.Sync(ctx, a.st.Secret, a.st.NodeId, request)
	if err != nil {
		return err
	}
	a.lastLatency = time.Since(syncStarted)
	if sample != nil && response.AckedSampleId >= sample.Id {
		a.st.LastSampleId = sample.Id
		a.st.PendingSample = nil
	}
	if !response.Enabled {
		a.xray.Stop()
		a.sampler.Reset()
		a.st.Counters = nil
		a.st.Disabled = true
		return a.st.save(a.cfg.statePath())
	}
	a.st.Disabled = false
	if response.SyncIntervalSecs > 0 {
		a.interval = time.Duration(response.SyncIntervalSecs) * time.Second
	}
	a.applyConfig(response)
	if err := a.runCommands(response.Commands); err != nil {
		a.logf("command failed: %v", err)
	}
	// Acked ids travel with the next request; a lost response simply replays them.
	a.ackedCommands = a.ackedCommands[:0]
	return a.st.save(a.cfg.statePath())
}

// A sub-millisecond loopback round-trip would otherwise report as 0 ("unknown").
func roundUpLatencyMs(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64((d + time.Millisecond - 1) / time.Millisecond)
}

func (a *Agent) applyConfig(response *agentproto.SyncResponse) {
	if len(response.Config) == 0 || response.Revision == "" || response.Revision == a.xray.Revision() {
		return
	}
	if response.Revision == a.lastFailedRevision && time.Since(a.lastFailedAt) < 30*time.Second {
		return
	}
	if err := a.xray.Apply(response.Config, response.Revision); err != nil {
		a.lastFailedRevision = response.Revision
		a.lastFailedAt = time.Now()
		a.lastXrayError = err.Error()
		a.logf("config %s rejected, keeping current core: %v", response.Revision, err)
		return
	}
	a.sampler.Reset()
	a.st.Counters = nil
	a.lastFailedRevision = ""
	a.lastXrayError = ""
	a.logf("applied config revision %s", response.Revision)
}

func (a *Agent) runCommands(commands []agentproto.Command) error {
	for _, command := range commands {
		a.ackedCommands = append(a.ackedCommands, command.Id)
		switch command.Kind {
		case agentproto.CommandRestartXray:
			if err := a.xray.Restart(); err != nil {
				a.lastXrayError = err.Error()
				return err
			}
			a.sampler.Reset()
		}
	}
	return nil
}

func (a *Agent) logf(format string, args ...any) {
	log.Printf(format, args...)
}

func waitCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
