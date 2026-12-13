//go:build arm

package agent

import "runtime"

func releasePlatform() string {
	switch runtime.GOARM {
	case 5:
		return "armv5"
	case 6:
		return "armv6"
	default:
		return "armv7"
	}
}
