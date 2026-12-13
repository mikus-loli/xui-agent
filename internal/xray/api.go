package xray

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	statsService "github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// trafficRegex / clientTrafficRegex parse Xray stat names into traffic records.
var (
	trafficRegex       = regexp.MustCompile(`(inbound|outbound)>>>([^>]+)>>>traffic>>>(downlink|uplink)`)
	clientTrafficRegex = regexp.MustCompile(`user>>>([^>]+)>>>traffic>>>(downlink|uplink)`)
)

// statsFamilies are polled one query each so one family's reply cannot take the
// others' counters down with it.
var statsFamilies = [...]string{"user>>>", "inbound>>>", "outbound>>>"}

// maxStatsReplyBytes replaces gRPC's 4 MiB default, which a ~45k-client stats
// reply reaches alone; the peer is the local core on loopback.
const maxStatsReplyBytes = 64 << 20

// XrayAPI is a gRPC client for the local Xray core's stats and online users —
// the read-only subset a push agent needs.
type XrayAPI struct {
	StatsServiceClient *statsService.StatsServiceClient
	grpcClient         *grpc.ClientConn
}

// Init connects to the Xray API server on the given loopback port.
func (x *XrayAPI) Init(apiPort int) error {
	if apiPort <= 0 || apiPort > math.MaxUint16 {
		return fmt.Errorf("invalid Xray API port: %d", apiPort)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", apiPort)
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxStatsReplyBytes)),
	)
	if err != nil {
		return fmt.Errorf("failed to connect to Xray API: %w", err)
	}

	x.grpcClient = conn
	ssClient := statsService.NewStatsServiceClient(conn)
	x.StatsServiceClient = &ssClient
	return nil
}

// Close closes the gRPC connection and resets the client state.
func (x *XrayAPI) Close() {
	if x.grpcClient != nil {
		x.grpcClient.Close()
	}
	x.StatsServiceClient = nil
}

// GetCumulativeTraffic returns totals since the core started; the agent persists
// them across restarts so a restart cannot re-bill traffic.
func (x *XrayAPI) GetCumulativeTraffic() ([]*Traffic, []*ClientTraffic, error) {
	if x.grpcClient == nil {
		return nil, nil, fmt.Errorf("xray api is not initialized")
	}
	if x.StatsServiceClient == nil {
		return nil, nil, fmt.Errorf("xray StatusServiceClient is not initialized")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
	defer cancel()

	tagTrafficMap := make(map[string]*Traffic)
	emailTrafficMap := make(map[string]*ClientTraffic)
	var failed []error
	for _, family := range statsFamilies {
		resp, err := (*x.StatsServiceClient).QueryStats(ctx, &statsService.QueryStatsRequest{Pattern: family, Reset_: false})
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", family, err))
			continue
		}
		for _, stat := range resp.GetStat() {
			// The core matches Pattern anywhere in the name; the prefix keeps it to one family.
			if !strings.HasPrefix(stat.Name, family) {
				continue
			}
			if matches := trafficRegex.FindStringSubmatch(stat.Name); len(matches) == 4 {
				processTraffic(matches, stat.Value, tagTrafficMap)
			} else if matches := clientTrafficRegex.FindStringSubmatch(stat.Name); len(matches) == 3 {
				processClientTraffic(matches, stat.Value, emailTrafficMap)
			}
		}
	}
	if len(failed) == len(statsFamilies) {
		return nil, nil, errors.Join(failed...)
	}

	return mapToSlice(tagTrafficMap), mapToSlice(emailTrafficMap), nil
}

// OnlineIP is one source address of a live connection, with the unix time
// (seconds) the core last dispatched a link from it.
type OnlineIP struct {
	IP       string
	LastSeen int64
}

// OnlineUser is a client email with at least one live connection plus the
// source IPs of those connections.
type OnlineUser struct {
	Email string
	IPs   []OnlineIP
}

// GetOnlineUsers returns every user with a live connection via GetUsersStats.
// Requires statsUserOnline; older cores return Unimplemented.
func (x *XrayAPI) GetOnlineUsers() ([]OnlineUser, error) {
	if x.grpcClient == nil {
		return nil, fmt.Errorf("xray api is not initialized")
	}
	if x.StatsServiceClient == nil {
		return nil, fmt.Errorf("xray StatsServiceClient is not initialized")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
	defer cancel()

	resp, err := (*x.StatsServiceClient).GetUsersStats(ctx, &statsService.GetUsersStatsRequest{})
	if err != nil {
		return nil, err
	}

	users := make([]OnlineUser, 0, len(resp.GetUsers()))
	for _, u := range resp.GetUsers() {
		if u == nil || u.GetEmail() == "" {
			continue
		}
		ips := make([]OnlineIP, 0, len(u.GetIps()))
		for _, entry := range u.GetIps() {
			if entry == nil || entry.GetIp() == "" {
				continue
			}
			ips = append(ips, OnlineIP{IP: entry.GetIp(), LastSeen: entry.GetLastSeen()})
		}
		users = append(users, OnlineUser{Email: u.GetEmail(), IPs: ips})
	}
	return users, nil
}

// processTraffic aggregates a traffic stat into trafficMap using regex matches.
func processTraffic(matches []string, value int64, trafficMap map[string]*Traffic) {
	isInbound := matches[1] == "inbound"
	tag := matches[2]
	isDown := matches[3] == "downlink"

	if tag == "api" {
		return
	}

	traffic, ok := trafficMap[tag]
	if !ok {
		traffic = &Traffic{IsInbound: isInbound, IsOutbound: !isInbound, Tag: tag}
		trafficMap[tag] = traffic
	}

	if isDown {
		traffic.Down = value
	} else {
		traffic.Up = value
	}
}

// processClientTraffic updates clientTrafficMap with upload/download values.
func processClientTraffic(matches []string, value int64, clientTrafficMap map[string]*ClientTraffic) {
	email := matches[1]
	isDown := matches[2] == "downlink"

	traffic, ok := clientTrafficMap[email]
	if !ok {
		traffic = &ClientTraffic{Email: email}
		clientTrafficMap[email] = traffic
	}

	if isDown {
		traffic.Down = value
	} else {
		traffic.Up = value
	}
}

// mapToSlice converts a map of pointers to a slice of pointers.
func mapToSlice[T any](m map[string]*T) []*T {
	result := make([]*T, 0, len(m))
	for _, v := range m {
		result = append(result, v)
	}
	return result
}
