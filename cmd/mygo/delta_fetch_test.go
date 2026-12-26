package main

import (
	"bytes"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/update"
)

func TestDeltaCacheConcurrentSameKeySafe(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("concurrent-cache-body-"), 256)
	sig, size := makeSignedTestArchive(t, priv, payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)

	cacheDir := t.TempDir()
	base := update.Archive{
		Version:   "0.4.106",
		URL:       srv.URL + "/xsec-0.4.106-linux-amd64.tar.gz",
		Size:      size,
		Signature: sig,
	}

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			dst := filepath.Join(t.TempDir(), "out.tar.gz")
			errs[idx] = fetchSignedCached(deltaFetchRequest{
				CacheDir: cacheDir,
				Target:   "linux-amd64",
				Base:     base,
				Pub:      pub,
				Dst:      dst,
			})
		}(i)
	}
	wg.Wait()
	for i, ferr := range errs {
		if ferr != nil {
			t.Fatalf("worker %d failed: %v", i, ferr)
		}
	}
}

func TestFetchSignedStallGuardAndTransport(t *testing.T) {
	tr, ok := newDeltaHTTPClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport type %T", newDeltaHTTPClient().Transport)
	}
	if tr.DialContext == nil || !tr.ForceAttemptHTTP2 {
		t.Fatalf("transport must preserve DialContext and ForceAttemptHTTP2: dial=%v h2=%v", tr.DialContext != nil, tr.ForceAttemptHTTP2)
	}

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("stalled-body-"), 128)
	sig, size := makeSignedTestArchive(t, priv, payload)

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload[:16])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	base := update.Archive{Version: "0.4.106", URL: srv.URL + "/hang.tar.gz", Size: size, Signature: sig}
	dst := filepath.Join(t.TempDir(), "hang.tar.gz")
	err = fetchSignedWithStallTimeout(base, pub, dst, 120*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("expected stall error, got %v", err)
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		t.Fatal("partial stalled download should not remain on disk")
	}
}
