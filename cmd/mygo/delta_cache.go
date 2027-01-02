package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/internal/update"
)

const (
	deltaCacheEnv           = "MYGO_DELTA_CACHE_DIR"
	deltaCacheKeepPerTarget = 6
	deltaArchiveFileSuffix  = ".tar.gz"
)

var deltaTargetLocks sync.Map

func lockDeltaTarget(targetDir string) func() {
	v, _ := deltaTargetLocks.LoadOrStore(targetDir, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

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
	Get      archiveGetter // nil for the base's URL alone
}

// download fetches the base of the request to dst and checks it.
func (req deltaFetchRequest) download(dst string) error {
	get := req.Get
	if get == nil {
		get = (&Config{Updates: &Updates{}}).archiveGetter()
	}
	return fetchSigned(get, req.Base.URL, req.Base.Size, req.Base.Signature, req.Pub, dst)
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

func sanitizeDeltaTarget(target string) string {
	s := strings.ReplaceAll(target, string(filepath.Separator), "_")
	return strings.ReplaceAll(s, "/", "_")
}

func deltaCacheTargetDir(cacheDir, target string) string {
	return filepath.Join(cacheDir, sanitizeDeltaTarget(target))
}

func deltaCacheEntryPath(cacheDir string, key deltaCacheKey) string {
	sum := sha256.Sum256([]byte(key.URL + "\x00" + key.Version + "\x00" + key.Signature))
	return filepath.Join(deltaCacheTargetDir(cacheDir, key.Target), hex.EncodeToString(sum[:])+deltaArchiveFileSuffix)
}

func fetchSignedCached(req deltaFetchRequest) error {
	if req.CacheDir == "" {
		return req.download(req.Dst)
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
	return downloadAndCacheArchive(cachePath, req)
}

func downloadAndCacheArchive(cachePath string, req deltaFetchRequest) error {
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

	if err := req.download(tmpPath); err != nil {
		return err
	}
	if err := commitCachedArchive(cachePath, tmpPath, req); err != nil {
		return err
	}
	return materializeArchive(cachePath, req.Dst)
}

func commitCachedArchive(cachePath, tmpPath string, req deltaFetchRequest) error {
	unlock := lockDeltaTarget(filepath.Dir(cachePath))
	defer unlock()
	if verifyCachedArchive(cachePath, req.Base, req.Pub) == nil {
		now := time.Now()
		_ = os.Chtimes(cachePath, now, now)
		return nil
	}
	return os.Rename(tmpPath, cachePath)
}

func tryReuseCachedArchive(cachePath string, req deltaFetchRequest) (bool, error) {
	unlock := lockDeltaTarget(filepath.Dir(cachePath))
	defer unlock()

	if _, err := os.Stat(cachePath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if err := verifyCachedArchive(cachePath, req.Base, req.Pub); err != nil {
		warnf("Removing corrupt delta cache entry %s: %v", filepath.Base(cachePath), err)
		if rerr := os.Remove(cachePath); rerr != nil && !os.IsNotExist(rerr) {
			return false, rerr
		}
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
	unlock := lockDeltaTarget(targetDir)
	defer unlock()
	if _, err := os.Stat(cachePath); err == nil {
		now := time.Now()
		_ = os.Chtimes(cachePath, now, now)
		return nil
	}
	return os.Rename(tmpPath, cachePath)
}

func pruneDeltaCacheTarget(targetDir string, keep int) error {
	unlock := lockDeltaTarget(targetDir)
	defer unlock()

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cached := listCachedArchives(targetDir, entries)
	if len(cached) <= keep {
		return nil
	}
	for _, old := range cached[keep:] {
		if err := os.Remove(old.path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

type cachedArchiveEntry struct {
	path    string
	modTime time.Time
}

func listCachedArchives(targetDir string, entries []os.DirEntry) []cachedArchiveEntry {
	var cached []cachedArchiveEntry
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), deltaArchiveFileSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		cached = append(cached, cachedArchiveEntry{path: filepath.Join(targetDir, e.Name()), modTime: info.ModTime()})
	}
	sort.Slice(cached, func(i, j int) bool {
		if !cached[i].modTime.Equal(cached[j].modTime) {
			return cached[i].modTime.After(cached[j].modTime)
		}
		return cached[i].path > cached[j].path
	})
	return cached
}

func materializeArchive(src, dst string) error {
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Link(src, dst); err == nil {
			return nil
		}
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
