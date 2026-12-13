package agent

import (
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
)

type SysStat struct {
	lastAt              time.Time
	lastSent, lastRecvd uint64
}

// Sample reports panel-style host metrics; network values are bytes/second
// over the interval since the previous sample.
func (s *SysStat) Sample() (cpuPct, memPct float64, uptime uint64, netUp, netDown uint64) {
	if pcts, err := cpu.Percent(0, false); err == nil && len(pcts) > 0 {
		cpuPct = pcts[0]
	}
	if vm, err := mem.VirtualMemory(); err == nil && vm != nil {
		memPct = vm.UsedPercent
	}
	if up, err := host.Uptime(); err == nil {
		uptime = up
	}
	now := time.Now()
	var sent, recvd uint64
	if counters, err := net.IOCounters(false); err == nil {
		for _, counter := range counters {
			sent += counter.BytesSent
			recvd += counter.BytesRecv
		}
	}
	if !s.lastAt.IsZero() && sent >= s.lastSent && recvd >= s.lastRecvd {
		elapsed := now.Sub(s.lastAt).Seconds()
		if elapsed > 0 {
			netUp = uint64(float64(sent-s.lastSent) / elapsed)
			netDown = uint64(float64(recvd-s.lastRecvd) / elapsed)
		}
	}
	s.lastAt, s.lastSent, s.lastRecvd = now, sent, recvd
	return cpuPct, memPct, uptime, netUp, netDown
}
