package main

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/internal/update"
)

// Signed updates (mygo.Updater): `mygo keygen` creates the key pair,
// `mygo build` signs an archive of each platform's app with the private key
// and writes update-<target>.json, which apps built with the public key
// check.

// Updates configures signed updates.
type Updates struct {
	// PublicKey is the contents of mygo-update.pub (mygo keygen). Installed
	// apps only accept updates signed with its private key.
	PublicKey string `json:"publicKey"`
	// GitHub is the public repository ("owner/name") whose releases hold
	// the updates: tagged TagPrefix+version, the latest release serving
	// the manifests. With a TagPrefix other than "v", the repository may
	// hold other releases, such as a CLI's, and the newest release tagged
	// TagPrefix serves them, found through the GitHub API.
	GitHub    string `json:"github"`
	TagPrefix string `json:"tagPrefix"`
	// URL is where the update files are served from instead, e.g.
	// "https://downloads.example.com/my-app".
	URL string `json:"url"`
	// S3 is the bucket that serves URL, which `mygo build -upload` uploads
	// to.
	S3 *S3 `json:"s3"`
	// PrivateKey is the path of mygo-update.key. MYGO_UPDATER_PRIVATE_KEY,
	// holding the key itself, takes precedence.
	PrivateKey string `json:"privateKey"`
	// Changelog is a Markdown file whose "## <version>" section becomes the
	// release notes (default CHANGELOG.md when it exists).
	Changelog string `json:"changelog"`
	// Deltas is how many earlier versions get a delta update: a smaller
	// download holding only what changed (default 3, 0 for none).
	Deltas *int `json:"deltas"`
	// PreviewTag is the tag of a release in GitHub that keeps the manifests
	// of a second channel of the app, one that gets versions before the
	// latest release does (Updater.ReleaseFeed). Delta updates are then
	// also made from the version it publishes and the versions it lists as
	// previous, which the users of that channel run, besides those of the
	// latest release.
	PreviewTag string `json:"previewTag"`
	// UnboundSignatures makes the app accept updates whose signature covers
	// no version, as `mygo build` made before it signed versions, for 90
	// days after it was built: anyone who serves the manifest can publish an
	// old release as a newer version to it. Only for the releases of the
	// changeover; default false.
	UnboundSignatures bool `json:"unboundSignatures"`
}

// unboundWindow is how long an app built with updates.unboundSignatures
// accepts updates whose signature covers no version.
const unboundWindow = 90 * 24 * time.Hour

// updateApp returns the name that the signatures of an update cover as the
// app's, so that one key can sign several apps.
func (c *Config) updateApp() string { return slugify(c.executableName()) }

// deltas returns how many earlier versions get a delta update.
func (u *Updates) deltas() int {
	if u.Deltas == nil {
		return 3
	}
	return *u.Deltas
}

// tagged reports whether the manifests are those of the newest release
// tagged TagPrefix on GitHub rather than of the latest release.
func (u *Updates) tagged() bool {
	return u.GitHub != "" && u.TagPrefix != "v"
}

func (u *Updates) validate() error {
	if u.PublicKey == "" {
		return errors.New("updates needs the publicKey of mygo keygen")
	}
	if _, err := update.ParsePublicKey(u.PublicKey); err != nil {
		return fmt.Errorf("updates.publicKey: %w", err)
	}
	switch {
	case (u.GitHub == "") == (u.URL == ""):
		return errors.New("updates needs either github (owner/name) or url")
	case u.GitHub != "" && strings.Count(u.GitHub, "/") != 1:
		return fmt.Errorf("updates.github %q is not owner/name", u.GitHub)
	case u.URL != "":
		p, err := url.Parse(u.URL)
		if err != nil || p.Scheme != "https" || p.Host == "" {
			return fmt.Errorf("updates.url %q is not an https URL", u.URL)
		}
	}
	if u.S3 != nil {
		if u.URL == "" {
			return errors.New("updates.s3 needs url, the HTTPS URL that serves the files of the bucket, in place of github")
		}
		if err := u.S3.validate(); err != nil {
			return err
		}
	}
	if u.Deltas != nil && *u.Deltas < 0 {
		return fmt.Errorf("updates.deltas is %d, not a number of versions", *u.Deltas)
	}
	if u.TagPrefix == "" {
		u.TagPrefix = "v"
	}
	switch {
	case u.PreviewTag == "":
	case u.GitHub == "":
		return errors.New("updates.previewTag needs github: it is the tag of a release there")
	case strings.ContainsAny(u.PreviewTag, "/?# "):
		return fmt.Errorf("updates.previewTag %q is not a release tag", u.PreviewTag)
	case strings.HasPrefix(u.PreviewTag, u.TagPrefix):
		return fmt.Errorf("updates.previewTag %q starts with the tagPrefix %q of the releases of versions", u.PreviewTag, u.TagPrefix)
	}
	return nil
}

// updateFeed returns the URL of the manifest of target.
func (c *Config) updateFeed(target string) string {
	return c.updateFile(update.ManifestName(target), true)
}

// updateFile returns the URL of a published update file; manifests come
// from the latest release on GitHub, or with a tag prefix from the newest
// release tagged with it (a feed that update.ResolveFeed resolves),
// archives from the release of this version.
func (c *Config) updateFile(name string, latest bool) string {
	u := c.Updates
	if u.GitHub == "" {
		return strings.TrimSuffix(u.URL, "/") + "/" + url.PathEscape(name)
	}
	if latest && u.tagged() {
		return update.TaggedFeed(u.GitHub, u.TagPrefix, name)
	}
	if latest {
		return "https://github.com/" + u.GitHub + "/releases/latest/download/" + url.PathEscape(name)
	}
	return "https://github.com/" + u.GitHub + "/releases/download/" + url.PathEscape(u.TagPrefix+c.Version) + "/" + url.PathEscape(name)
}

// previewFeed returns the URL of the manifest of target in the release tagged
// previewTag, or "" without one.
func (c *Config) previewFeed(target string) string {
	u := c.Updates
	if u.PreviewTag == "" {
		return ""
	}
	return "https://github.com/" + u.GitHub + "/releases/download/" + url.PathEscape(u.PreviewTag) + "/" + url.PathEscape(update.ManifestName(target))
}

// updateFlags are the -ldflags that point the build for target at its
// manifest.
func updateFlags(c *Config, target string) string {
	if c.Updates == nil {
		return ""
	}
	flags := " -X " + ldflagsQuote("github.com/egoist/mygo.packageUpdateFeed="+c.updateFeed(target)) +
		" -X github.com/egoist/mygo.packageUpdateKey=" + c.Updates.PublicKey +
		" -X " + ldflagsQuote("github.com/egoist/mygo.packageUpdateApp="+c.updateApp()) +
		" -X " + ldflagsQuote("github.com/egoist/mygo.packageUpdateTarget="+target)
	if c.Updates.UnboundSignatures {
		until := time.Now().Add(unboundWindow)
		warnf("updates.unboundSignatures: this build accepts updates whose signature covers no version until %s; whoever serves the manifest can publish an old release as a newer version to it until then. Release a build without it as soon as the apps have updated", until.Format(time.DateOnly))
		flags += " -X github.com/egoist/mygo.packageUpdateUnboundUntil=" + strconv.FormatInt(until.Unix(), 10)
	}
	return flags
}

// signingKey returns the private key that signs updates, or nil when none
// is available.
func (c *Config) signingKey() (ed25519.PrivateKey, error) {
	text := os.Getenv("MYGO_UPDATER_PRIVATE_KEY")
	if text == "" && c.Updates.PrivateKey != "" {
		path := c.Updates.PrivateKey
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			home, _ := os.UserHomeDir()
			path = filepath.Join(home, rest)
		}
		b, err := os.ReadFile(c.path(path))
		if err != nil {
			return nil, err
		}
		text = string(b)
	}
	if text == "" {
		return nil, nil
	}
	key, err := update.ParsePrivateKey(text)
	if err != nil {
		return nil, err
	}
	if base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)) != strings.TrimSpace(c.Updates.PublicKey) {
		return nil, fmt.Errorf("the update signing key does not match updates.publicKey in %s", c.configName())
	}
	return key, nil
}

// releaseNotes returns the changelog section of this version.
func (c *Config) releaseNotes() (string, error) {
	name := c.Updates.Changelog
	if name == "" {
		name = "CHANGELOG.md"
		if !fileExists(c.path(name)) {
			return "", nil
		}
	}
	data, err := os.ReadFile(c.path(name))
	if err != nil {
		return "", err
	}
	notes := update.ReleaseNotes(string(data), c.Version)
	if notes == "" {
		return "", fmt.Errorf("%s has no notes for %s: add a \"## %s\" section", name, c.Version, c.Version)
	}
	return notes, nil
}

// writeArchive archives the entries of stage, the app of target: updates
// install the archive, and Linux users extract it (install.sh). With
// updates and their signing key, it signs the archive, makes delta updates
// from earlier versions and writes the manifest. It returns the files
// written, none but on Linux without the key.
func writeArchive(c *Config, stage, target string, entries []string) ([]string, error) {
	var key ed25519.PrivateKey
	if c.Updates != nil {
		var err error
		if key, err = c.signingKey(); err != nil {
			return nil, fmt.Errorf("updates: %w", err)
		}
		if key == nil {
			warnf("Not signing an update: set MYGO_UPDATER_PRIVATE_KEY or updates.privateKey")
		}
	}
	if key == nil && !strings.HasPrefix(target, "linux-") {
		return nil, nil
	}
	var notes string
	if key != nil {
		var err error
		if notes, err = c.releaseNotes(); err != nil {
			return nil, err
		}
	}
	name := slugify(c.executableName()) + "-" + c.Version + "-" + target + ".tar.gz"
	archive := filepath.Join(stage, name)
	size, digest, err := writeSigned(archive, key, func(w io.Writer) error {
		return update.WriteArchive(w, stage, entries)
	})
	if err != nil {
		return nil, err
	}
	if key == nil {
		return []string{archive}, nil
	}
	sig, bound, err := signFile(key, update.KindArchive, c.updateApp(), target, c.Version, "", digest)
	if err != nil {
		return nil, err
	}
	m := update.Manifest{
		Version:   c.Version,
		Notes:     notes,
		Date:      time.Now().UTC().Format(time.RFC3339),
		URL:       c.updateFile(name, false),
		Size:      size,
		Signature: sig,
		Bound:     bound,
	}
	cacheDir, err := resolveDeltaCacheDir()
	if err != nil {
		return nil, err
	}
	if err := storeDeltaCacheArchive(deltaStoreRequest{
		CacheDir:   cacheDir,
		Target:     target,
		Version:    c.Version,
		ArchiveURL: m.URL,
		Signature:  sig,
		SrcPath:    archive,
	}); err != nil {
		return nil, err
	}
	files := []string{archive}
	if n := c.Updates.deltas(); n > 0 {
		deltas, err := writeDeltas(deltaRunSpec{
			cfg: c, key: key, stage: stage, target: target,
			entries: entries, manifest: &m, count: n, cacheDir: cacheDir,
		})
		if err != nil {
			return nil, err
		}
		files = append(files, deltas...)
	}
	if cacheDir != "" {
		if err := pruneDeltaCacheTarget(deltaCacheTargetDir(cacheDir, target), deltaCacheKeepPerTarget); err != nil {
			return nil, err
		}
	}
	data, _ := json.MarshalIndent(m, "", "  ")
	manifest := filepath.Join(stage, update.ManifestName(target))
	if err := os.WriteFile(manifest, append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	return append(files, manifest), nil
}

// writeSigned writes a file with write and returns its size and its SHA-256
// digest, which signFile signs; no digest without a key.
func writeSigned(path string, key ed25519.PrivateKey, write func(io.Writer) error) (int64, []byte, error) {
	f, err := os.Create(path)
	if err != nil {
		return 0, nil, err
	}
	sum := sha256.New()
	err = write(io.MultiWriter(f, sum))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, nil, err
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return 0, nil, err
	case key == nil:
		return info.Size(), nil, nil
	}
	return info.Size(), sum.Sum(nil), nil
}

// signFile signs the digest of a file of an update of kind that makes
// version for app and target (from the version from, for a delta) two ways:
// with the signature of apps from before versions were signed, and the bound
// signature that covers kind, app, target, version and from.
func signFile(key ed25519.PrivateKey, kind, app, target, version, from string, digest []byte) (legacy, bound string, err error) {
	bound, err = update.SignBound(key, kind, app, target, version, from, digest)
	return update.Sign(key, digest), bound, err
}

const maxDeltaWorkers = 3

type deltaRunSpec struct {
	cfg      *Config
	key      ed25519.PrivateKey
	stage    string
	target   string
	entries  []string
	manifest *update.Manifest
	count    int
	cacheDir string
}

type deltaBuildOutcome struct {
	name  string
	path  string
	delta update.Delta
	err   error
}

// writeDeltas makes delta updates to the app of target in stage from the
// n versions before it, as Sparkle does: the version of the published
// manifest of target and those it lists as previous, whose archives it
// downloads. It adds them to m, with the archives the next version makes
// deltas from, and returns the files written. Deltas only save downloads,
// so a version without one is skipped with a message.
func writeDeltas(spec deltaRunSpec) ([]string, error) {
	published := fetchPublishedManifests(spec.cfg, spec.target)
	bases := deltaBases(published, spec.cfg.Version)
	if len(bases) == 0 {
		logf("No delta updates for %s: no version before %s is published", spec.target, spec.cfg.Version)
		return nil, nil
	}
	bases = bases[:min(len(bases), spec.count)]
	spec.manifest.Previous = bases[:min(len(bases), spec.count-1)]

	work, err := os.MkdirTemp("", "mygo-delta-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	outcomes := runDeltaWorkers(spec, bases, work)
	return collectDeltaOutcomes(spec, bases, outcomes), nil
}

func fetchPublishedManifests(c *Config, target string) []*update.Manifest {
	feeds := []string{c.updateFeed(target)}
	if f := c.previewFeed(target); f != "" {
		feeds = append(feeds, f)
	}
	var published []*update.Manifest
	for _, feed := range feeds {
		pm, err := fetchManifest(feed)
		switch {
		case errors.Is(err, errNotPublished):
			logf("No delta updates from %s for %s: no version is published there yet", feed, target)
		case err != nil:
			warnf("No delta updates from %s for %s: %v", feed, target, err)
		default:
			published = append(published, pm)
		}
	}
	return published
}

func runDeltaWorkers(spec deltaRunSpec, bases []update.Archive, work string) []deltaBuildOutcome {
	newDir, newEntries := spec.stage, spec.entries
	if strings.HasPrefix(spec.target, "darwin-") {
		newDir, newEntries = filepath.Join(spec.stage, spec.entries[0]), nil
	}
	outcomes := make([]deltaBuildOutcome, len(bases))
	sem := make(chan struct{}, min(len(bases), maxDeltaWorkers))
	var wg sync.WaitGroup
	for i, base := range bases {
		wg.Add(1)
		go func(idx int, b update.Archive) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			name := slugify(spec.cfg.executableName()) + "-" + b.Version + "-to-" + spec.cfg.Version + "-" + spec.target + ".delta"
			outPath := filepath.Join(spec.stage, name)
			d, derr := writeDelta(deltaJobSpec{
				key: spec.key, base: b, work: filepath.Join(work, strconv.Itoa(idx)),
				path: outPath, app: spec.cfg.updateApp(), target: spec.target,
				version: spec.cfg.Version, newDir: newDir, newEntries: newEntries, cacheDir: spec.cacheDir,
			})
			outcomes[idx] = deltaBuildOutcome{name: name, path: outPath, delta: d, err: derr}
		}(i, base)
	}
	wg.Wait()
	return outcomes
}

func collectDeltaOutcomes(spec deltaRunSpec, bases []update.Archive, outcomes []deltaBuildOutcome) []string {
	var files []string
	for i, base := range bases {
		res := outcomes[i]
		switch {
		case res.err != nil:
			warnf("No delta update from %s for %s: %v", base.Version, spec.target, res.err)
			continue
		case res.delta.Size >= spec.manifest.Size:
			os.Remove(res.path)
			logf("No delta update from %s for %s: it is not smaller than the archive", base.Version, spec.target)
			continue
		}
		res.delta.URL = spec.cfg.updateFile(res.name, false)
		spec.manifest.Deltas = append(spec.manifest.Deltas, res.delta)
		files = append(files, res.path)
		logf("Made the delta update from %s for %s: %s, instead of %s", base.Version, spec.target, formatSize(res.delta.Size), formatSize(spec.manifest.Size))
	}
	return files
}

// deltaBases returns the versions before version that delta updates are made
// from, the ones that users run: first the version each published manifest
// offers, in the order of the manifests, which puts those of the latest
// release, whose users are the most, before those of a preview channel, then
// the versions they list as previous, newest first. A version listed twice
// is returned once.
func deltaBases(published []*update.Manifest, version string) []update.Archive {
	var bases []update.Archive
	add := func(a update.Archive) bool {
		return update.Compare(a.Version, version) < 0 && !slices.ContainsFunc(bases, func(b update.Archive) bool { return b.Version == a.Version })
	}
	for _, m := range published {
		if a := (update.Archive{Version: m.Version, URL: m.URL, Size: m.Size, Signature: m.Signature}); add(a) {
			bases = append(bases, a)
		}
	}
	var previous []update.Archive
	for _, m := range published {
		for _, a := range m.Previous {
			if add(a) && !slices.ContainsFunc(previous, func(b update.Archive) bool { return b.Version == a.Version }) {
				previous = append(previous, a)
			}
		}
	}
	slices.SortStableFunc(previous, func(a, b update.Archive) int { return update.Compare(b.Version, a.Version) })
	return append(bases, previous...)
}

type deltaJobSpec struct {
	key        ed25519.PrivateKey
	base       update.Archive
	work       string
	path       string
	app        string
	target     string
	version    string
	newDir     string
	newEntries []string
	cacheDir   string
}

// writeDelta downloads the archive of base into work, checks that it is
// signed with key, and writes the delta from it to the app of version in
// newDir for app and target to path.
func writeDelta(job deltaJobSpec) (update.Delta, error) {
	if err := os.MkdirAll(job.work, 0o755); err != nil {
		return update.Delta{}, err
	}
	archive := filepath.Join(job.work, "archive.tar.gz")
	if err := fetchSignedCached(deltaFetchRequest{
		CacheDir: job.cacheDir,
		Target:   job.target,
		Base:     job.base,
		Pub:      job.key.Public().(ed25519.PublicKey),
		Dst:      archive,
	}); err != nil {
		return update.Delta{}, err
	}
	f, err := os.Open(archive)
	if err != nil {
		return update.Delta{}, err
	}
	oldDir := filepath.Join(job.work, "app")
	err = update.ExtractArchive(f, oldDir)
	f.Close()
	if err != nil {
		return update.Delta{}, err
	}
	if job.newEntries == nil { // a bundle
		all, _ := os.ReadDir(oldDir)
		if len(all) != 1 || !strings.HasSuffix(all[0].Name(), ".app") {
			return update.Delta{}, errors.New("its archive holds no app bundle")
		}
		oldDir = filepath.Join(oldDir, all[0].Name())
	}
	size, digest, err := writeSigned(job.path, job.key, func(w io.Writer) error {
		return update.WriteDelta(w, job.base.Version, job.version, oldDir, job.newDir, job.newEntries)
	})
	if err != nil {
		os.Remove(job.path)
		return update.Delta{}, err
	}
	sig, bound, err := signFile(job.key, update.KindDelta, job.app, job.target, job.version, job.base.Version, digest)
	if err != nil {
		os.Remove(job.path)
		return update.Delta{}, err
	}
	return update.Delta{From: job.base.Version, Size: size, Signature: sig, Bound: bound}, nil
}

var errNotPublished = errors.New("not published")

// fetchManifest downloads a published manifest, from its feed.
func fetchManifest(feed string) (*update.Manifest, error) {
	u, err := update.ResolveFeed(context.Background(), feed, func(_ context.Context, u string) (io.ReadCloser, error) {
		resp, err := updateGet(u, 30*time.Second)
		if err != nil {
			return nil, err
		}
		return resp.Body, nil
	})
	if errors.Is(err, update.ErrNotPublished) {
		return nil, errNotPublished
	}
	if err != nil {
		return nil, err
	}
	resp, err := updateGet(u, 30*time.Second)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var m update.Manifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, update.MaxManifestSize)).Decode(&m); err != nil {
		return nil, fmt.Errorf("reading %s: %w", u, err)
	}
	return &m, nil
}

// updateGet requests a published file of an update, which takes at most
// timeout.
func updateGet(u string, timeout time.Duration) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mygo/"+version)
	// A token, as CI has one, lifts the GitHub API's limit on requests.
	if token := cmp.Or(os.Getenv("GH_TOKEN"), os.Getenv("GITHUB_TOKEN")); token != "" && req.URL.Host == "api.github.com" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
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

func runKeygen(args []string) error {
	config, _ := os.UserConfigDir()
	flags := newFlags("keygen", "[flags]", `Creates the Ed25519 key pair that signs updates: mygo-update.key, the secret,
and mygo-update.pub. Put the contents of mygo-update.pub in updates.publicKey
of mygo.json, and keep mygo-update.key out of the repository, e.g. in a
password manager or as the MYGO_UPDATER_PRIVATE_KEY secret of CI: installed
apps only accept updates signed with it, so losing it strands them.`)
	out := flags.String("o", filepath.Join(config, "mygo", "update-keys"), "directory to write the keys to")
	force := flags.Bool("force", false, "overwrite existing keys")
	if err := flags.Parse(args); err != nil {
		return err
	}
	secret, public := filepath.Join(*out, "mygo-update.key"), filepath.Join(*out, "mygo-update.pub")
	if !*force && (fileExists(secret) || fileExists(public)) {
		return fmt.Errorf("%s already holds keys; pass -force to replace them", *out)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(secret, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return err
	}
	pubText := base64.StdEncoding.EncodeToString(pub)
	if err := os.WriteFile(public, []byte(pubText+"\n"), 0o644); err != nil {
		return err
	}
	logf("Wrote %s (secret) and %s", secret, public)
	fmt.Printf("Add to mygo.json, or mygo.config.ts:\n\n  \"updates\": {\n    \"publicKey\": %q,\n    \"github\": \"owner/name\"\n  }\n", pubText)
	return nil
}
