package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/mikus-loli/xui-agent/agentproto"
)

type APIClient struct {
	cfg  *Config
	http *http.Client
}

// ErrUnauthorized marks a rejected agent credential so the sync loop can
// re-enroll instead of backing off forever.
var ErrUnauthorized = errors.New("panel rejected agent credential")

func NewAPIClient(cfg *Config) (*APIClient, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.InsecureSkipTLS} //nolint:gosec // explicit opt-in
	if cfg.CACertFile != "" {
		pem, err := os.ReadFile(cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read ca file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("ca file contains no certificates")
		}
		tlsConfig.RootCAs = pool
	}
	if cfg.CertFile != "" || cfg.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}
	return &APIClient{
		cfg: cfg,
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{TLSClientConfig: tlsConfig, Proxy: http.ProxyFromEnvironment},
		},
	}, nil
}

func (c *APIClient) Enroll(ctx context.Context, req *agentproto.EnrollRequest) (*agentproto.EnrollResponse, error) {
	var resp agentproto.EnrollResponse
	if err := c.post(ctx, c.cfg.enrollURL(), "", req, 0, &resp); err != nil {
		return nil, err
	}
	if resp.NodeId <= 0 || resp.Secret == "" {
		return nil, errors.New("panel returned an incomplete enrollment response")
	}
	return &resp, nil
}

func (c *APIClient) Sync(ctx context.Context, secret string, nodeID int, req *agentproto.SyncRequest) (*agentproto.SyncResponse, error) {
	var resp agentproto.SyncResponse
	if err := c.post(ctx, c.cfg.syncURL(), secret, req, nodeID, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *APIClient) post(ctx context.Context, url, secret string, body any, nodeID int, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "x-ui-agent")
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	if nodeID > 0 {
		req.Header.Set("X-Agent-Node", strconv.Itoa(nodeID))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, 16<<20)
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(limited).Decode(&failure)
		if failure.Error == "" {
			failure.Error = resp.Status
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("%w: panel returned %d: %s", ErrUnauthorized, resp.StatusCode, failure.Error)
		}
		return fmt.Errorf("panel returned %d: %s", resp.StatusCode, failure.Error)
	}
	if err := json.NewDecoder(limited).Decode(out); err != nil {
		return fmt.Errorf("decode panel response: %w", err)
	}
	return nil
}
