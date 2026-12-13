package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrRestartRequired signals an installed update needs a fresh process; main
// maps it to exit code 42 so systemd Restart=always brings the new binary up.
var ErrRestartRequired = errors.New("update installed; restart required")

// Commit is stamped by the dev-channel release build. An unstamped "dev" build
// never self-updates, mirroring Komari's unparseable-version skip.
var Commit = "dev"

const (
	defaultUpdateRepo     = "mikus-loli/xui-agent"
	defaultUpdateTag      = "dev-latest"
	updateCheckInterval   = 6 * time.Hour
	updateHTTPTimeout     = 60 * time.Second
	maxUpdateAssetSize    = int64(256 << 20)
	githubAPIBase         = "https://api.github.com"
	updateStagePrefix     = ".xui-agent-update."
	updateAssetNameFormat = "xui-agent-%s-%s.tar.gz"
)

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Body    string    `json:"body"`
	Assets  []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int    `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// updateDeps aggregates a check's external effects so tests can inject them.
type updateDeps struct {
	fetchRelease func(ctx context.Context, repo, tag string) (*ghRelease, error)
	install      func(ctx context.Context, cfg *Config, rel *ghRelease, asset ghAsset) error
}

func defaultUpdateDeps() updateDeps {
	return updateDeps{fetchRelease: fetchGitHubRelease, install: installUpdate}
}

// checkForUpdate compares this build's commit to the tracked release's and, when
// behind, installs the new agent/xray/geo and reports whether to restart. The
// rolling dev channel is commit-keyed, not semver, so this mirrors Komari's
// snapshot path (current != latest) rather than its version comparison.
func (a *Agent) checkForUpdate(ctx context.Context) (bool, error) {
	if runtime.GOOS != "linux" || !a.cfg.updateEnabled() || !selfUpdateStamped() {
		return false, nil
	}
	rel, err := a.upd.fetchRelease(ctx, a.cfg.UpdateRepo, a.cfg.UpdateTag)
	if err != nil {
		return false, fmt.Errorf("update: fetch %s@%s: %w", a.cfg.UpdateRepo, a.cfg.UpdateTag, err)
	}
	latest := parseReleaseCommit(rel.Body)
	if !updateNeeded(Commit, latest) {
		return false, nil
	}
	asset, ok := findAsset(rel, releaseAssetName())
	if !ok {
		return false, fmt.Errorf("update: release %s has no %s asset", rel.TagName, releaseAssetName())
	}
	if err := a.upd.install(ctx, a.cfg, rel, asset); err != nil {
		return false, err
	}
	a.logf("updated to %s (%s); restarting into the new build", rel.TagName, latest)
	return true, nil
}

func fetchGitHubRelease(ctx context.Context, repo, tag string) (*ghRelease, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s",
		githubAPIBase, url.PathEscape(owner), url.PathEscape(name), url.PathEscape(tag))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "xui-agent")
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: updateHTTPTimeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("github api returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, err
	}
	return &rel, nil
}

func splitRepo(slug string) (string, string, error) {
	parts := strings.Split(slug, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid repo %q, expected owner/name", slug)
	}
	return parts[0], parts[1], nil
}

// parseReleaseCommit pulls the commit out of the dev release body ("commit=<sha>");
// a stable release carries no such line, so this returns "" and the agent stands.
func parseReleaseCommit(body string) string {
	for _, line := range strings.Split(body, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "commit=")
		if !ok {
			continue
		}
		commit := strings.TrimSpace(rest)
		if validHex(commit) && len(commit) >= 7 && len(commit) <= 40 {
			return strings.ToLower(commit)
		}
	}
	return ""
}

func selfUpdateStamped() bool { return Commit != "" && Commit != "dev" }

func updateNeeded(current, latest string) bool {
	return selfUpdateStamped() && latest != "" && current != latest
}

func releaseAssetName() string {
	return fmt.Sprintf(updateAssetNameFormat, runtime.GOOS, releasePlatform())
}

func xrayTarballName() string {
	return fmt.Sprintf("xray-%s-%s", runtime.GOOS, releasePlatform())
}

func findAsset(rel *ghRelease, name string) (ghAsset, bool) {
	for _, asset := range rel.Assets {
		if asset.Name == name {
			return asset, true
		}
	}
	return ghAsset{}, false
}

// installUpdate stages the archive on the data dir's filesystem (a small tmpfs
// /tmp cannot hold the bundle, per the HK node), verifies its checksum, extracts
// it and atomically replaces xui-agent, xray and the geo data. The previous file
// is kept as .old for a manual rollback, matching Komari's go-update semantics.
func installUpdate(ctx context.Context, cfg *Config, rel *ghRelease, asset ghAsset) error {
	work, err := os.MkdirTemp(cfg.DataDir, updateStagePrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	tarball := filepath.Join(work, asset.Name)
	if err := downloadFile(ctx, asset.BrowserDownloadURL, tarball, maxUpdateAssetSize); err != nil {
		return fmt.Errorf("download %s: %w", asset.Name, err)
	}
	if err := verifyChecksum(ctx, rel, asset, tarball); err != nil {
		return err
	}
	src, err := extractTarball(work, tarball)
	if err != nil {
		return err
	}

	agentPath, err := currentExecutablePath()
	if err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(src, "xui-agent"), agentPath, 0o755); err != nil {
		return fmt.Errorf("replace %s: %w", agentPath, err)
	}
	if err := replaceFile(filepath.Join(src, "bin", xrayTarballName()), cfg.XrayPath, 0o755); err != nil {
		return fmt.Errorf("replace %s: %w", cfg.XrayPath, err)
	}
	geoDir := filepath.Dir(cfg.XrayPath)
	for _, geo := range []string{"geoip.dat", "geosite.dat", "geoip_IR.dat", "geosite_IR.dat", "geoip_RU.dat", "geosite_RU.dat"} {
		staged := filepath.Join(src, "bin", geo)
		if _, err := os.Stat(staged); err != nil {
			continue
		}
		if err := replaceFile(staged, filepath.Join(geoDir, geo), 0o644); err != nil {
			return fmt.Errorf("replace %s: %w", geo, err)
		}
	}
	return nil
}

func verifyChecksum(ctx context.Context, rel *ghRelease, asset ghAsset, tarball string) error {
	sidecar, ok := findAsset(rel, asset.Name+".sha256")
	if !ok {
		// No sidecar published for this release; allow, like install-agent.sh's 404.
		return nil
	}
	body, err := httpGetBody(ctx, sidecar.BrowserDownloadURL)
	if err != nil {
		return fmt.Errorf("checksum: %w", err)
	}
	expected := firstField(firstLine(body))
	actual, err := sha256File(tarball)
	if err != nil {
		return err
	}
	if !validHex(expected) || expected != actual {
		return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", asset.Name, expected, actual)
	}
	return nil
}

func downloadFile(ctx context.Context, downloadURL, dst string, limit int64) error {
	resp, err := httpGetResponse(ctx, downloadURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	written, err := io.Copy(out, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		out.Close()
		return err
	}
	if written > limit {
		out.Close()
		return fmt.Errorf("%s exceeds the %d byte cap", filepath.Base(dst), limit)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func httpGetResponse(ctx context.Context, getURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, getURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "xui-agent")
	return (&http.Client{Timeout: updateHTTPTimeout}).Do(req)
}

func httpGetBody(ctx context.Context, getURL string) (string, error) {
	resp, err := httpGetResponse(ctx, getURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func extractTarball(work, tarball string) (string, error) {
	file, err := os.Open(tarball)
	if err != nil {
		return "", err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	root := filepath.Clean(work)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		target := filepath.Join(work, header.Name)
		if target != root && !strings.HasPrefix(target, root+string(os.PathSeparator)) {
			continue
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(header.Mode))
			if err != nil {
				return "", err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return "", err
			}
			if err := out.Close(); err != nil {
				return "", err
			}
		}
	}
	src := filepath.Join(work, "xui-agent")
	required := []string{
		filepath.Join(src, "xui-agent"),
		filepath.Join(src, "bin", xrayTarballName()),
		filepath.Join(src, "bin", "geoip.dat"),
		filepath.Join(src, "bin", "geosite.dat"),
	}
	for _, path := range required {
		if _, err := os.Stat(path); err != nil {
			return "", fmt.Errorf("unexpected archive layout: %s missing", filepath.Base(path))
		}
	}
	return src, nil
}

// replaceFile copies the staged file beside its destination, keeps the current
// one as .old, then renames the new one into place; a failed rename restores .old.
func replaceFile(staged, dst string, mode os.FileMode) error {
	tmp := dst + ".new"
	if err := copyFileMode(staged, tmp, mode); err != nil {
		return err
	}
	_ = os.Remove(dst + ".old")
	if _, err := os.Stat(dst); err == nil {
		if err := os.Rename(dst, dst+".old"); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Rename(dst+".old", dst)
		os.Remove(tmp)
		return err
	}
	return nil
}

func copyFileMode(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// currentExecutablePath resolves the running binary, following a symlink so the
// replace lands on the real file rather than the link.
func currentExecutablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" && !strings.HasSuffix(path, ".exe") {
		path += ".exe"
	}
	if stat, err := os.Lstat(path); err == nil && stat.Mode()&os.ModeSymlink != 0 {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
	}
	return path, nil
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func validHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) && !strings.ContainsRune("0123456789ABCDEF", r) {
			return false
		}
	}
	return true
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return s[:idx]
	}
	return s
}

func firstField(s string) string {
	return strings.Fields(s)[0]
}
