package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/jxburros/buttercams/internal/update"
)

func TestUpdateCenter(t *testing.T) {
	a := newTestAPI(t)
	a.login("admin", "correct horse")
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{
			{"tag_name": "v99.0.0", "prerelease": false, "assets": []map[string]any{
				{"name": update.InstallerName("99.0.0"), "browser_download_url": "http://" + r.Host + "/i", "size": 1},
				{"name": update.SumsName, "browser_download_url": "http://" + r.Host + "/s", "size": 1}}},
			{"tag_name": "v100.0.0-beta.1", "prerelease": true, "assets": []map[string]any{
				{"name": update.InstallerName("100.0.0-beta.1"), "browser_download_url": "http://" + r.Host + "/i", "size": 1},
				{"name": update.SumsName, "browser_download_url": "http://" + r.Host + "/s", "size": 1}}},
		})
	}))
	defer gh.Close()
	cannot := errors.New("the installer needs Windows")
	a.s.updater = update.New(update.Options{Dir: filepath.Join(t.TempDir(), "updates"), Current: "2.2.0", BaseURL: gh.URL,
		CanInstall: func() error { return cannot }, Start: func(string, []string) error { return nil }})

	// Reading the state never contacts GitHub.
	status, out := a.do("GET", "/system/update", nil)
	if status != 200 || out["check"] != nil || out["current"] != "2.2.0" || out["canInstall"] != false || out["reason"] != cannot.Error() {
		t.Fatalf("state: %d %v", status, out)
	}
	status, out = a.do("POST", "/system/update/check", nil)
	check, _ := out["check"].(map[string]any)
	latest, _ := check["latest"].(map[string]any)
	if status != 200 || check["updateAvailable"] != true || latest["version"] != "99.0.0" {
		t.Fatalf("check: %d %v", status, out)
	}

	// The preview setting is saved with the system settings and used by the next check.
	if status, out := a.do("PUT", "/system", map[string]any{"updates": map[string]any{"includePreview": true}}); status != 200 {
		t.Fatalf("save setting: %d %v", status, out)
	}
	if !a.b.Config().Updates.IncludePreview {
		t.Fatal("includePreview not saved")
	}
	_, out = a.do("POST", "/system/update/check", nil)
	if v := out["check"].(map[string]any)["latest"].(map[string]any)["version"]; v != "100.0.0-beta.1" {
		t.Fatalf("preview check found %v", v)
	}

	// Where the installer cannot run, install is refused with the reason.
	status, out = a.do("POST", "/system/update/install", map[string]any{"version": "100.0.0-beta.1"})
	if status != 409 || errCode(out) != "cannot_install" {
		t.Fatalf("install: %d %v", status, out)
	}
}
