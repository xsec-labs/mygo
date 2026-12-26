package main

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/egoist/mygo/internal/update"
)

const (
	deltaDownloadStallTimeout = 45 * time.Second
	deltaHeaderTimeout        = 30 * time.Second
	deltaTLSHandshakeTimeout  = 30 * time.Second
)

var deltaHTTPClient = newDeltaHTTPClient()

func newDeltaHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyFromEnvironment
	tr.TLSHandshakeTimeout = deltaTLSHandshakeTimeout
	tr.ResponseHeaderTimeout = deltaHeaderTimeout
	return &http.Client{Transport: tr}
}

func fetchSignedWithStallGuard(base update.Archive, pub ed25519.PublicKey, dst string) error {
	return fetchSignedWithStallTimeout(base, pub, dst, deltaDownloadStallTimeout)
}

func fetchSignedWithStallTimeout(base update.Archive, pub ed25519.PublicKey, dst string, stallTimeout time.Duration) error {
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
	reader := newStallWatchReader(io.LimitReader(resp.Body, base.Size+1), cancel, stallTimeout)
	defer reader.close()

	n, err := io.Copy(io.MultiWriter(f, sum), reader)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
		if reader.wasStalled() {
			return fmt.Errorf("downloading %s: stalled with no data for %v", base.URL, stallTimeout)
		}
		return fmt.Errorf("downloading %s: %w", base.URL, err)
	}
	if n != base.Size {
		_ = os.Remove(dst)
		return fmt.Errorf("%s has %d bytes, not %d", base.URL, n, base.Size)
	}
	if update.Verify(pub, sum.Sum(nil), base.Signature) != nil {
		_ = os.Remove(dst)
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
	resp, err := deltaHTTPClient.Do(req)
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
	mu      sync.Mutex
	timer   *time.Timer
	active  bool
	stalled bool
}

func newStallWatchReader(r io.Reader, cancel context.CancelFunc, timeout time.Duration) *stallWatchReader {
	s := &stallWatchReader{r: r, cancel: cancel, timeout: timeout}
	s.timer = time.AfterFunc(timeout, s.onTimeout)
	s.timer.Stop()
	return s
}

func (s *stallWatchReader) onTimeout() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return
	}
	s.stalled = true
	s.cancel()
}

func (s *stallWatchReader) Read(p []byte) (int, error) {
	s.mu.Lock()
	s.active = true
	s.timer.Reset(s.timeout)
	s.mu.Unlock()

	n, err := s.r.Read(p)

	s.mu.Lock()
	s.active = false
	s.timer.Stop()
	s.mu.Unlock()
	return n, err
}

func (s *stallWatchReader) wasStalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stalled
}

func (s *stallWatchReader) close() {
	s.mu.Lock()
	s.active = false
	s.timer.Stop()
	s.mu.Unlock()
}
