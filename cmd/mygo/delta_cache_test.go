package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/update"
)

func makeSignedTestArchive(t *testing.T, priv ed25519.PrivateKey, body []byte) (sig string, size int64) {
	t.Helper()
	sum := sha256.Sum256(body)
	return update.Sign(priv, sum[:]), int64(len(body))
}

func TestResolveDeltaCacheDir(t *testing.T) {
	t.Run("disabled when off", func(t *testing.T) {
		t.Setenv(deltaCacheEnv, "off")
		dir, err := resolveDeltaCacheDir()
		if err != nil {
			t.Fatalf("resolveDeltaCacheDir failed: %v", err)
		}
		if dir != "" {
			t.Fatalf("dir = %q, want empty when off", dir)
		}
	})

	t.Run("explicit path", func(t *testing.T) {
		want := filepath.Join(t.TempDir(), "custom-delta-cache")
		t.Setenv(deltaCacheEnv, want)
		got, err := resolveDeltaCacheDir()
		if err != nil {
			t.Fatalf("resolveDeltaCacheDir failed: %v", err)
		}
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestDeltaCacheHitSkipsNetwork(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("archive-bytes-"), 256)
	sig, size := makeSignedTestArchive(t, priv, payload)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)

	cacheDir := t.TempDir()
	base := update.Archive{
		Version:   "0.4.105",
		URL:       srv.URL + "/xsec-0.4.105-linux-amd64.tar.gz",
		Size:      size,
		Signature: sig,
	}

	dst1 := filepath.Join(t.TempDir(), "first.tar.gz")
	if err := fetchSignedCached(deltaFetchRequest{
		CacheDir: cacheDir,
		Target:   "linux-amd64",
		Base:     base,
		Pub:      pub,
		Dst:      dst1,
	}); err != nil {
		t.Fatalf("first fetch failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits after first fetch = %d, want 1", hits.Load())
	}

	// Close server completely so second call must succeed strictly from cache.
	srv.Close()
	dst2 := filepath.Join(t.TempDir(), "second.tar.gz")
	if err := fetchSignedCached(deltaFetchRequest{
		CacheDir: cacheDir,
		Target:   "linux-amd64",
		Base:     base,
		Pub:      pub,
		Dst:      dst2,
	}); err != nil {
		t.Fatalf("second fetch should hit cache with server closed: %v", err)
	}
	got, err := os.ReadFile(dst2)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("cached file mismatch: err=%v len=%d", err, len(got))
	}
}

func TestDeltaCacheSelfStoreHitsNextRelease(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("self-seeded-archive-"), 128)
	sig, size := makeSignedTestArchive(t, priv, payload)

	src := filepath.Join(t.TempDir(), "xsec-0.4.106-linux-amd64.tar.gz")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()
	archiveURL := "https://127.0.0.1:1/unreachable/xsec-0.4.106-linux-amd64.tar.gz"
	if err := storeDeltaCacheArchive(deltaStoreRequest{
		CacheDir:   cacheDir,
		Target:     "linux-amd64",
		Version:    "0.4.106",
		ArchiveURL: archiveURL,
		Signature:  sig,
		SrcPath:    src,
	}); err != nil {
		t.Fatalf("storeDeltaCacheArchive failed: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "reused.tar.gz")
	err = fetchSignedCached(deltaFetchRequest{
		CacheDir: cacheDir,
		Target:   "linux-amd64",
		Base: update.Archive{
			Version:   "0.4.106",
			URL:       archiveURL,
			Size:      size,
			Signature: sig,
		},
		Pub: pub,
		Dst: dst,
	})
	if err != nil {
		t.Fatalf("expected 0-network cache hit after self-store: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("reused file mismatch: err=%v len=%d", err, len(got))
	}
}

func TestDeltaCacheRejectsCorruptedEntry(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("good-signed-payload-"), 128)
	sig, size := makeSignedTestArchive(t, priv, payload)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)

	cacheDir := t.TempDir()
	base := update.Archive{
		Version:   "0.4.105",
		URL:       srv.URL + "/xsec-0.4.105-linux-amd64.tar.gz",
		Size:      size,
		Signature: sig,
	}

	// Write a corrupted file directly into the cache path.
	cachedPath := deltaCacheEntryPath(cacheDir, deltaCacheKey{
		Target:    "linux-amd64",
		URL:       base.URL,
		Version:   base.Version,
		Signature: base.Signature,
	})
	if err := os.MkdirAll(filepath.Dir(cachedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), payload...)
	corrupt[10] ^= 0xff
	if err := os.WriteFile(cachedPath, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "repaired.tar.gz")
	if err := fetchSignedCached(deltaFetchRequest{
		CacheDir: cacheDir,
		Target:   "linux-amd64",
		Base:     base,
		Pub:      pub,
		Dst:      dst,
	}); err != nil {
		t.Fatalf("fetchSignedCached should repair corrupt cache via network: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1 after rejecting corrupt cache", hits.Load())
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, payload) {
		t.Fatal("downloaded file did not match good payload")
	}

	// Now corrupt cache again AND close server: must fail explicitly, never accept corrupt bytes.
	srv.Close()
	if err := os.WriteFile(cachedPath, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fetchSignedCached(deltaFetchRequest{
		CacheDir: cacheDir,
		Target:   "linux-amd64",
		Base:     base,
		Pub:      pub,
		Dst:      filepath.Join(t.TempDir(), "must-fail.tar.gz"),
	}); err == nil {
		t.Fatal("expected error when cache is corrupted and network is unavailable")
	}
	if _, err := os.Stat(cachedPath); !os.IsNotExist(err) {
		t.Fatalf("corrupted cache entry should have been removed, stat err=%v", err)
	}
}

func TestDeltaCachePrunesOldEntries(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	baseTime := time.Now().Add(-10 * time.Minute)
	var paths []string

	for i := range 8 {
		body := []byte(fmt.Sprintf("payload-%d", i))
		sig, _ := makeSignedTestArchive(t, priv, body)
		src := filepath.Join(t.TempDir(), fmt.Sprintf("v-%d.tar.gz", i))
		if err := os.WriteFile(src, body, 0o644); err != nil {
			t.Fatal(err)
		}
		ver := fmt.Sprintf("0.4.%d", 100+i)
		u := fmt.Sprintf("https://example.invalid/v%s.tar.gz", ver)
		if err := storeDeltaCacheArchive(deltaStoreRequest{
			CacheDir:   cacheDir,
			Target:     "linux-amd64",
			Version:    ver,
			ArchiveURL: u,
			Signature:  sig,
			SrcPath:    src,
		}); err != nil {
			t.Fatalf("store %d failed: %v", i, err)
		}
		p := deltaCacheEntryPath(cacheDir, deltaCacheKey{
			Target:    "linux-amd64",
			URL:       u,
			Version:   ver,
			Signature: sig,
		})
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	if err := pruneDeltaCacheTarget(filepath.Join(cacheDir, "linux-amd64"), deltaCacheKeepPerTarget); err != nil {
		t.Fatalf("prune failed: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(cacheDir, "linux-amd64"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != deltaCacheKeepPerTarget {
		t.Fatalf("cached entries = %d, want %d", len(entries), deltaCacheKeepPerTarget)
	}
	for i := range 2 {
		if _, err := os.Stat(paths[i]); !os.IsNotExist(err) {
			t.Errorf("oldest entry %d should have been pruned", i)
		}
	}
	for i := 2; i < 8; i++ {
		if _, err := os.Stat(paths[i]); err != nil {
			t.Errorf("recent entry %d should remain: %v", i, err)
		}
	}
}
