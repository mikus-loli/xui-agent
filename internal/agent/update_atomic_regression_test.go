package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type updateFixture struct {
	cfg       *Config
	agentPath string
	geoPath   string
	tarball   []byte
	sum       string
	rel       *ghRelease
	srv       *httptest.Server
}

func newUpdateFixture(t *testing.T) *updateFixture {
	t.Helper()
	cfg := testConfig(t)
	if err := os.MkdirAll(filepath.Dir(cfg.XrayPath), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(cfg.XrayPath, []byte("OLD-XRAY"), 0o755); err != nil {
		t.Fatalf("seed xray: %v", err)
	}
	geoPath := filepath.Join(filepath.Dir(cfg.XrayPath), "geoip.dat")
	if err := os.WriteFile(geoPath, []byte("OLD-GEOIP"), 0o644); err != nil {
		t.Fatalf("seed geoip: %v", err)
	}
	agentPath := filepath.Join(t.TempDir(), "xui-agent")
	if err := os.WriteFile(agentPath, []byte("OLD-AGENT"), 0o755); err != nil {
		t.Fatalf("seed agent: %v", err)
	}
	tarball := writeTarball(t, []tarEntry{
		{"xui-agent/xui-agent", []byte("NEW-AGENT")},
		{"xui-agent/bin/" + xrayTarballName(), []byte("NEW-XRAY")},
		{"xui-agent/bin/geoip.dat", []byte("NEW-GEOIP")},
		{"xui-agent/bin/geosite.dat", []byte("NEW-GEOSITE")},
	})
	sum := sha256Hex(tarball)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tarball":
			w.Write(tarball)
		case "/sidecar":
			fmt.Fprintln(w, sum+"  asset.tar.gz")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	assetName := releaseAssetName()
	rel := &ghRelease{TagName: "v0.1.1", Assets: []ghAsset{
		{Name: assetName, BrowserDownloadURL: srv.URL + "/tarball", Size: len(tarball)},
		{Name: assetName + ".sha256", BrowserDownloadURL: srv.URL + "/sidecar"},
	}}
	return &updateFixture{cfg: cfg, agentPath: agentPath, geoPath: geoPath, tarball: tarball, sum: sum, rel: rel, srv: srv}
}

func (f *updateFixture) assertOldFiles(t *testing.T) {
	t.Helper()
	for path, want := range map[string]string{
		f.agentPath:    "OLD-AGENT",
		f.cfg.XrayPath: "OLD-XRAY",
		f.geoPath:      "OLD-GEOIP",
	} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want untouched %q", path, got, want)
		}
	}
}

func TestInstallUpdateFailureBeforeCommitLeavesRunningFilesUntouched(t *testing.T) {
	f := newUpdateFixture(t)
	f.rel.Assets = f.rel.Assets[:1]
	if err := installUpdateTo(context.Background(), f.cfg, f.rel, f.rel.Assets[0], f.agentPath); err == nil {
		t.Fatal("installUpdateTo accepted a release without a checksum sidecar")
	}
	f.assertOldFiles(t)
}

func TestInstallUpdateRollsBackWhenSecondReplacementFails(t *testing.T) {
	f := newUpdateFixture(t)
	blocker := f.cfg.XrayPath + ".old"
	if err := os.MkdirAll(blocker, 0o755); err != nil {
		t.Fatalf("mkdir blocker: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blocker, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	if err := installUpdateTo(context.Background(), f.cfg, f.rel, f.rel.Assets[0], f.agentPath); err == nil {
		t.Fatal("installUpdateTo succeeded even though the xray swap must fail")
	}
	f.assertOldFiles(t)
	if _, err := os.Stat(f.agentPath + ".new"); !os.IsNotExist(err) {
		t.Fatalf("staged agent .new was left behind: %v", err)
	}
}

func TestInstallUpdateRetriesAfterFailureAtFifteenMinutesAndSuccessAtSixHours(t *testing.T) {
	setVersion(t, "0.1.0")
	cfg := testConfig(t)
	cfg.UpdateRepo = "owner/repo"
	a := &Agent{cfg: cfg}
	calls := 0
	a.upd = updateDeps{
		fetchRelease: func(ctx context.Context, repo, tag string) (*ghRelease, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("api down")
			}
			return &ghRelease{TagName: "v0.1.0"}, nil
		},
		install: func(ctx context.Context, cfg *Config, rel *ghRelease, asset ghAsset) error {
			t.Fatal("install must not run when the release is already current")
			return nil
		},
	}
	t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	if _, err := a.maybeCheckForUpdate(context.Background(), t0); err == nil {
		t.Fatal("first failed check should report an error")
	}
	if calls != 1 {
		t.Fatalf("fetch calls = %d, want 1", calls)
	}
	if _, err := a.maybeCheckForUpdate(context.Background(), t0.Add(14*time.Minute)); err != nil {
		t.Fatalf("early retry: %v", err)
	}
	if calls != 1 {
		t.Fatalf("check ran again before 15m: calls=%d, want 1", calls)
	}
	retryAt := t0.Add(15 * time.Minute)
	if _, err := a.maybeCheckForUpdate(context.Background(), retryAt); err != nil {
		t.Fatalf("retry at 15m: %v", err)
	}
	if calls != 2 {
		t.Fatalf("fetch calls after 15m = %d, want 2", calls)
	}
	if _, err := a.maybeCheckForUpdate(context.Background(), retryAt.Add(5*time.Hour)); err != nil {
		t.Fatalf("before six-hour success interval: %v", err)
	}
	if calls != 2 {
		t.Fatalf("successful check re-ran before 6h: %d calls", calls)
	}
	if _, err := a.maybeCheckForUpdate(context.Background(), retryAt.Add(6*time.Hour)); err != nil {
		t.Fatalf("check after 6h: %v", err)
	}
	if calls != 3 {
		t.Fatalf("fetch calls after 6h = %d, want 3", calls)
	}
}
