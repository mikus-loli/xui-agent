package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// setVersion overrides the build-stamped Version for one test and restores it,
// so the self-update gate can be driven without relinking the binary.
func setVersion(t *testing.T, version string) {
	t.Helper()
	old := Version
	Version = version
	t.Cleanup(func() { Version = old })
}

func boolPtr(b bool) *bool { return &b }

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type tarEntry struct {
	name    string
	content []byte
}

// writeTarball builds the release archive layout extractTarball expects: every
// entry is a regular file under the "xui-agent" root.
func writeTarball(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(e.content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if _, err := tw.Write(e.content); err != nil {
			t.Fatalf("tar write %s: %v", e.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestUpdateNeeded(t *testing.T) {
	cases := []struct {
		name, current, latest string
		want                  bool
	}{
		{"newer release", "0.1.0", "v0.1.1", true},
		{"newer release without v", "0.1.0", "0.1.1", true},
		{"same release", "0.1.1", "v0.1.1", false},
		{"older release", "0.2.0", "v0.1.9", false},
		{"unstamped version", "dev", "v0.1.1", false},
		{"missing version", "", "v0.1.1", false},
		{"release tag is not semver", "0.1.0", "nightly", false},
		{"prerelease tag", "0.1.0", "v0.1.1-rc1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := updateNeeded(tc.current, tc.latest); got != tc.want {
				t.Fatalf("updateNeeded(%q, %q) = %v, want %v", tc.current, tc.latest, got, tc.want)
			}
		})
	}
}

func TestFetchGitHubReleaseLatestAndPinned(t *testing.T) {
	old := githubAPIBase
	t.Cleanup(func() { githubAPIBase = old })

	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		fmt.Fprint(w, `{"tag_name":"v0.1.2","assets":[]}`)
	}))
	defer srv.Close()
	githubAPIBase = srv.URL

	rel, err := fetchGitHubRelease(context.Background(), "owner/repo", "")
	if err != nil {
		t.Fatalf("fetch latest release: %v", err)
	}
	if rel.TagName != "v0.1.2" {
		t.Fatalf("latest tag = %q, want v0.1.2", rel.TagName)
	}
	if _, err := fetchGitHubRelease(context.Background(), "owner/repo", "v0.1.2"); err != nil {
		t.Fatalf("fetch pinned release: %v", err)
	}
	want := []string{"/repos/owner/repo/releases/latest", "/repos/owner/repo/releases/tags/v0.1.2"}
	if len(paths) != len(want) || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}

func TestVerifyChecksum(t *testing.T) {
	dir := t.TempDir()
	tarball := filepath.Join(dir, "asset.tar.gz")
	content := []byte("fake tarball bytes")
	if err := os.WriteFile(tarball, content, 0o644); err != nil {
		t.Fatalf("write tarball: %v", err)
	}
	sum := sha256Hex(content)

	var sidecarBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, sidecarBody)
	}))
	defer srv.Close()

	rel := &ghRelease{Assets: []ghAsset{{Name: "asset.tar.gz.sha256", BrowserDownloadURL: srv.URL}}}
	asset := ghAsset{Name: "asset.tar.gz", BrowserDownloadURL: srv.URL}

	cases := []struct {
		name, body string
		wantErr    bool
	}{
		{"matching checksum", sum + "  asset.tar.gz\n", false},
		{"mismatched checksum", "deadbeefdeadbeefdeadbeefdeadbeef  asset.tar.gz\n", true},
		{"non-hex checksum", "nothex  asset.tar.gz\n", true},
		{"empty checksum", "", true},
		{"whitespace checksum", "   \n\t  \n", true},
		{"short checksum", "deadbeef  asset.tar.gz\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sidecarBody = tc.body
			err := verifyChecksum(context.Background(), rel, asset, tarball)
			if tc.wantErr && err == nil {
				t.Fatal("checksum comparison accepted a bad sidecar")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("matching checksum rejected: %v", err)
			}
		})
	}
}

func TestVerifyChecksumRejectsMissingSidecar(t *testing.T) {
	dir := t.TempDir()
	tarball := filepath.Join(dir, "asset.tar.gz")
	if err := os.WriteFile(tarball, []byte("x"), 0o644); err != nil {
		t.Fatalf("write tarball: %v", err)
	}
	rel := &ghRelease{TagName: "v0.1.1", Assets: nil}
	if err := verifyChecksum(context.Background(), rel, ghAsset{Name: "asset.tar.gz"}, tarball); err == nil {
		t.Fatal("a release without a checksum sidecar must not skip checksum verification")
	}
}
func TestFindAsset(t *testing.T) {
	rel := &ghRelease{Assets: []ghAsset{
		{Name: "xui-agent-linux-amd64.tar.gz"},
		{Name: "xui-agent-linux-arm64.tar.gz"},
	}}
	if a, ok := findAsset(rel, "xui-agent-linux-arm64.tar.gz"); !ok || a.Name != "xui-agent-linux-arm64.tar.gz" {
		t.Fatalf("findAsset arm64 = %+v, %v, want the arm64 asset", a, ok)
	}
	if a, ok := findAsset(rel, "xui-agent-darwin-amd64.tar.gz"); ok {
		t.Fatalf("findAsset for a missing asset returned %+v, want false", a)
	}
}

func TestInstallUpdateReplacesAgentXrayAndGeo(t *testing.T) {
	cfg := testConfig(t)
	xrayName := xrayTarballName()
	agentPath := filepath.Join(t.TempDir(), "xui-agent")
	if err := os.WriteFile(agentPath, []byte("OLD-AGENT"), 0o755); err != nil {
		t.Fatalf("seed agent: %v", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfg.XrayPath), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(cfg.XrayPath, []byte("OLD-XRAY"), 0o755); err != nil {
		t.Fatalf("seed xray: %v", err)
	}
	geoDir := filepath.Dir(cfg.XrayPath)
	if err := os.WriteFile(filepath.Join(geoDir, "geoip.dat"), []byte("OLD-GEOIP"), 0o644); err != nil {
		t.Fatalf("seed geoip: %v", err)
	}

	tarball := writeTarball(t, []tarEntry{
		{"xui-agent/xui-agent", []byte("NEW-AGENT")},
		{"xui-agent/bin/" + xrayName, []byte("NEW-XRAY")},
		{"xui-agent/bin/geoip.dat", []byte("NEW-GEOIP")},
		{"xui-agent/bin/geosite.dat", []byte("NEW-GEOSITE")},
	})
	sum := sha256Hex(tarball)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tarball":
			w.Write(tarball)
		case "/sidecar":
			fmt.Fprintln(w, sum+"  asset.tar.gz")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	assetName := releaseAssetName()
	rel := &ghRelease{TagName: "v0.1.1", Assets: []ghAsset{
		{Name: assetName, BrowserDownloadURL: srv.URL + "/tarball", Size: len(tarball)},
		{Name: assetName + ".sha256", BrowserDownloadURL: srv.URL + "/sidecar"},
	}}

	if err := installUpdateTo(context.Background(), cfg, rel, rel.Assets[0], agentPath); err != nil {
		t.Fatalf("installUpdateTo: %v", err)
	}

	got, err := os.ReadFile(cfg.XrayPath)
	if err != nil {
		t.Fatalf("read xray: %v", err)
	}
	if string(got) != "NEW-XRAY" {
		t.Fatalf("xray = %q, want the staged NEW-XRAY", got)
	}
	if old, err := os.ReadFile(cfg.XrayPath + ".old"); err != nil || string(old) != "OLD-XRAY" {
		t.Fatalf("xray .old = %q, %v, want OLD-XRAY kept for rollback", old, err)
	}
	gotGeo, err := os.ReadFile(filepath.Join(geoDir, "geoip.dat"))
	if err != nil {
		t.Fatalf("read geoip: %v", err)
	}
	if string(gotGeo) != "NEW-GEOIP" {
		t.Fatalf("geoip = %q, want the staged NEW-GEOIP", gotGeo)
	}

	gotAgent, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatalf("read agent binary: %v", err)
	}
	if string(gotAgent) != "NEW-AGENT" {
		t.Fatalf("agent binary = %q, want the staged NEW-AGENT", gotAgent)
	}
	if oldAgent, err := os.ReadFile(agentPath + ".old"); err != nil || string(oldAgent) != "OLD-AGENT" {
		t.Fatalf("agent .old = %q, %v, want OLD-AGENT kept for rollback", oldAgent, err)
	}

	leftovers, err := filepath.Glob(filepath.Join(cfg.DataDir, updateStagePrefix+"*"))
	if err != nil {
		t.Fatalf("glob staging: %v", err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("staging dirs left behind: %v", leftovers)
	}
}

func TestCheckForUpdateInstallsWhenBehind(t *testing.T) {
	setVersion(t, "0.1.0")
	cfg := testConfig(t)
	cfg.UpdateRepo = "owner/repo"
	cfg.UpdateTag = ""
	a := New(cfg)

	var installCalls int
	a.upd = updateDeps{
		fetchRelease: func(ctx context.Context, repo, tag string) (*ghRelease, error) {
			if repo != "owner/repo" || tag != "" {
				t.Fatalf("fetchRelease got %q@%q, want owner/repo latest", repo, tag)
			}
			return &ghRelease{TagName: "v0.1.1", Assets: []ghAsset{{Name: releaseAssetName()}}}, nil
		},
		install: func(ctx context.Context, cfg *Config, rel *ghRelease, asset ghAsset) error {
			installCalls++
			return nil
		},
	}

	updated, err := a.checkForUpdate(context.Background())
	if err != nil {
		t.Fatalf("checkForUpdate: %v", err)
	}
	if !updated {
		t.Fatal("a stamped agent behind the release should report an update")
	}
	if installCalls != 1 {
		t.Fatalf("install calls = %d, want 1", installCalls)
	}
}

func TestCheckForUpdateSkips(t *testing.T) {
	cases := []struct {
		name       string
		version    string
		autoUpdate *bool
		rel        *ghRelease
		fetchErr   error
		wantErr    bool
		wantFetch  bool
	}{
		{"autoUpdate disabled", "0.1.0", boolPtr(false), nil, nil, false, false},
		{"unstamped dev build", "dev", nil, nil, nil, false, false},
		{"already current", "0.1.1", nil, &ghRelease{TagName: "v0.1.1"}, nil, false, true},
		{"release is older", "0.2.0", nil, &ghRelease{TagName: "v0.1.0"}, nil, false, true},
		{"release lacks the asset", "0.1.0", nil, &ghRelease{TagName: "v0.1.1", Assets: []ghAsset{{Name: "other.tar.gz"}}}, nil, true, true},
		{"fetch fails", "0.1.0", nil, nil, errors.New("api down"), true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setVersion(t, tc.version)
			cfg := testConfig(t)
			cfg.AutoUpdate = tc.autoUpdate
			a := New(cfg)

			fetched, installed := false, false
			a.upd = updateDeps{
				fetchRelease: func(ctx context.Context, repo, tag string) (*ghRelease, error) {
					fetched = true
					if tc.fetchErr != nil {
						return nil, tc.fetchErr
					}
					return tc.rel, nil
				},
				install: func(ctx context.Context, cfg *Config, rel *ghRelease, asset ghAsset) error {
					installed = true
					return nil
				},
			}

			_, err := a.checkForUpdate(context.Background())
			if tc.wantErr && err == nil {
				t.Fatal("expected an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if fetched != tc.wantFetch {
				t.Fatalf("fetched = %v, want %v", fetched, tc.wantFetch)
			}
			if installed {
				t.Fatal("install ran on a path that should not update")
			}
		})
	}
}

func TestNormalizeFillsUpdateDefaults(t *testing.T) {
	cfg := testConfig(t)
	if err := cfg.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if cfg.UpdateRepo != defaultUpdateRepo {
		t.Fatalf("UpdateRepo = %q, want %q", cfg.UpdateRepo, defaultUpdateRepo)
	}
	if cfg.UpdateTag != "" {
		t.Fatalf("UpdateTag = %q, want empty so the latest stable release is followed", cfg.UpdateTag)
	}
	if !cfg.updateEnabled() {
		t.Fatal("a nil AutoUpdate should default to enabled")
	}
	cfg.AutoUpdate = boolPtr(false)
	if cfg.updateEnabled() {
		t.Fatal("AutoUpdate=false should disable self-update")
	}
}
