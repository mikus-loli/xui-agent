package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/mikus-loli/xui-agent/agentproto"
)

// State is the durable enrollment identity plus the sample batch that has not
// been acknowledged yet. Keeping the pending id here means a crash between
// sending and acking re-sends the same batch id, which the master drops once.
type State struct {
	NodeId        int                `json:"nodeId"`
	Guid          string             `json:"guid"`
	Secret        string             `json:"secret"`
	LastSampleId  int64              `json:"lastSampleId"`
	Counters      map[string]int64   `json:"counters,omitempty"`
	PendingSample *agentproto.Sample `json:"pendingSample,omitempty"`
	Disabled      bool               `json:"disabled,omitempty"`
	AckedCommands []int64            `json:"ackedCommandIds,omitempty"`
}

func LoadState(path string) (*State, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &State{}, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *State) save(path string) error {
	if s.Secret == "" {
		return errors.New("refusing to persist an empty agent secret")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
