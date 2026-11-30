//go:build !js

package mygo

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/update"
)

const (
	testApp    = "test-app"
	testTarget = "test-os-test-arch"
)

// setUpdateTarget sets the target the app is built for and until when it
// accepts updates signed without their version (a Unix time in seconds, ""
// for never), until the test ends.
func setUpdateTarget(t *testing.T, target, unboundUntil string) {
	t.Helper()
	oldApp, oldTarget, oldUntil := packageUpdateApp, packageUpdateTarget, packageUpdateUnboundUntil
	packageUpdateApp, packageUpdateTarget, packageUpdateUnboundUntil = testApp, target, unboundUntil
	t.Cleanup(func() {
		packageUpdateApp, packageUpdateTarget, packageUpdateUnboundUntil = oldApp, oldTarget, oldUntil
	})
}

// unboundFor returns what packageUpdateUnboundUntil is for an app that
// accepts updates signed without their version until d from now.
func unboundFor(d time.Duration) string {
	return strconv.FormatInt(time.Now().Add(d).Unix(), 10)
}

// updateServer serves a signed update whose app holds main with content,
// and with deltaFrom, a delta of it from that version of installedApp.
// requests counts the requests of each file.
func updateServer(t *testing.T, version, content, deltaFrom string) (srv *httptest.Server, key string, m update.Manifest, requests func(string) int) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	setUpdateTarget(t, testTarget, "")
	src := t.TempDir()
	app := "app"
	if runtime.GOOS == "darwin" {
		app = "Test.app"
	}
	main := filepath.Join(src, app, "main")
	if err := os.MkdirAll(filepath.Dir(main), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, app, "resource"), []byte("unchanged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, app, "code"), newCode, 0o644); err != nil {
		t.Fatal(err)
	}
	entries := []string{app}
	if runtime.GOOS != "darwin" {
		// Elsewhere the archive holds the files of the app directory.
		src, entries = filepath.Join(src, app), []string{"code", "main", "resource"}
	}
	var archive bytes.Buffer
	if err := update.WriteArchive(&archive, src, entries); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	bound, _ := update.SignBound(priv, update.KindArchive, testApp, testTarget, version, "", sum[:])
	m = update.Manifest{Version: version, Notes: "- Faster", Date: "2026-09-27T10:00:00Z", Size: int64(archive.Len()), Signature: update.Sign(priv, sum[:]), Bound: bound}
	var mu sync.Mutex
	counts := map[string]int{}
	mux := http.NewServeMux()
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	m.URL = srv.URL + "/app.tar.gz"
	mux.HandleFunc("/app.tar.gz", func(w http.ResponseWriter, r *http.Request) { w.Write(archive.Bytes()) })
	if deltaFrom != "" {
		old, _ := installedApp(t)
		var delta bytes.Buffer
		if err := update.WriteDelta(&delta, deltaFrom, version, old, filepath.Join(src, entries[0]), nil); runtime.GOOS != "darwin" {
			delta.Reset()
			err = update.WriteDelta(&delta, deltaFrom, version, old, src, entries)
		} else if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(delta.Bytes())
		bound, _ := update.SignBound(priv, update.KindDelta, testApp, testTarget, version, deltaFrom, sum[:])
		m.Deltas = []update.Delta{{From: deltaFrom, URL: srv.URL + "/app.delta", Size: int64(delta.Len()), Signature: update.Sign(priv, sum[:]), Bound: bound}}
		mux.HandleFunc("/app.delta", func(w http.ResponseWriter, r *http.Request) { w.Write(delta.Bytes()) })
	}
	mux.HandleFunc("/update.json", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(m) })
	return srv, base64.StdEncoding.EncodeToString(pub), m, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[path]
	}
}

// installedApp creates what an update replaces, holding main with "v1".
func installedApp(t *testing.T) (target, main string) {
	t.Helper()
	dir := t.TempDir()
	target = dir
	if runtime.GOOS == "darwin" {
		target = filepath.Join(dir, "My App.app")
	}
	main = filepath.Join(target, "main")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "resource"), []byte("unchanged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "code"), oldCode, 0o644); err != nil {
		t.Fatal(err)
	}
	return target, main
}

// oldCode is a file of installedApp, which newCode, of the update, changes
// a little: a delta patches it.
var oldCode, newCode = func() ([]byte, []byte) {
	r := rand.New(rand.NewPCG(1, 2))
	old := make([]byte, 64<<10)
	for i := range old {
		old[i] = byte(r.Uint32())
	}
	new := bytes.Clone(old)
	for range 20 {
		new[r.IntN(len(new))]++
	}
	return old, new
}()

func TestUpdater(t *testing.T) {
	ctx := context.Background()
	srv, key, m, _ := updateServer(t, "1.2.0", "v2", "")

	if _, err := Updater.Check(ctx); err != ErrUpdatesDisabled {
		t.Errorf("Check without updates: %v", err)
	}
	up, err := checkUpdate(ctx, srv.URL+"/update.json", key, "1.1.9")
	if err != nil || up == nil || up.Version != "1.2.0" || up.Notes != "- Faster" || up.Date.Year() != 2026 {
		t.Fatalf("checkUpdate = %+v, %v", up, err)
	}
	for _, current := range []string{"1.2.0", "1.10.0"} {
		if up, err := checkUpdate(ctx, srv.URL+"/update.json", key, current); up != nil || err != nil {
			t.Errorf("checkUpdate from %s = %+v, %v", current, up, err)
		}
	}
	if _, err := checkUpdate(ctx, "http://example.com/update.json", key, "1.0.0"); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Errorf("plain HTTP: %v", err)
	}

	target, main := installedApp(t)
	var progress [2]int64
	err = installUpdate(ctx, up.manifest, key, up.current, target, func(n, total int64) { progress = [2]int64{n, total} })
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(main); string(b) != "v2" {
		t.Errorf("after the update main = %q", b)
	}
	if progress != [2]int64{m.Size, m.Size} {
		t.Errorf("progress = %v, want %d", progress, m.Size)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".*")); runtime.GOOS == "darwin" && len(leftovers) > 0 {
		t.Errorf("left behind: %q", leftovers)
	}

	// A tampered archive, or one signed with another key, is refused and
	// changes nothing.
	target, main = installedApp(t)
	bad := up.manifest
	bad.Bound = base64.StdEncoding.EncodeToString(make([]byte, 64))
	if err := installUpdate(ctx, bad, key, up.current, target, nil); err == nil || !strings.Contains(err.Error(), "signed") {
		t.Errorf("bad signature: %v", err)
	}
	otherKey, _, _ := ed25519.GenerateKey(nil)
	if err := installUpdate(ctx, up.manifest, base64.StdEncoding.EncodeToString(otherKey), up.current, target, nil); err == nil {
		t.Error("an update signed with another key was installed")
	}
	short := up.manifest
	short.Size++
	if err := installUpdate(ctx, short, key, up.current, target, nil); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("wrong size: %v", err)
	}
	if b, _ := os.ReadFile(main); string(b) != "v1" {
		t.Errorf("a refused update changed main to %q", b)
	}
}

func TestUpdaterDelta(t *testing.T) {
	ctx := context.Background()
	srv, key, m, requests := updateServer(t, "1.2.0", "v2, a bigger version", "1.1.9")
	up, err := checkUpdate(ctx, srv.URL+"/update.json", key, "1.1.9")
	if err != nil || len(up.manifest.Deltas) != 1 {
		t.Fatalf("checkUpdate = %+v, %v", up, err)
	}
	install := func(m update.Manifest, current string, corrupt bool) (progress [][2]int64) {
		t.Helper()
		target, main := installedApp(t)
		if corrupt {
			os.WriteFile(filepath.Join(target, "code"), newCode[:1000], 0o644)
		}
		err := installUpdate(ctx, m, key, current, target, func(n, total int64) { progress = append(progress, [2]int64{n, total}) })
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(main); string(b) != "v2, a bigger version" {
			t.Errorf("after the update main = %q", b)
		}
		if b, _ := os.ReadFile(filepath.Join(target, "resource")); string(b) != "unchanged" {
			t.Errorf("after the update resource = %q", b)
		}
		if b, _ := os.ReadFile(filepath.Join(target, "code")); !bytes.Equal(b, newCode) {
			t.Error("after the update code is not the new one")
		}
		if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".*")); runtime.GOOS == "darwin" && len(leftovers) > 0 {
			t.Errorf("left behind: %q", leftovers)
		}
		return progress
	}
	delta := m.Deltas[0]

	// The delta of the running version is all it downloads.
	if delta.Size > m.Size/10 {
		t.Errorf("the delta takes %d bytes, the archive %d", delta.Size, m.Size)
	}
	if progress := install(up.manifest, up.current, false); progress[len(progress)-1] != [2]int64{delta.Size, delta.Size} {
		t.Errorf("progress = %v, want the delta's %d bytes", progress, delta.Size)
	}
	if requests("/app.delta") != 1 || requests("/app.tar.gz") != 0 {
		t.Errorf("downloaded the delta %d times and the archive %d", requests("/app.delta"), requests("/app.tar.gz"))
	}

	// An app that the delta was not made from gets the archive, and so do
	// other versions and deltas that are not signed.
	if progress := install(up.manifest, up.current, true); progress[len(progress)-1] != [2]int64{m.Size, m.Size} {
		t.Errorf("progress = %v, want the archive's %d bytes last", progress, m.Size)
	}
	if requests("/app.delta") != 2 || requests("/app.tar.gz") != 1 {
		t.Errorf("downloaded the delta %d times and the archive %d", requests("/app.delta"), requests("/app.tar.gz"))
	}
	install(up.manifest, "1.1.8", false)
	if requests("/app.delta") != 2 || requests("/app.tar.gz") != 2 {
		t.Errorf("downloaded the delta %d times and the archive %d", requests("/app.delta"), requests("/app.tar.gz"))
	}
	unsigned := up.manifest
	unsigned.Deltas = []update.Delta{delta}
	unsigned.Deltas[0].Bound = m.Bound
	install(unsigned, up.current, false)
	if requests("/app.delta") != 3 || requests("/app.tar.gz") != 3 {
		t.Errorf("downloaded the delta %d times and the archive %d", requests("/app.delta"), requests("/app.tar.gz"))
	}
}

// The signature covers the version and the target, so a manifest served by
// someone else cannot pair a release signed by the publisher with a newer
// version, another target, or another kind of file.
func TestUpdaterSignatureCoversVersion(t *testing.T) {
	ctx := context.Background()
	srv, key, _, _ := updateServer(t, "1.2.0", "v2", "1.1.9")
	up, err := checkUpdate(ctx, srv.URL+"/update.json", key, "1.1.9")
	if err != nil {
		t.Fatal(err)
	}
	refused := func(name string, m update.Manifest, current string) {
		t.Helper()
		target, main := installedApp(t)
		if err := installUpdate(ctx, m, key, current, target, nil); err == nil {
			t.Errorf("%s: installed", name)
		}
		if b, _ := os.ReadFile(main); string(b) != "v1" {
			t.Errorf("%s: a refused update changed main to %q", name, b)
		}
	}

	// The old release, validly signed, published as a newer version.
	newer := up.manifest
	newer.Version = "9.9.9"
	newer.Deltas = nil
	refused("the archive as 9.9.9", newer, "1.1.9")
	older := up.manifest
	older.Version = "1.0.1"
	older.Deltas = nil
	refused("the archive as 1.0.1", older, "1.0.0")
	// The same for a delta: its version, and the version it is made from.
	newerDelta := up.manifest
	newerDelta.Version = "9.9.9"
	refused("the delta as 9.9.9", newerDelta, "1.1.9")
	// The signature of the archive does not stand for a delta, nor the
	// other way: a delta whose signature is the archive's is refused and
	// the archive installed instead (TestUpdaterDelta), and an archive with
	// the delta's is refused.
	swapped := up.manifest
	swapped.Bound = up.manifest.Deltas[0].Bound
	swapped.Deltas = nil
	refused("the archive with the delta's signature", swapped, "1.1.9")
	// Another target.
	setUpdateTarget(t, "other-os-other-arch", "")
	refused("an archive of another target", up.manifest, "1.1.9")
	setUpdateTarget(t, testTarget, "")

	// Without a bound signature, as an older mygo build published it, the
	// update is refused, also when the signature that is left is good.
	stripped := up.manifest
	stripped.Bound = ""
	stripped.Deltas = nil
	refused("an update without a bound signature", stripped, "1.1.9")
	strippedDelta := up.manifest
	strippedDelta.Bound = "x"
	strippedDelta.Deltas = []update.Delta{up.manifest.Deltas[0]}
	strippedDelta.Deltas[0].Bound = ""
	refused("a delta without a bound signature and an archive with a bad one", strippedDelta, "1.1.9")

	// The app built for the changeover accepts it, and only it: a bound
	// signature that is there is still checked.
	setUpdateTarget(t, testTarget, unboundFor(time.Hour))
	target, main := installedApp(t)
	if err := installUpdate(ctx, stripped, key, "1.1.9", target, nil); err != nil {
		t.Errorf("an update without a bound signature, for an app that accepts it: %v", err)
	} else if b, _ := os.ReadFile(main); string(b) != "v2" {
		t.Errorf("after the update main = %q", b)
	}
	newer.Bound = up.manifest.Bound
	refused("a bound signature of another version, for an app that accepts none", newer, "1.1.9")
}

// One key can sign several apps: a release of another app is not an update.
func TestUpdaterSignatureCoversApp(t *testing.T) {
	ctx := context.Background()
	srv, key, _, _ := updateServer(t, "1.2.0", "v2", "")
	up, err := checkUpdate(ctx, srv.URL+"/update.json", key, "1.1.9")
	if err != nil {
		t.Fatal(err)
	}
	packageUpdateApp = "another-app"
	target, main := installedApp(t)
	if err := installUpdate(ctx, up.manifest, key, "1.1.9", target, nil); err == nil || !strings.Contains(err.Error(), "signed") {
		t.Errorf("an update signed for another app: %v", err)
	}
	if b, _ := os.ReadFile(main); string(b) != "v1" {
		t.Errorf("a refused update changed main to %q", b)
	}
}

// An app built to accept unbound signatures accepts them for a while only.
func TestUpdaterUnboundWindow(t *testing.T) {
	ctx := context.Background()
	srv, key, _, _ := updateServer(t, "1.2.0", "v2", "")
	up, err := checkUpdate(ctx, srv.URL+"/update.json", key, "1.1.9")
	if err != nil {
		t.Fatal(err)
	}
	stripped := up.manifest
	stripped.Bound = ""
	stripped.Deltas = nil
	for name, until := range map[string]string{
		"the window ran out": unboundFor(-time.Minute),
		"an unreadable time": "soon",
		"no window":          "",
	} {
		setUpdateTarget(t, testTarget, until)
		target, main := installedApp(t)
		if err := installUpdate(ctx, stripped, key, "1.1.9", target, nil); err == nil {
			t.Errorf("%s: an update without a bound signature was installed", name)
		}
		if b, _ := os.ReadFile(main); string(b) != "v1" {
			t.Errorf("%s: a refused update changed main to %q", name, b)
		}
	}
	setUpdateTarget(t, testTarget, unboundFor(time.Minute))
	target, _ := installedApp(t)
	if err := installUpdate(ctx, stripped, key, "1.1.9", target, nil); err != nil {
		t.Errorf("within the window: %v", err)
	}
}

// A delta's signature covers the version it starts from: with a valid delta
// and archive, a label of another starting version alone is refused by the
// signature (applyDelta, not the delta's own index or the archive that
// would follow).
func TestUpdaterDeltaSignatureCoversFrom(t *testing.T) {
	ctx := context.Background()
	srv, key, _, requests := updateServer(t, "1.2.0", "v2, a bigger version", "1.1.9")
	up, err := checkUpdate(ctx, srv.URL+"/update.json", key, "1.1.9")
	if err != nil || len(up.manifest.Deltas) != 1 {
		t.Fatalf("checkUpdate = %+v, %v", up, err)
	}
	pub, err := update.ParsePublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	d := up.manifest.Deltas[0]
	apply := func(from string) error {
		target, _ := installedApp(t)
		work := t.TempDir()
		check := signatureCheck(pub, update.KindDelta, "1.2.0", from, d.Signature, d.Bound)
		return applyDelta(ctx, d, check, "1.2.0", target, work, filepath.Join(work, "app"), nil)
	}
	if err := apply("1.1.9"); err != nil {
		t.Fatalf("the delta with its own starting version: %v", err)
	}
	if err := apply("1.1.8"); err == nil || !strings.Contains(err.Error(), "signed") {
		t.Errorf("the delta labeled as made from another version: %v", err)
	}
	if requests("/app.delta") != 2 {
		t.Errorf("downloaded the delta %d times", requests("/app.delta"))
	}

	// An app that accepts unbound signatures takes a delta without one as
	// the delta, not by falling back to the archive.
	setUpdateTarget(t, testTarget, unboundFor(time.Hour))
	unbound := up.manifest
	unbound.Bound = ""
	unbound.Deltas = []update.Delta{d}
	unbound.Deltas[0].Bound = ""
	target, main := installedApp(t)
	if err := installUpdate(ctx, unbound, key, "1.1.9", target, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(main); string(b) != "v2, a bigger version" {
		t.Errorf("after the update main = %q", b)
	}
	if requests("/app.delta") != 3 || requests("/app.tar.gz") != 0 {
		t.Errorf("downloaded the delta %d times and the archive %d", requests("/app.delta"), requests("/app.tar.gz"))
	}
}

func TestUpdaterWaitsForOpenFiles(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows keeps open files from being renamed")
	}
	ctx := context.Background()
	srv, key, _, _ := updateServer(t, "1.2.0", "v2", "")
	up, err := checkUpdate(ctx, srv.URL+"/update.json", key, "1.1.9")
	if err != nil {
		t.Fatal(err)
	}
	target, main := installedApp(t)
	// Open main as antivirus software does to scan it: Go opens files
	// without sharing their deletion, which renaming needs.
	f, err := os.Open(main)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	time.AfterFunc(500*time.Millisecond, func() { f.Close() })
	if err := installUpdate(ctx, up.manifest, key, up.current, target, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(main); string(b) != "v2" {
		t.Errorf("after the update main = %q", b)
	}
}

// TestUpdaterSetFeed chooses the feed that Check asks for the manifest.
func TestUpdaterSetFeed(t *testing.T) {
	built := packageUpdateFeed
	packageUpdateFeed = "https://github.com/me/my-app/releases/latest/download/update-linux-amd64.json"
	t.Cleanup(func() {
		packageUpdateFeed = built
		Updater.SetFeed("")
	})
	if got := Updater.Feed(); got != packageUpdateFeed {
		t.Errorf("Feed = %q", got)
	}
	preview, err := Updater.ReleaseFeed("preview")
	if err != nil || preview != "https://github.com/me/my-app/releases/download/preview/update-linux-amd64.json" {
		t.Fatalf("ReleaseFeed = %q, %v", preview, err)
	}
	if err := Updater.SetFeed(preview); err != nil || Updater.Feed() != preview {
		t.Errorf("SetFeed = %v, Feed = %q", err, Updater.Feed())
	}
	for _, bad := range []string{"http://example.com/update.json", "file:///etc/passwd", "update.json", "https://"} {
		if err := Updater.SetFeed(bad); err == nil {
			t.Errorf("SetFeed(%q) was accepted", bad)
		}
		if Updater.Feed() != preview {
			t.Errorf("SetFeed(%q) changed the feed to %q", bad, Updater.Feed())
		}
	}
	if err := Updater.SetFeed("http://127.0.0.1:8080/update.json"); err != nil {
		t.Errorf("SetFeed on the loopback interface: %v", err)
	}
	if err := Updater.SetFeed(""); err != nil || Updater.Feed() != packageUpdateFeed {
		t.Errorf("SetFeed(\"\") = %v, Feed = %q", err, Updater.Feed())
	}
}

// Check reads the manifest from the feed SetFeed set, not the built-in one.
func TestUpdaterCheckFollowsFeed(t *testing.T) {
	ctx := context.Background()
	srv, key, _, _ := updateServer(t, "1.2.0", "v2", "")
	built := packageUpdateFeed
	packageUpdateFeed = "https://github.com/me/my-app/releases/latest/download/update-linux-amd64.json"
	t.Cleanup(func() {
		packageUpdateFeed = built
		Updater.SetFeed("")
	})

	if err := Updater.SetFeed(srv.URL + "/update.json"); err != nil {
		t.Fatal(err)
	}
	up, err := Updater.check(ctx, key, "1.1.9")
	if err != nil || up == nil || up.Version != "1.2.0" {
		t.Fatalf("check through the override feed = %+v, %v", up, err)
	}
	// The newer version is not offered back as an older one: switching to a
	// feed that is behind the running version offers nothing.
	if up, err := Updater.check(ctx, key, "1.3.0"); up != nil || err != nil {
		t.Errorf("check from a newer version = %+v, %v", up, err)
	}
	// With the override gone the built-in feed is read again (it is not the
	// test server, and nothing listens there: the check fails or finds nothing,
	// but never answers with the override's version).
	if err := Updater.SetFeed(""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if up, _ := Updater.check(ctx, key, "1.1.9"); up != nil {
		t.Errorf("after SetFeed(\"\") check still offered %+v", up)
	}
}
