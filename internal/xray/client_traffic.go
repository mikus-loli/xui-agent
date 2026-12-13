package xray

// ClientTraffic is one client's cumulative up/down bytes, keyed by email. The
// panel's model carries far more fields; an agent only reports these.
type ClientTraffic struct {
	Email string
	Up    int64
	Down  int64
}
