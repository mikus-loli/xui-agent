//go:build !arm

package agent

import "runtime"

// releasePlatform names this host's release asset; install-agent.sh's arch()
// uses the same labels. Only 32-bit ARM splits via GOARM (see _arm.go).
func releasePlatform() string { return runtime.GOARCH }
