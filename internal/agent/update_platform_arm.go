//go:build arm && !armv5 && !armv6

package agent

// 32-bit ARM defaults to armv7; the release build overrides it with the armv5
// or armv6 tag. install-agent.sh and the release assets use these labels.
func releasePlatform() string { return "armv7" }
