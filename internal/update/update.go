// Package update is the update center (spec 11.5): it asks GitHub, only
// when an Admin presses the button, whether a newer release of ButterCams
// exists, and installs one on request. Installing downloads the release's
// installer, checks it against the release's SHA256SUMS.txt, and hands it
// to a helper process that runs it silently and makes sure the service is
// running again afterwards. Nothing here runs on its own.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Repo is the GitHub repository releases come from.
const Repo = "jxburros/ButterCams"

// SumsName is the checksum file every release carries (docs/RELEASING.md).
const SumsName = "SHA256SUMS.txt"

// InstallerName is the installer's file name in a release.
func InstallerName(version string) string { return "ButterCams-" + version + "-setup.exe" }

// Limits on what is downloaded.
const (
	maxListing   = 4 << 20
	maxSums      = 64 << 10
	maxInstaller = 512 << 20
	maxNotes     = 64 << 10
)

// Release is one GitHub release that carries an installer.
type Release struct {
	Version     string    `json:"version"`
	Tag         string    `json:"tag"`
	Name        string    `json:"name"`
	Notes       string    `json:"notes"`
	PublishedAt time.Time `json:"publishedAt"`
	Prerelease  bool      `json:"prerelease"`
	URL         string    `json:"url"`
	// InstallerSize is the installer's size in bytes.
	InstallerSize int64 `json:"installerSize"`

	installerURL    string
	installerDigest string // "sha256:…" from GitHub, when it gives one
	sumsURL         string
}

// Check is the outcome of the last check.
type Check struct {
	CheckedAt       time.Time `json:"checkedAt"`
	IncludePreview  bool      `json:"includePreview"`
	Error           string    `json:"error"`
	Latest          *Release  `json:"latest"`
	UpdateAvailable bool      `json:"updateAvailable"`
}

// Install states.
const (
	StateIdle        = "idle"
	StateDownloading = "downloading"
	StateStarting    = "starting"
	StateStarted     = "started"
	StateFailed      = "failed"
)

// Install is the progress of an installation.
type Install struct {
	State     string    `json:"state"`
	Version   string    `json:"version"`
	Error     string    `json:"error"`
	Bytes     int64     `json:"bytes"`
	Total     int64     `json:"total"`
	StartedAt time.Time `json:"startedAt"`
}

// Status is what the update center shows.
type Status struct {
	Current string `json:"current"`
	Repo    string `json:"repo"`
	// CanInstall is false where updates must be installed by hand; Reason
	// says why.
	CanInstall bool     `json:"canInstall"`
	Reason     string   `json:"reason"`
	Check      *Check   `json:"check"`
	Install    Install  `json:"install"`
	Last       *Pending `json:"last"`
}

// Options configure an Updater.
type Options struct {
	// Dir holds downloads, the pending marker and installer logs
	// (<dataRoot>\updates).
	Dir     string
	Current string
	// BaseURL is the GitHub API address; tests point it elsewhere.
	BaseURL string
	// Exe is the running buttercams.exe; it is copied to Dir and runs
	// "setup apply-update" from there, so the installer can replace it.
	Exe string
	// Start starts a process that outlives the service.
	Start func(exe string, args []string) error
	// CanInstall reports why updates cannot be installed here, or nil.
	CanInstall func() error
	// Client is the HTTP client; nil means a default one.
	Client *http.Client
}

// Updater is the update center of one ButterCams.
type Updater struct {
	opt    Options
	client *http.Client

	mu      sync.Mutex
	check   *Check
	install Install
	last    *Pending
}

// New returns an Updater.
func New(opt Options) *Updater {
	if opt.BaseURL == "" {
		opt.BaseURL = "https://api.github.com"
	}
	u := &Updater{opt: opt, install: Install{State: StateIdle}}
	u.client = opt.Client
	if u.client == nil {
		u.client = &http.Client{
			Timeout: 15 * time.Minute, // the installer download; checks use a shorter context
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 20 * time.Second,
			},
		}
	}
	base, _ := url.Parse(opt.BaseURL)
	u.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !allowedHost(req.URL, base) {
			return fmt.Errorf("a download was redirected to %s, which is not GitHub", req.URL.Host)
		}
		return nil
	}
	return u
}

// allowedHost: downloads come only from GitHub over HTTPS (or from the
// configured API address, for tests).
func allowedHost(u, base *url.URL) bool {
	if base != nil && u.Scheme == base.Scheme && u.Host == base.Host {
		return true
	}
	if u.Scheme != "https" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "github.com" || h == "api.github.com" || strings.HasSuffix(h, ".githubusercontent.com")
}

// Status returns the current state.
func (u *Updater) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := Status{Current: u.opt.Current, Repo: Repo, Check: u.check, Install: u.install, Last: u.last, CanInstall: true}
	if u.opt.CanInstall != nil {
		if err := u.opt.CanInstall(); err != nil {
			st.CanInstall, st.Reason = false, err.Error()
		}
	}
	return st
}

// ghRelease is the part of GitHub's release object used here.
type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []struct {
		Name   string `json:"name"`
		URL    string `json:"browser_download_url"`
		Size   int64  `json:"size"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

// CheckNow asks GitHub for the newest release, including previews when
// includePreview is set, and remembers the answer.
func (u *Updater) CheckNow(ctx context.Context, includePreview bool) Check {
	c := Check{CheckedAt: time.Now().UTC(), IncludePreview: includePreview}
	rel, err := u.latest(ctx, includePreview)
	if err != nil {
		c.Error = err.Error()
	} else {
		c.Latest = rel
		c.UpdateAvailable = rel != nil && compareVersions(rel.Version, u.opt.Current) > 0
	}
	u.mu.Lock()
	u.check = &c
	u.mu.Unlock()
	return c
}

func (u *Updater) latest(ctx context.Context, includePreview bool) (*Release, error) {
	endpoint := strings.TrimRight(u.opt.BaseURL, "/") + "/repos/" + Repo + "/releases?per_page=30"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ButterCams-update-check")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, netError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxListing))
	if err != nil {
		return nil, netError(err)
	}
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, errors.New("GitHub is limiting requests from this network for now. Try again in an hour")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	var list []ghRelease
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("GitHub's answer could not be read: %v", err)
	}
	var best *Release
	for _, r := range list {
		if r.Draft || (r.Prerelease && !includePreview) {
			continue
		}
		ver := strings.TrimPrefix(r.TagName, "v")
		v, ok := parseVersion(ver)
		if !ok || (len(v.pre) > 0) != r.Prerelease {
			continue // stable channel holds plain versions, preview the others
		}
		rel := &Release{Version: ver, Tag: r.TagName, Name: r.Name, Notes: cleanNotes(r.Body), PublishedAt: r.PublishedAt,
			Prerelease: r.Prerelease, URL: r.HTMLURL}
		if len(rel.Notes) > maxNotes {
			rel.Notes = rel.Notes[:maxNotes] + "\n…"
		}
		for _, a := range r.Assets {
			switch a.Name {
			case InstallerName(ver):
				rel.installerURL, rel.InstallerSize, rel.installerDigest = a.URL, a.Size, a.Digest
			case SumsName:
				rel.sumsURL = a.URL
			}
		}
		if rel.installerURL == "" || rel.sumsURL == "" {
			continue
		}
		if best == nil || compareVersions(rel.Version, best.Version) > 0 {
			best = rel
		}
	}
	return best, nil
}

var htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)

// cleanNotes removes HTML comments (the release tooling leaves one) and
// surrounding blank lines.
func cleanNotes(s string) string {
	return strings.TrimSpace(htmlComment.ReplaceAllString(strings.ReplaceAll(s, "\r\n", "\n"), ""))
}

// ErrBusy means an installation is already under way.
var ErrBusy = errors.New("an update is already being installed")

// StartInstall downloads and starts the installer of version, which must
// be the newest release found by the last check. It returns at once; the
// work goes on in the background and Status shows it.
func (u *Updater) StartInstall(version string) error {
	if u.opt.CanInstall != nil {
		if err := u.opt.CanInstall(); err != nil {
			return err
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	switch u.install.State {
	case StateDownloading, StateStarting, StateStarted:
		return ErrBusy
	}
	if u.check == nil || u.check.Latest == nil || u.check.Latest.Version != version {
		return errors.New("check for updates first; this version is not the newest one found")
	}
	if !u.check.UpdateAvailable {
		return fmt.Errorf("version %s is not newer than the installed %s", version, u.opt.Current)
	}
	rel := *u.check.Latest
	u.install = Install{State: StateDownloading, Version: version, Total: rel.InstallerSize, StartedAt: time.Now().UTC()}
	go u.run(rel)
	return nil
}

func (u *Updater) set(f func(*Install)) {
	u.mu.Lock()
	f(&u.install)
	u.mu.Unlock()
}

func (u *Updater) fail(err error) {
	u.set(func(in *Install) { in.State, in.Error = StateFailed, err.Error() })
}

func (u *Updater) run(rel Release) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if err := os.MkdirAll(u.opt.Dir, 0o755); err != nil {
		u.fail(fmt.Errorf("the update folder could not be created: %v", err))
		return
	}
	cleanDownloads(u.opt.Dir)

	sums, err := u.download(ctx, rel.sumsURL, maxSums, nil)
	if err != nil {
		u.fail(fmt.Errorf("the checksum file could not be downloaded: %v", err))
		return
	}
	name := InstallerName(rel.Version)
	want, ok := sumFor(string(sums), name)
	if !ok {
		u.fail(fmt.Errorf("%s of version %s does not list %s", SumsName, rel.Version, name))
		return
	}
	if d := strings.ToLower(rel.installerDigest); strings.HasPrefix(d, "sha256:") && strings.TrimPrefix(d, "sha256:") != want {
		u.fail(errors.New("GitHub's checksum of the installer differs from the release's checksum file; nothing was installed"))
		return
	}

	final := filepath.Join(u.opt.Dir, name)
	part := final + ".part"
	f, err := os.Create(part)
	if err != nil {
		u.fail(fmt.Errorf("the installer could not be saved: %v", err))
		return
	}
	h := sha256.New()
	limit := int64(maxInstaller)
	if rel.InstallerSize > 0 && rel.InstallerSize < limit {
		limit = rel.InstallerSize
	}
	_, err = u.download(ctx, rel.installerURL, limit, io.MultiWriter(f, h, progress{u}))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(part)
		u.fail(fmt.Errorf("the installer could not be downloaded: %v", err))
		return
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(part)
		u.fail(errors.New("the downloaded installer does not match the release's checksum; it was deleted and nothing was installed"))
		return
	}
	if err := os.Rename(part, final); err != nil {
		os.Remove(part)
		u.fail(fmt.Errorf("the installer could not be saved: %v", err))
		return
	}

	u.set(func(in *Install) { in.State = StateStarting })
	helper := filepath.Join(u.opt.Dir, "buttercams-updater.exe")
	if err := copyFile(u.opt.Exe, helper); err != nil {
		u.fail(fmt.Errorf("the update helper could not be prepared: %v", err))
		return
	}
	logPath := filepath.Join(u.opt.Dir, "install-"+rel.Version+".log")
	p := Pending{From: u.opt.Current, To: rel.Version, StartedAt: time.Now().UTC(), Log: logPath}
	if err := writeJSON(filepath.Join(u.opt.Dir, pendingName), p); err != nil {
		u.fail(fmt.Errorf("the update could not be recorded: %v", err))
		return
	}
	os.Remove(filepath.Join(u.opt.Dir, resultName))
	args := []string{"setup", "apply-update", "--installer", final, "--log", logPath, "--result", filepath.Join(u.opt.Dir, resultName)}
	if err := u.opt.Start(helper, args); err != nil {
		os.Remove(filepath.Join(u.opt.Dir, pendingName))
		u.fail(fmt.Errorf("the installer could not be started: %v", err))
		return
	}
	u.set(func(in *Install) { in.State = StateStarted })
}

type progress struct{ u *Updater }

func (p progress) Write(b []byte) (int, error) {
	p.u.set(func(in *Install) { in.Bytes += int64(len(b)) })
	return len(b), nil
}

// download fetches url into w (or returns the body when w is nil), refusing
// more than limit bytes.
func (u *Updater) download(ctx context.Context, rawURL string, limit int64, w io.Writer) ([]byte, error) {
	target, err := url.Parse(rawURL)
	base, _ := url.Parse(u.opt.BaseURL)
	if err != nil || !allowedHost(target, base) {
		return nil, fmt.Errorf("the address %q is not a GitHub download", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ButterCams-update-check")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, netError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("the file is larger than expected (%d bytes)", resp.ContentLength)
	}
	r := io.LimitReader(resp.Body, limit+1)
	if w == nil {
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, netError(err)
		}
		if int64(len(b)) > limit {
			return nil, errors.New("the file is larger than expected")
		}
		return b, nil
	}
	n, err := io.Copy(w, r)
	if err != nil {
		return nil, netError(err)
	}
	if n > limit {
		return nil, errors.New("the file is larger than expected")
	}
	return nil, nil
}

// sumFor finds name's SHA-256 in a sha256sum-style file.
func sumFor(sums, name string) (string, bool) {
	for _, line := range strings.Split(sums, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			if _, err := hex.DecodeString(f[0]); err == nil {
				return strings.ToLower(f[0]), true
			}
		}
	}
	return "", false
}

func netError(err error) error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return errors.New("GitHub did not answer in time; check that this server can reach github.com")
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("cancelled")
	}
	return fmt.Errorf("GitHub could not be reached (%v); check that this server can reach github.com", err)
}

// cleanDownloads removes installers and helpers of earlier updates. Logs
// stay.
func cleanDownloads(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".exe") || strings.HasSuffix(n, ".part") {
			os.Remove(filepath.Join(dir, n))
		}
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
