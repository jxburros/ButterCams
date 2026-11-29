package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jxburros/buttercams/internal/index"
	"github.com/jxburros/buttercams/internal/ipc"
	"github.com/jxburros/buttercams/internal/update"
	"github.com/jxburros/buttercams/internal/version"
	"github.com/jxburros/buttercams/internal/winsvc"
)

func newUpdater(dataRoot string) *update.Updater {
	exe, _ := os.Executable()
	return update.New(update.Options{
		Dir:        filepath.Join(dataRoot, "updates"),
		Current:    version.Version,
		Exe:        exe,
		Start:      winsvc.StartDetached,
		CanInstall: winsvc.CanInstallUpdates,
	})
}

// reportUpdate records the outcome of an update handed to the installer
// before this start.
func (s *Server) reportUpdate() {
	p := s.updater.ReportPending()
	if p == nil {
		return
	}
	data := map[string]any{"from": p.From, "to": p.To, "log": p.Log}
	if p.ExitCode != nil {
		data["exitCode"] = *p.ExitCode
	}
	if p.Installed {
		s.log.Info("update installed", "from", p.From, "to", p.To)
		s.backend.RecordEvent(index.Event{Source: "guardian", Type: "update_installed", Severity: ipc.SevInfo, Data: data})
		return
	}
	s.log.Warn("update not installed", "from", p.From, "to", p.To, "log", p.Log)
	s.backend.RecordEvent(index.Event{Source: "guardian", Type: "update_failed", Severity: ipc.SevWarning, Data: data})
}

// handleUpdateGet returns the update center's state (spec 11.5). It never
// contacts GitHub.
func (s *Server) handleUpdateGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.updater.Status())
}

// handleUpdateCheck asks GitHub for the newest release. This and install
// are the only ways ButterCams contacts GitHub.
func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	s.updater.CheckNow(ctx, s.backend.Config().Updates.IncludePreview)
	writeJSON(w, http.StatusOK, s.updater.Status())
}

// handleUpdateInstall starts downloading and installing the newest
// release found by the last check.
func (s *Server) handleUpdateInstall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Version string `json:"version"`
	}
	if err := readJSON(r, &in); err != nil {
		s.writeFail(w, err)
		return
	}
	if err := s.updater.StartInstall(in.Version); err != nil {
		if errors.Is(err, update.ErrBusy) {
			writeError(w, http.StatusConflict, "busy", "An update is already being installed.")
			return
		}
		writeError(w, http.StatusConflict, "cannot_install", capitalize(err.Error())+".")
		return
	}
	s.log.Info("update requested", "from", version.Version, "to", in.Version)
	s.backend.RecordEvent(index.Event{Source: "guardian", Type: "update_started", Severity: ipc.SevInfo,
		Data: map[string]any{"from": version.Version, "to": in.Version}})
	writeJSON(w, http.StatusAccepted, s.updater.Status())
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
