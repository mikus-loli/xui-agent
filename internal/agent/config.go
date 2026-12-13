package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultDataDir  = "/etc/x-ui-agent"
	defaultSyncTime = 5 * time.Second
)

// Config is the agent's on-disk configuration. Server includes any panel base
// path (e.g. https://host:2053/panelpath) and is used verbatim for enrollment.
type Config struct {
	Server          string `json:"server"`
	Token           string `json:"token"`
	DataDir         string `json:"dataDir"`
	XrayPath        string `json:"xrayPath"`
	LogLevel        string `json:"logLevel"`
	InsecureSkipTLS bool   `json:"insecureSkipTls"`
	CACertFile      string `json:"caCertFile"`
	CertFile        string `json:"certFile"`
	KeyFile         string `json:"keyFile"`
	UpdateRepo      string `json:"updateRepo,omitempty"`
	UpdateTag       string `json:"updateTag,omitempty"`
	AutoUpdate      *bool  `json:"autoUpdate,omitempty"`
}

func LoadConfig(path string) (*Config, error) {
	// The file holds the enrollment token; tighten a hand-created copy too.
	if os.PathSeparator != '\\' {
		if info, statErr := os.Stat(path); statErr == nil && info.Mode().Perm()&0o077 != 0 {
			_ = os.Chmod(path, 0o600)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) normalize() error {
	c.Server = strings.TrimRight(strings.TrimSpace(c.Server), "/")
	if c.Server == "" {
		return errors.New("config: server is required")
	}
	parsed, err := url.Parse(c.Server)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("config: server must be an http(s) URL, got %q", c.Server)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		c.DataDir = defaultDataDir
	}
	abs, err := filepath.Abs(c.DataDir)
	if err != nil {
		return fmt.Errorf("config: dataDir: %w", err)
	}
	c.DataDir = abs
	if strings.TrimSpace(c.XrayPath) == "" {
		c.XrayPath = filepath.Join(c.DataDir, "bin", xrayBinaryName())
	}
	if strings.TrimSpace(c.LogLevel) == "" {
		c.LogLevel = "warning"
	}
	if strings.TrimSpace(c.UpdateRepo) == "" {
		c.UpdateRepo = defaultUpdateRepo
	}
	if strings.TrimSpace(c.UpdateTag) == "" {
		c.UpdateTag = defaultUpdateTag
	}
	return nil
}

func (c *Config) statePath() string  { return filepath.Join(c.DataDir, "state.json") }
func (c *Config) configPath() string { return filepath.Join(c.DataDir, "xray.json") }
func (c *Config) logDir() string     { return filepath.Join(c.DataDir, "logs") }

func (c *Config) syncURL() string { return c.Server + "/agent-api/sync" }
func (c *Config) enrollURL() string {
	return c.Server + "/agent-api/enroll"
}

func (c *Config) updateEnabled() bool { return c.AutoUpdate == nil || *c.AutoUpdate }
