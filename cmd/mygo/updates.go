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
	"net"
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
	// "https://downloads.example.com/my-app", without a query or fragment.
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
		if strings.ContainsAny(u.URL, "?#") {
			return fmt.Errorf("updates.url %q has a query or fragment: it is the URL of a directory, to which the names of the update files are appended", u.URL)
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
	if key != nil && strings.HasPrefix(target, "darwin-") && c.leavesAppUnsigned() {
		warnUnsignedUpdate(c, target, entries)
	}
	var notes string
	if key != nil {
		var err error
		if notes, err = c.releaseNotes(); err != nil {
			return nil, err
		}
	}
	name := c.slug() + "-" + c.Version + "-" + target + ".tar.gz"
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

// warnUnsignedUpdate says that the update of a macOS build holds a bundle
// that `mygo build` did not sign: the apps it updates would not open, so a
// bundle signed elsewhere afterwards must not ship as this update.
func warnUnsignedUpdate(c *Config, target string, entries []string) {
	app := c.executableName() + ".app"
	if len(entries) > 0 {
		app = entries[0]
	}
	warnf("%s", bold("The update for "+target+" holds "+app+" unsigned: installed copies that update to it will refuse to open")+"\n"+
		"Code signing needs macOS, and this build runs on "+buildHost+", so signing the app afterwards leaves the update unsigned.\n"+
		"Set macos.signCommand to a command that signs the app, e.g. with rcodesign, and mygo build signs it before writing the update:\n"+
		`  "macos": { "signCommand": "scripts/sign-macos.sh %1" }`)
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

	// The work sits in the stage, not the system temp directory: the archives
	// it unpacks hold the app of an earlier version, whose executable an
	// antivirus holds under quarantine when it reads it from %TEMP%, failing
	// the read and with it that version's delta.
	work, err := os.MkdirTemp(spec.stage, ".delta-")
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
	for i, feed := range feeds {
		var pm *update.Manifest
		var err error
		if i == 0 {
			// With updates.github, an earlier release can supply the bases.
			pm, err = fetchDeltaManifest(c, target)
		} else {
			pm, err = fetchManifest(feed)
		}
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
	get := spec.cfg.archiveGetter()
	outcomes := make([]deltaBuildOutcome, len(bases))
	sem := make(chan struct{}, min(len(bases), maxDeltaWorkers))
	var wg sync.WaitGroup
	for i, base := range bases {
		wg.Add(1)
		go func(idx int, b update.Archive) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			name := spec.cfg.slug() + "-" + b.Version + "-to-" + spec.cfg.Version + "-" + spec.target + ".delta"
			outPath := filepath.Join(spec.stage, name)
			d, derr := writeDelta(deltaJobSpec{
				key: spec.key, base: b, work: filepath.Join(work, strconv.Itoa(idx)),
				path: outPath, app: spec.cfg.updateApp(), target: spec.target,
				version: spec.cfg.Version, newDir: newDir, newEntries: newEntries, cacheDir: spec.cacheDir, get: get,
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
	get        archiveGetter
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
		Get:      job.get,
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

// fetchDeltaManifest reads the published manifest as usual. If a GitHub
// release has no manifest for target, an earlier release of that platform
// can still supply the delta bases, without changing what installed apps
// check for updates.
func fetchDeltaManifest(c *Config, target string) (*update.Manifest, error) {
	published, err := fetchManifest(c.updateFeed(target))
	if !errors.Is(err, errNotPublished) || c.Updates.GitHub == "" {
		return published, err
	}
	name := update.ManifestName(target)
	type asset struct {
		Name string `json:"name"`
	}
	// Match the bound used to resolve tagged feeds: at most 1,000 releases.
	const perPage, maxPages = 100, 10
	for page := 1; page <= maxPages; page++ {
		u := fmt.Sprintf("%s/repos/%s/releases?per_page=%d&page=%d", update.GitHubAPI, c.Updates.GitHub, perPage, page)
		resp, err := updateGet(u, 30*time.Second)
		if err != nil {
			return nil, err
		}
		var releases []struct {
			TagName    string  `json:"tag_name"`
			Draft      bool    `json:"draft"`
			Prerelease bool    `json:"prerelease"`
			Assets     []asset `json:"assets"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&releases)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", u, err)
		}
		for _, r := range releases {
			v, ok := strings.CutPrefix(r.TagName, c.Updates.TagPrefix)
			if r.Draft || r.Prerelease || !ok || v == "" || v[0] < '0' || v[0] > '9' || update.Compare(v, c.Version) >= 0 {
				continue
			}
			if !slices.ContainsFunc(r.Assets, func(a asset) bool { return a.Name == name }) {
				continue
			}
			feed := "https://github.com/" + c.Updates.GitHub + "/releases/download/" + url.PathEscape(r.TagName) + "/" + url.PathEscape(name)
			published, err := fetchManifest(feed)
			if errors.Is(err, errNotPublished) {
				continue // The asset may have been removed since the API listed it.
			}
			if err != nil {
				return nil, err
			}
			if published.Version != "" && update.Compare(published.Version, c.Version) < 0 {
				return published, nil
			}
		}
		if len(releases) < perPage {
			break
		}
	}
	return nil, errNotPublished
}

// archiveGetter requests a published file of an update by its URL, with
// ctx.
type archiveGetter func(ctx context.Context, u string) (*http.Response, error)

// archiveGetter returns how writeDeltas downloads the archives of earlier
// versions: from the bucket of updates.s3 when its credentials are set, as
// a CDN in front of it, serving updates.url, can stall on a file it has
// not cached, else from their URLs.
func (c *Config) archiveGetter() archiveGetter {
	get := func(ctx context.Context, u string) (*http.Response, error) {
		return updateGetContext(ctx, u, 0)
	}
	if c.Updates.S3 == nil {
		return get
	}
	bucket, err := newS3Client(c.Updates.S3)
	if err != nil {
		logf("Downloading the archives of earlier versions from updates.url, not updates.s3: %v", err)
		return get
	}
	prefix := strings.TrimSuffix(c.Updates.URL, "/") + "/"
	return func(ctx context.Context, u string) (*http.Response, error) {
		rest, ok := strings.CutPrefix(u, prefix)
		name, err := url.PathUnescape(rest)
		if !ok || err != nil || name == "" {
			return get(ctx, u) // served from elsewhere
		}
		return bucket.get(ctx, bucket.key(name))
	}
}

// Downloads of archives are retried when their body stalls: no byte for
// fetchStall, as when a CDN hangs on a file. Each attempt, its request
// included, takes at most fetchTimeout.
var (
	fetchAttempts = 3
	fetchStall    = 30 * time.Second
	fetchTimeout  = 10 * time.Minute
)

var errStalled = errors.New("no data")

// fetchSigned downloads a file of an update to path with get, and checks
// its size and signature. A download that stalls or loses its connection
// is tried again; get retries its request itself.
func fetchSigned(get archiveGetter, u string, size int64, signature string, pub ed25519.PublicKey, path string) error {
	for attempt := 1; ; attempt++ {
		sum, retry, err := fetchOnce(get, u, size, path)
		switch {
		case err == nil && update.Verify(pub, sum, signature) != nil:
			return fmt.Errorf("%s is not signed with the key of updates.publicKey", u)
		case err == nil || !retry || attempt == fetchAttempts:
			return err
		}
		delay := time.Duration(attempt) * time.Second
		warnf("Retrying %s in %s: %v", u, delay, err)
		updateRetryWait(delay)
	}
}

// fetchOnce downloads the size bytes of u to path, giving up when they
// stall once the response has come, and returns their SHA-256, or whether trying again may succeed.
func fetchOnce(get archiveGetter, u string, size int64, path string) ([]byte, bool, error) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ctx, stop := context.WithTimeout(ctx, fetchTimeout)
	defer stop()
	resp, err := get(ctx, u)
	if err != nil {
		return nil, false, downloadError(u, false, err) // get retried it
	}
	defer resp.Body.Close()
	// Armed only now, so it does not run through the waits of get's retries.
	stall := time.AfterFunc(fetchStall, func() { cancel(errStalled) })
	defer stall.Stop()
	stalled := func() bool { return errors.Is(context.Cause(ctx), errStalled) }
	f, err := os.Create(path)
	if err != nil {
		return nil, false, err
	}
	sum := sha256.New()
	body := &progressReader{io.LimitReader(resp.Body, size+1), func() { stall.Reset(fetchStall) }}
	n, err := io.Copy(io.MultiWriter(f, sum), body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return nil, stalled() || networkError(ctx, err), downloadError(u, stalled(), err)
	case n != size:
		return nil, false, fmt.Errorf("%s has %d bytes, not %d", u, n, size)
	}
	return sum.Sum(nil), false, nil
}

// downloadError describes err, of downloading u.
func downloadError(u string, stalled bool, err error) error {
	if stalled {
		return fmt.Errorf("downloading %s: %w for %v", u, errStalled, fetchStall)
	}
	return fmt.Errorf("downloading %s: %w", u, err)
}

// progressReader calls progress after each read of r that returns bytes.
type progressReader struct {
	r        io.Reader
	progress func()
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.progress()
	}
	return n, err
}

// updateRetryWait is replaced by tests so retries need not sleep.
var updateRetryWait = time.Sleep

// updateGet requests a published file of an update, trying at most three
// times for network errors, 429 and 5xx responses. Each attempt takes at
// most timeout.
func updateGet(u string, timeout time.Duration) (*http.Response, error) {
	return updateGetContext(context.Background(), u, timeout)
}

// updateGetContext is updateGet with ctx; a timeout of 0 sets none.
func updateGetContext(ctx context.Context, u string, timeout time.Duration) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mygo/"+version)
	// A token, as CI has one, lifts the GitHub API's limit on requests.
	if token := cmp.Or(os.Getenv("GH_TOKEN"), os.Getenv("GITHUB_TOKEN")); token != "" && req.URL.Host == "api.github.com" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := retryGet(&http.Client{Timeout: timeout}, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNotPublished
	}
	return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
}

// retryGet sends req, which has no body, with client, trying at most three
// times for network errors, 429 and 5xx responses. It returns the last
// response, whatever its status.
func retryGet(client *http.Client, req *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := client.Do(req)
		switch {
		case err != nil && !networkError(req.Context(), err):
			return nil, err
		case err == nil && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode/100 != 5:
			return resp, nil
		case attempt == 2:
			return resp, err
		}
		delay := time.Duration(attempt+1) * time.Second
		if resp != nil {
			// Retry-After may be seconds or an HTTP date. Cap it before
			// converting seconds to a duration, which could overflow.
			after := resp.Header.Get("Retry-After")
			if seconds, err := strconv.ParseInt(after, 10, 64); err == nil && seconds > 0 {
				delay = max(delay, time.Duration(min(seconds, 30))*time.Second)
			} else if at, err := http.ParseTime(after); err == nil {
				delay = max(delay, min(time.Until(at), 30*time.Second))
			}
			resp.Body.Close()
			err = errors.New(resp.Status)
		}
		warnf("Retrying %s in %s: %v", req.URL, delay, err)
		updateRetryWait(delay)
	}
}

// networkError reports whether err, of a request with ctx, is a failure of
// the network, which may pass, rather than of the request or of ctx.
func networkError(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	// url.Error wraps every client error, even one that is not a network
	// failure, and itself implements net.Error.
	cause := err
	if e, ok := errors.AsType[*url.Error](err); ok {
		cause = e.Err
	}
	_, ok := errors.AsType[net.Error](cause)
	return ok || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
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
