package agent

import (
	"slices"
	"time"

	"github.com/mikus-loli/xui-agent/agentproto"
	"github.com/mikus-loli/xui-agent/internal/xray"
)

// Sampler reads the core's cumulative counters and turns them into deltas
// against its own last-seen totals. Counters survive an agent restart, so a
// restarted agent cannot re-bill traffic the master already applied.
const activeTagGrace = 20 * time.Second

type Sampler struct {
	api        xray.XrayAPI
	port       int
	started    bool
	counters   map[string]int64
	activeTags map[string]time.Time
	now        func() time.Time
}

func (s *Sampler) Restore(counters map[string]int64) {
	s.counters = make(map[string]int64, len(counters))
	for key, value := range counters {
		s.counters[key] = value
	}
}

func (s *Sampler) Counters() map[string]int64 {
	out := make(map[string]int64, len(s.counters))
	for key, value := range s.counters {
		out[key] = value
	}
	return out
}

func (s *Sampler) Reset() {
	s.api.Close()
	s.started = false
	s.port = 0
	s.counters = make(map[string]int64)
	s.activeTags = nil
}

func (s *Sampler) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// delta returns bytes since the previous poll. A total below the remembered
// one means the core restarted, so the whole total is new.
func (s *Sampler) delta(key string, total int64) int64 {
	if total <= 0 {
		s.counters[key] = 0
		return 0
	}
	last, seen := s.counters[key]
	s.counters[key] = total
	if !seen || total < last {
		return total
	}
	return total - last
}

func (s *Sampler) Collect(apiPort int) ([]agentproto.TrafficEntry, []agentproto.ClientTrafficEntry, []string, []string, error) {
	if apiPort <= 0 {
		return nil, nil, nil, nil, nil
	}
	if s.counters == nil {
		s.counters = make(map[string]int64)
	}
	if s.activeTags == nil {
		s.activeTags = make(map[string]time.Time)
	}
	if !s.started || s.port != apiPort {
		s.api.Close()
		if err := s.api.Init(apiPort); err != nil {
			s.started = false
			return nil, nil, nil, nil, err
		}
		s.started = true
		s.port = apiPort
	}
	inboundTotals, clientTotals, err := s.api.GetCumulativeTraffic()
	if err != nil {
		s.started = false
		return nil, nil, nil, nil, err
	}
	inbounds := make([]agentproto.TrafficEntry, 0, len(inboundTotals))
	activeTags := make([]string, 0, len(inboundTotals))
	for _, tr := range inboundTotals {
		if tr == nil || !tr.IsInbound || tr.Tag == "" {
			continue
		}
		up := s.delta("in:"+tr.Tag+":up", tr.Up)
		down := s.delta("in:"+tr.Tag+":down", tr.Down)
		if up <= 0 && down <= 0 {
			continue
		}
		inbounds = append(inbounds, agentproto.TrafficEntry{Tag: tr.Tag, Up: up, Down: down})
		activeTags = append(activeTags, tr.Tag)
		s.activeTags[tr.Tag] = s.nowTime()
	}
	now := s.nowTime()
	for tag, last := range s.activeTags {
		if now.Sub(last) >= activeTagGrace {
			delete(s.activeTags, tag)
			continue
		}
		if !slices.Contains(activeTags, tag) {
			activeTags = append(activeTags, tag)
		}
	}
	clients := make([]agentproto.ClientTrafficEntry, 0, len(clientTotals))
	onlineFallback := make([]string, 0, len(clientTotals))
	for _, tr := range clientTotals {
		if tr == nil || tr.Email == "" {
			continue
		}
		up := s.delta("cl:"+tr.Email+":up", tr.Up)
		down := s.delta("cl:"+tr.Email+":down", tr.Down)
		if up <= 0 && down <= 0 {
			continue
		}
		clients = append(clients, agentproto.ClientTrafficEntry{Email: tr.Email, Up: up, Down: down})
		onlineFallback = append(onlineFallback, tr.Email)
	}
	online := onlineFallback
	if users, err := s.api.GetOnlineUsers(); err == nil {
		online = online[:0]
		for _, user := range users {
			if user.Email != "" {
				online = append(online, user.Email)
			}
		}
	}
	return inbounds, clients, online, activeTags, nil
}
