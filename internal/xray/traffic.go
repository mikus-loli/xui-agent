package xray

// Traffic is Xray's up/down byte totals for one inbound or outbound tag.
type Traffic struct {
	IsInbound  bool
	IsOutbound bool
	Tag        string
	Up         int64
	Down       int64
}
