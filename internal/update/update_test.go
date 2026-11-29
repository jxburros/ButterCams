package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"2.1.0", "2.0.1", 1}, {"2.0.1", "2.1.0", -1}, {"2.1.0", "v2.1.0", 0},
		{"2.1.0", "2.1.0-dev", 1}, {"2.1.0-beta.2", "2.1.0-beta.10", -1}, {"2.1.0-beta.1", "2.1.0-alpha.5", 1},
		{"2.1.0-1", "2.1.0-beta", -1}, {"2.1.0-beta", "2.1.0-beta.1", -1}, {"10.0.0", "9.9.9", 1},
		{"junk", "1.0.0", -1}, {"1.0.0+build.5", "1.0.0", 0}, {"01.0.0", "1.0.0", -1},
	} {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compare(%s, %s) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// fakeGitHub serves a release listing and the files of each release.
type fakeGitHub struct {
	srv      *httptest.Server
	files    map[string][]byte
	releases []map[string]any
	mu       sync.Mutex
	hits     []string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{files: map[string][]byte{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.hits = append(g.hits, r.URL.Path)
		g.mu.Unlock()
		if r.URL.Path == "/repos/"+Repo+"/releases" {
			json.NewEncoder(w).Encode(g.releases)
			return
		}
		if r.URL.Path == "/elsewhere" {
			http.Redirect(w, r, "http://example.com/evil.exe", http.StatusFound)
			return
		}
		b, ok := g.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// add publishes a release with an installer whose content is body.
func (g *fakeGitHub) add(ver string, prerelease bool, body []byte, sumsBody string) {
	inst := "/dl/v" + ver + "/" + InstallerName(ver)
	sums := "/dl/v" + ver + "/" + SumsName
	sum := sha256.Sum256(body)
	g.files[inst] = body
	if sumsBody == "" {
		sumsBody = hex.EncodeToString(sum[:]) + "  " + InstallerName(ver) + "\n" + strings.Repeat("0", 64) + "  ButterCams-" + ver + "-windows-x64.exe\n"
	}
	g.files[sums] = []byte(sumsBody)
	g.releases = append(g.releases, map[string]any{
		"tag_name": "v" + ver, "name": "ButterCams " + ver, "body": "Notes for " + ver + "\r\n\r\n<!-- release-source:abc -->\n", "draft": false,
		"prerelease": prerelease, "published_at": "2026-11-20T10:00:00Z", "html_url": "https://github.com/" + Repo + "/releases/tag/v" + ver,
		"assets": []map[string]any{
			{"name": InstallerName(ver), "browser_download_url": g.srv.URL + inst, "size": len(body), "digest": "sha256:" + hex.EncodeToString(sum[:])},
			{"name": SumsName, "browser_download_url": g.srv.URL + sums, "size": len(sumsBody)},
		},
	})
}

type started struct {
	mu   sync.Mutex
	exe  string
	args []string
	err  error
}

func (s *started) start(exe string, args []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exe, s.args = exe, args
	return s.err
}

func newUpdater(t *testing.T, g *fakeGitHub, current string, st *started) *Updater {
	dir := t.TempDir()
	exe := filepath.Join(dir, "buttercams.exe")
	os.WriteFile(exe, []byte("program"), 0o755)
	return New(Options{Dir: filepath.Join(dir, "updates"), Current: current, BaseURL: g.srv.URL, Exe: exe, Start: st.start})
}

func waitState(t *testing.T, u *Updater, states ...string) Install {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		in := u.Status().Install
		for _, s := range states {
			if in.State == s {
				return in
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("install state is %+v, want one of %v", u.Status().Install, states)
	return Install{}
}

func TestCheckPicksNewestOfTheChannel(t *testing.T) {
	g := newFakeGitHub(t)
	g.add("2.0.1", false, []byte("a"), "")
	g.add("2.2.0", false, []byte("b"), "")
	g.add("2.3.0-beta.1", true, []byte("c"), "")
	g.releases = append(g.releases, map[string]any{"tag_name": "v9.0.0", "draft": true}) // drafts never count
	g.releases = append(g.releases, map[string]any{"tag_name": "v3.0.0", "prerelease": false})
	u := newUpdater(t, g, "2.1.0", &started{})

	c := u.CheckNow(context.Background(), false)
	if c.Error != "" || c.Latest == nil || c.Latest.Version != "2.2.0" || !c.UpdateAvailable {
		t.Fatalf("stable: %+v", c)
	}
	if c.Latest.Notes != "Notes for 2.2.0" || c.Latest.InstallerSize != 1 {
		t.Fatalf("release details: %+v", c.Latest)
	}
	if c := u.CheckNow(context.Background(), true); c.Latest.Version != "2.3.0-beta.1" || !c.Latest.Prerelease {
		t.Fatalf("preview: %+v", c.Latest)
	}
	u2 := newUpdater(t, g, "2.2.0", &started{})
	if c := u2.CheckNow(context.Background(), false); c.UpdateAvailable || c.Latest.Version != "2.2.0" {
		t.Fatalf("up to date: %+v", c)
	}
	if err := u2.StartInstall("2.2.0"); err == nil {
		t.Fatal("installing the same version was allowed")
	}
}

func TestCheckErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	u := New(Options{BaseURL: srv.URL, Current: "2.1.0"})
	if c := u.CheckNow(context.Background(), false); !strings.Contains(c.Error, "limiting") {
		t.Fatalf("rate limit: %+v", c)
	}
	srv.Close()
	if c := u.CheckNow(context.Background(), false); !strings.Contains(c.Error, "could not be reached") {
		t.Fatalf("offline: %+v", c)
	}
}

func TestInstallDownloadsVerifiesAndStartsTheHelper(t *testing.T) {
	g := newFakeGitHub(t)
	g.add("2.2.0", false, []byte("installer bytes"), "")
	st := &started{}
	u := newUpdater(t, g, "2.1.0", st)
	if err := u.StartInstall("2.2.0"); err == nil {
		t.Fatal("install before a check was allowed")
	}
	u.CheckNow(context.Background(), false)
	if err := u.StartInstall("2.1.5"); err == nil {
		t.Fatal("a version that was not found was allowed")
	}
	if err := u.StartInstall("2.2.0"); err != nil {
		t.Fatal(err)
	}
	in := waitState(t, u, StateStarted, StateFailed)
	if in.State != StateStarted || in.Bytes != int64(len("installer bytes")) {
		t.Fatalf("install: %+v", in)
	}
	dir := u.opt.Dir
	got, _ := os.ReadFile(filepath.Join(dir, InstallerName("2.2.0")))
	if string(got) != "installer bytes" {
		t.Fatalf("installer content %q", got)
	}
	if st.exe != filepath.Join(dir, "buttercams-updater.exe") || st.args[0] != "setup" || st.args[1] != "apply-update" ||
		st.args[3] != filepath.Join(dir, InstallerName("2.2.0")) {
		t.Fatalf("helper: %s %v", st.exe, st.args)
	}
	if b, _ := os.ReadFile(st.exe); string(b) != "program" {
		t.Fatalf("helper is not a copy of the program: %q", b)
	}
	var p Pending
	b, _ := os.ReadFile(filepath.Join(dir, pendingName))
	if json.Unmarshal(b, &p) != nil || p.From != "2.1.0" || p.To != "2.2.0" {
		t.Fatalf("pending: %s", b)
	}
	if err := u.StartInstall("2.2.0"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second install: %v", err)
	}
}

func TestInstallRefusesAMismatch(t *testing.T) {
	g := newFakeGitHub(t)
	g.add("2.2.0", false, []byte("real"), strings.Repeat("a", 64)+"  "+InstallerName("2.2.0")+"\n")
	// GitHub's digest (of "real") and the checksum file disagree.
	st := &started{}
	u := newUpdater(t, g, "2.1.0", st)
	u.CheckNow(context.Background(), false)
	u.StartInstall("2.2.0")
	in := waitState(t, u, StateFailed, StateStarted)
	if in.State != StateFailed || !strings.Contains(in.Error, "differs") || st.exe != "" {
		t.Fatalf("install: %+v (started %q)", in, st.exe)
	}

	// Without a GitHub digest, the download itself is checked.
	g.releases[0]["assets"].([]map[string]any)[0]["digest"] = ""
	u.CheckNow(context.Background(), false)
	if err := u.StartInstall("2.2.0"); err != nil {
		t.Fatal(err)
	}
	in = waitState(t, u, StateFailed, StateStarted)
	if in.State != StateFailed || !strings.Contains(in.Error, "does not match") || st.exe != "" {
		t.Fatalf("install: %+v", in)
	}
	if _, err := os.Stat(filepath.Join(u.opt.Dir, InstallerName("2.2.0"))); err == nil {
		t.Fatal("a mismatching installer was kept")
	}

	// A checksum file that does not list the installer.
	g.files["/dl/v2.2.0/"+SumsName] = []byte("nothing here\n")
	u.CheckNow(context.Background(), false)
	u.StartInstall("2.2.0")
	if in := waitState(t, u, StateFailed, StateStarted); !strings.Contains(in.Error, "does not list") {
		t.Fatalf("install: %+v", in)
	}
}

func TestDownloadsStayOnGitHub(t *testing.T) {
	g := newFakeGitHub(t)
	u := newUpdater(t, g, "2.1.0", &started{})
	if _, err := u.download(context.Background(), g.srv.URL+"/elsewhere", 100, nil); err == nil || !strings.Contains(err.Error(), "not GitHub") {
		t.Fatalf("redirect: %v", err)
	}
	if _, err := u.download(context.Background(), "http://example.com/x", 100, nil); err == nil {
		t.Fatal("a plain-HTTP foreign address was fetched")
	}
	for _, ok := range []string{"https://github.com/a", "https://objects.githubusercontent.com/b", "https://release-assets.githubusercontent.com/c"} {
		u2, _ := url.Parse(ok)
		if !allowedHost(u2, nil) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"http://github.com/a", "https://github.com.evil.net/a", "https://evilgithubusercontent.com/x"} {
		u2, _ := url.Parse(bad)
		if allowedHost(u2, nil) {
			t.Errorf("%s allowed", bad)
		}
	}
}

func TestApplyStartsTheServiceWhateverHappens(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		code    int
		runErr  error
		wantErr bool
	}{{0, nil, false}, {5, nil, true}, {-1, errors.New("cannot run"), true}} {
		starts := 0
		var gotArgs []string
		err := Apply(context.Background(), ApplyOptions{
			Installer: "setup.exe", Log: filepath.Join(dir, "x.log"), Result: filepath.Join(dir, resultName),
			Run: func(_ context.Context, exe string, args []string) (int, error) {
				gotArgs = args
				return tc.code, tc.runErr
			},
			StartService: func() error {
				starts++
				if starts < 2 {
					return errors.New("still stopping")
				}
				return nil
			},
			Retry: 30 * time.Second, Interval: 10 * time.Millisecond,
		})
		if (err != nil) != tc.wantErr || starts != 2 {
			t.Fatalf("code %d: err %v, starts %d", tc.code, err, starts)
		}
		if gotArgs[0] != "/VERYSILENT" || !strings.HasPrefix(gotArgs[len(gotArgs)-1], "/LOG=") {
			t.Fatalf("installer args %v", gotArgs)
		}
		var r Result
		b, _ := os.ReadFile(filepath.Join(dir, resultName))
		if json.Unmarshal(b, &r) != nil || r.ExitCode != tc.code {
			t.Fatalf("result %s", b)
		}
	}
}

func TestReportPending(t *testing.T) {
	dir := t.TempDir()
	write := func(p Pending, r *Result) {
		writeJSON(filepath.Join(dir, pendingName), p)
		if r != nil {
			writeJSON(filepath.Join(dir, resultName), r)
		}
		os.WriteFile(filepath.Join(dir, "ButterCams-2.2.0-setup.exe"), []byte("x"), 0o644)
	}
	if New(Options{Dir: dir, Current: "2.1.0"}).ReportPending() != nil {
		t.Fatal("report without an update")
	}

	// Installed: the running version is the new one.
	write(Pending{From: "2.1.0", To: "2.2.0", StartedAt: time.Now()}, &Result{ExitCode: 0})
	u := New(Options{Dir: dir, Current: "2.2.0"})
	p := u.ReportPending()
	if p == nil || !p.Installed || *p.ExitCode != 0 || u.Status().Last == nil {
		t.Fatalf("installed: %+v", p)
	}
	if _, err := os.Stat(filepath.Join(dir, "ButterCams-2.2.0-setup.exe")); err == nil {
		t.Fatal("the installer was not removed")
	}
	if _, err := os.Stat(filepath.Join(dir, pendingName)); err == nil {
		t.Fatal("the marker was not removed")
	}

	// The installer still runs (Windows restarted the old service): wait.
	write(Pending{From: "2.1.0", To: "2.2.0", StartedAt: time.Now()}, nil)
	os.Remove(filepath.Join(dir, resultName))
	if p := New(Options{Dir: dir, Current: "2.1.0"}).ReportPending(); p != nil {
		t.Fatalf("reported while the installer may still run: %+v", p)
	}

	// Failed: the installer finished and the old version runs.
	write(Pending{From: "2.1.0", To: "2.2.0", StartedAt: time.Now()}, &Result{ExitCode: 1})
	if p := New(Options{Dir: dir, Current: "2.1.0"}).ReportPending(); p == nil || p.Installed || *p.ExitCode != 1 {
		t.Fatalf("failed: %+v", p)
	}
}

func TestSumFor(t *testing.T) {
	h := strings.Repeat("ab", 32)
	if s, ok := sumFor(h+" *ButterCams-1.0.0-setup.exe\r\n", "ButterCams-1.0.0-setup.exe"); !ok || s != h {
		t.Fatalf("%q %v", s, ok)
	}
	if _, ok := sumFor("zz  ButterCams-1.0.0-setup.exe", "ButterCams-1.0.0-setup.exe"); ok {
		t.Fatal("a short hash was taken")
	}
}
