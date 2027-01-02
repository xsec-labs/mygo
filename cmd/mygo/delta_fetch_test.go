package main

import (
	"bytes"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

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
