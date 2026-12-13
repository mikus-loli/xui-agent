//go:build !arm

package agent

import "runtime"

// releasePlatform names this host's release asset; install-agent.sh's arch()
// uses the same labels. 32-bit ARM splits via the armv5/armv6 build tags.
func releasePlatform() string { return runtime.GOARCH }
