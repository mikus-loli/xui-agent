// Command xui-agent runs a 3x-ui node without the panel: it enrolls with the
// master over outbound HTTPS, applies the rendered xray config, and reports
// traffic, online users and host metrics back.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/mikus-loli/xui-agent/internal/agent"
)

func main() {
	configPath := flag.String("config", defaultConfigPath(), "path to agent config.json")
	flag.Parse()

	log.SetOutput(os.Stderr)
	log.SetFlags(log.LstdFlags | log.LUTC)
	log.Printf("xui-agent %s starting", agent.Version)
	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		log.Fatalf("data dir: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := agent.New(cfg).Run(ctx); err != nil {
		if errors.Is(err, agent.ErrRestartRequired) {
			log.Print("update installed; exiting for restart")
			os.Exit(42)
		}
		log.Fatalf("agent: %v", err)
	}
	log.Print("stopped")
}

func defaultConfigPath() string {
	if os.PathSeparator == '\\' {
		return "config.json"
	}
	return "/etc/x-ui-agent/config.json"
}
