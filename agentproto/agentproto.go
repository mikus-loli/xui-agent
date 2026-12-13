// Package agentproto is the wire contract between this panel and x-ui-agent.
// It deliberately depends on nothing from the panel so the agent binary stays
// small and can be built from the same module without a database stack.
package agentproto

import "encoding/json"

const (
	// SyncIntervalSecs is the default cadence both sides agree on; the master
	// may shorten it, the agent never polls slower than this.
	SyncIntervalSecs = 5
)

type EnrollRequest struct {
	Token    string `json:"token"`
	Hostname string `json:"hostname"`
	Version  string `json:"version"`
	Commit   string `json:"commit,omitempty"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	GUID     string `json:"guid"`
}

type EnrollResponse struct {
	NodeId           int    `json:"nodeId"`
	Name             string `json:"name"`
	Guid             string `json:"guid"`
	Secret           string `json:"secret"`
	SyncIntervalSecs int    `json:"syncIntervalSecs"`
}

type TrafficEntry struct {
	Tag  string `json:"tag"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

type ClientTrafficEntry struct {
	Email string `json:"email"`
	Up    int64  `json:"up"`
	Down  int64  `json:"down"`
}

// Sample is one batch of counter deltas. Id is monotonic per enrollment and
// lets the master apply a retried batch exactly once.
type Sample struct {
	Id                int64                `json:"id"`
	InboundTraffics   []TrafficEntry       `json:"inboundTraffics,omitempty"`
	ClientTraffics    []ClientTrafficEntry `json:"clientTraffics,omitempty"`
	OnlineEmails      []string             `json:"onlineEmails,omitempty"`
	ActiveInboundTags []string             `json:"activeInboundTags,omitempty"`
}

type SyncRequest struct {
	NodeId          int     `json:"nodeId"`
	Guid            string  `json:"guid"`
	Version         string  `json:"version"`
	Commit          string  `json:"commit,omitempty"`
	OS              string  `json:"os"`
	Arch            string  `json:"arch"`
	XrayVersion     string  `json:"xrayVersion"`
	XrayState       string  `json:"xrayState"`
	XrayError       string  `json:"xrayError"`
	AppliedRevision string  `json:"appliedRevision"`
	CpuPct          float64 `json:"cpuPct"`
	MemPct          float64 `json:"memPct"`
	UptimeSecs      uint64  `json:"uptimeSecs"`
	NetUp           uint64  `json:"netUp"`
	NetDown         uint64  `json:"netDown"`
	// Latency of the previous sync round-trip to the panel, reported one cycle late.
	LatencyMs       int64   `json:"latencyMs,omitempty"`
	Sample          *Sample `json:"sample,omitempty"`
	AckedCommandIds []int64 `json:"ackedCommandIds,omitempty"`
}

type Command struct {
	Id      int64  `json:"id"`
	Kind    string `json:"kind"`
	Payload string `json:"payload"`
}

type SyncResponse struct {
	NodeId           int             `json:"nodeId"`
	Guid             string          `json:"guid"`
	Enabled          bool            `json:"enabled"`
	SyncIntervalSecs int             `json:"syncIntervalSecs"`
	Revision         string          `json:"revision"`
	Config           json.RawMessage `json:"config,omitempty"`
	AckedSampleId    int64           `json:"ackedSampleId"`
	Commands         []Command       `json:"commands,omitempty"`
	ServerTime       int64           `json:"serverTime"`
}

const CommandRestartXray = "restart_xray"
