package main

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/internal/update"
)

const (
	deltaCacheEnv              = "MYGO_DELTA_CACHE_DIR"
	deltaCacheKeepPerTarget    = 6
	deltaDownloadStallTimeout  = 45 * time.Second
	deltaHeaderTimeout         = 30 * time.Second
	deltaTLSHandshakeTimeout   = 30 * time.Second
	deltaArchiveFileSuffix     = ".tar.gz"
)

type deltaCacheKey struct {
	Target    string
	URL       string
	Version   string
	Signature string
}

type deltaFetchRequest struct {
	CacheDir string
	Target   string
	Base     update.Archive
	Pub      ed25519.PublicKey
	Dst      string
}

type deltaStoreRequest struct {
	CacheDir   string
	Target     string
	Version    string
	ArchiveURL string
	Signature  string
	SrcPath    string
}

func resolveDeltaCacheDir() (string, error) {
	raw := strings.TrimSpace(os.Getenv(deltaCacheEnv))
	if strings.EqualFold(raw, "off") {
		return "", nil
	}
	if raw != "" {
		return filepath.Clean(raw), nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("resolving delta cache directory: %w", err)
	}
	return filepath.Join(base, "mygo", "delta-archives"), nil
}

func deltaCacheEntryPath(cacheDir string, key deltaCacheKey) string {
	sum := sha256.Sum256([]byte(key.URL + "\x00" + key.Version + "\x00" + key.Signature))
	safeTarget := strings.ReplaceAll(key.Target, string(filepath.Separator), "_")
	safeTarget = strings.ReplaceAll(safeTarget, "/", "_")
	return filepath.Join(cacheDir, safeTarget, hex.EncodeToString(sum[:])+deltaArchiveFileSuffix)
}

func fetchSignedCached(req deltaFetchRequest) error {
	if req.CacheDir == "" {
		return fetchSignedWithStallGuard(req.Base, req.Pub, req.Dst)
	}
	key := deltaCacheKey{
		Target:    req.Target,
		URL:       req.Base.URL,
		Version:   req.Base.Version,
		Signature: req.Base.Signature,
	}
	cachePath := deltaCacheEntryPath(req.CacheDir, key)
	if ok, err := tryReuseCachedArchive(cachePath, req); err != nil {
		return err
	} else if ok {
		logf("Delta cache hit for %s %s", req.Target, req.Base.Version)
		return nil
	}

	targetDir := filepath.Dir(cachePath)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(targetDir, ".dl-*"+deltaArchiveFileSuffix)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	if err := fetchSignedWithStallGuard(req.Base, req.Pub, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		return err
	}
	_ = pruneDeltaCacheTarget(targetDir, deltaCacheKeepPerTarget)
	return materializeArchive(cachePath, req.Dst)
}

func tryReuseCachedArchive(cachePath string, req deltaFetchRequest) (bool, error) {
	if _, err := os.Stat(cachePath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if err := verifyCachedArchive(cachePath, req.Base, req.Pub); err != nil {
		warnf("Removing corrupt delta cache entry %s: %v", filepath.Base(cachePath), err)
		_ = os.Remove(cachePath)
		return false, nil
	}
	now := time.Now()
	_ = os.Chtimes(cachePath, now, now)
	if err := materializeArchive(cachePath, req.Dst); err != nil {
		return false, err
	}
	return true, nil
}

func verifyCachedArchive(path string, base update.Archive, pub ed25519.PublicKey) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, base.Size+1))
	if err != nil {
		return err
	}
	if n != base.Size {
		return fmt.Errorf("cached archive has %d bytes, want %d", n, base.Size)
	}
	if err := update.Verify(pub, sum.Sum(nil), base.Signature); err != nil {
		return fmt.Errorf("cached archive signature invalid: %w", err)
	}
	return nil
}

func storeDeltaCacheArchive(req deltaStoreRequest) error {
	if req.CacheDir == "" {
		return nil
	}
	key := deltaCacheKey{
		Target:    req.Target,
		URL:       req.ArchiveURL,
		Version:   req.Version,
		Signature: req.Signature,
	}
	cachePath := deltaCacheEntryPath(req.CacheDir, key)
	targetDir := filepath.Dir(cachePath)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(targetDir, ".seed-*"+deltaArchiveFileSuffix)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	if err := copyFileContents(req.SrcPath, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		return err
	}
	return pruneDeltaCacheTarget(targetDir, deltaCacheKeepPerTarget)
}

func pruneDeltaCacheTarget(targetDir string, keep int) error {
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	type item struct {
		path    string
		modTime time.Time
	}
	var cached []item
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), deltaArchiveFileSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		cached = append(cached, item{path: filepath.Join(targetDir, e.Name()), modTime: info.ModTime()})
	}
	if len(cached) <= keep {
		return nil
	}
	sort.Slice(cached, func(i, j int) bool {
		if !cached[i].modTime.Equal(cached[j].modTime) {
			return cached[i].modTime.After(cached[j].modTime)
		}
		return cached[i].path > cached[j].path
	})
	for _, old := range cached[keep:] {
		_ = os.Remove(old.path)
	}
	return nil
}

func materializeArchive(src, dst string) error {
	_ = os.Remove(dst)
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFileContents(src, dst)
}

func copyFileContents(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func fetchSignedWithStallGuard(base update.Archive, pub ed25519.PublicKey, dst string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resp, err := updateGetStream(ctx, base.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	sum := sha256.New()
	reader := &stallWatchReader{r: io.LimitReader(resp.Body, base.Size+1), cancel: cancel, timeout: deltaDownloadStallTimeout}
	n, err := io.Copy(io.MultiWriter(f, sum), reader)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case reader.stalled.Load():
		return fmt.Errorf("downloading %s: stalled with no data for %v", base.URL, deltaDownloadStallTimeout)
	case err != nil:
		return fmt.Errorf("downloading %s: %w", base.URL, err)
	case n != base.Size:
		return fmt.Errorf("%s has %d bytes, not %d", base.URL, n, base.Size)
	case update.Verify(pub, sum.Sum(nil), base.Signature) != nil:
		return fmt.Errorf("%s is not signed with the key of updates.publicKey", base.URL)
	}
	return nil
}

func updateGetStream(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mygo/"+version)
	if token := cmp.Or(os.Getenv("GH_TOKEN"), os.Getenv("GITHUB_TOKEN")); token != "" && req.URL.Host == "api.github.com" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			TLSHandshakeTimeout:   deltaTLSHandshakeTimeout,
			ResponseHeaderTimeout: deltaHeaderTimeout,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, errNotPublished
		}
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return resp, nil
}

type stallWatchReader struct {
	r       io.Reader
	cancel  context.CancelFunc
	timeout time.Duration
	stalled atomic.Bool
}

func (s *stallWatchReader) Read(p []byte) (int, error) {
	timer := time.AfterFunc(s.timeout, func() {
		s.stalled.Store(true)
		s.cancel()
	})
	n, err := s.r.Read(p)
	timer.Stop()
	return n, err
}
