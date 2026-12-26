package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/update"
)

func TestWriteDeltasRunsConcurrentlyWithDeterministicOrder(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MYGO_UPDATER_PRIVATE_KEY", base64.StdEncoding.EncodeToString(priv))
	t.Setenv(deltaCacheEnv, t.TempDir())

	code := make([]byte, 40_000)
	for i := range code {
		code[i] = byte((i * 17) ^ (i >> 3))
	}
	makeApp := func(dir, ver string) []string {
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "app"), append(slices.Clone(code), ver...), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("MIT"), 0o644)
		return []string{"LICENSE", "app"}
	}

	serve := t.TempDir()
	var (
		inFlight atomic.Int32
		maxSeen  atomic.Int32
		once     sync.Once
	)
	bothArrived := make(chan struct{})
	fileServer := http.FileServer(http.Dir(serve))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if filepath.Ext(r.URL.Path) == ".gz" {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= 2 {
				once.Do(func() { close(bothArrived) })
			}
			select {
			case <-bothArrived:
			case <-time.After(3 * time.Second):
				http.Error(w, "delta base fetches were not concurrent", http.StatusRequestTimeout)
				return
			}
		}
		fileServer.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	published := update.Manifest{Version: "1.2.0"}
	for _, v := range []string{"1.2.0", "1.1.0", "1.0.0"} {
		dir := filepath.Join(t.TempDir(), v)
		entries := makeApp(dir, v)
		var buf bytes.Buffer
		if err := update.WriteArchive(&buf, dir, entries); err != nil {
			t.Fatal(err)
		}
		name := "app-" + v + ".tar.gz"
		if err := os.WriteFile(filepath.Join(serve, name), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(buf.Bytes())
		sig := update.Sign(priv, sum[:])
		if v == "1.0.0" {
			_, badKey, _ := ed25519.GenerateKey(nil)
			sig = update.Sign(badKey, sum[:])
		}
		a := update.Archive{Version: v, URL: srv.URL + "/" + name, Size: int64(buf.Len()), Signature: sig}
		if v == "1.2.0" {
			published.URL, published.Size, published.Signature = a.URL, a.Size, a.Signature
		} else {
			published.Previous = append(published.Previous, a)
		}
	}
	manifestBytes, _ := json.Marshal(published)
	if err := os.WriteFile(filepath.Join(serve, update.ManifestName("linux-amd64")), manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	deltas := 3
	stage := t.TempDir()
	entries := makeApp(stage, "1.3.0")
	c := &Config{
		root:    t.TempDir(),
		Name:    "App",
		Version: "1.3.0",
		Updates: &Updates{PublicKey: base64.StdEncoding.EncodeToString(pub), URL: srv.URL, Deltas: &deltas},
	}
	written, err := writeArchive(c, stage, "linux-amd64", entries)
	if err != nil {
		t.Fatalf("writeArchive failed: %v", err)
	}
	var got update.Manifest
	raw, err := os.ReadFile(written[len(written)-1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if maxSeen.Load() < 2 {
		t.Fatalf("max concurrent delta archive fetches = %d, want >= 2", maxSeen.Load())
	}
	var froms []string
	for _, d := range got.Deltas {
		froms = append(froms, d.From)
	}
	wantFroms := []string{"1.2.0", "1.1.0"}
	if !slices.Equal(froms, wantFroms) {
		t.Fatalf("delta order = %v, want %v", froms, wantFroms)
	}
}
