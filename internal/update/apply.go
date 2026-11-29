package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

const (
	pendingName = "pending.json"
	resultName  = "result.json"
)

// InstallerArgs are the arguments for a silent upgrade with the Inno Setup
// installer: no windows, no questions, no restart of Windows, a log file.
func InstallerArgs(logPath string) []string {
	return []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/SP-", "/LOG=" + logPath}
}

// Pending records an update that was handed to the installer.
type Pending struct {
	From      string    `json:"from"`
	To        string    `json:"to"`
	StartedAt time.Time `json:"startedAt"`
	Log       string    `json:"log"`
	// Filled in when the service is back.
	Installed  bool      `json:"installed"`
	ExitCode   *int      `json:"exitCode"`
	Error      string    `json:"error"`
	FinishedAt time.Time `json:"finishedAt"`
}

// Result is written by the helper when the installer has finished.
type Result struct {
	ExitCode   int       `json:"exitCode"`
	Error      string    `json:"error"`
	FinishedAt time.Time `json:"finishedAt"`
}

// ApplyOptions configure Apply, the helper's work.
type ApplyOptions struct {
	Installer string
	Log       string
	Result    string
	// Run runs a program and waits for it; it returns the exit code.
	Run func(ctx context.Context, exe string, args []string) (int, error)
	// StartService starts the ButterCams service (already running is fine).
	StartService func() error
	// Retry is how long to keep trying to start the service, every
	// Interval.
	Retry    time.Duration
	Interval time.Duration
}

// Apply is "buttercams setup apply-update": run the installer, write its
// result, then make sure the service runs again, whatever the installer
// did. The installer stops the service before it replaces the program;
// if it then fails, nothing else would start the service again (Windows
// restarts a service only after a crash), so this helper does.
func Apply(ctx context.Context, o ApplyOptions) error {
	res := Result{}
	code, err := o.Run(ctx, o.Installer, InstallerArgs(o.Log))
	res.ExitCode = code
	if err != nil {
		res.Error = err.Error()
	}
	res.FinishedAt = time.Now().UTC()
	_ = writeJSON(o.Result, res)

	retry := o.Retry
	if retry == 0 {
		retry = 3 * time.Minute
	}
	interval := o.Interval
	if interval == 0 {
		interval = 5 * time.Second
	}
	deadline := time.Now().Add(retry)
	var serr error
	for {
		if serr = o.StartService(); serr == nil {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New("the installer failed; see " + o.Log)
	}
	return serr
}

// ReportPending is called when the service starts. When an update was
// handed to the installer, it compares the running version with the one
// that was to be installed, keeps the outcome for Status, removes the
// downloaded files, and returns the outcome so it can be recorded as an
// event. It returns nil when there was no update.
func (u *Updater) ReportPending() *Pending {
	path := filepath.Join(u.opt.Dir, pendingName)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var p Pending
	if json.Unmarshal(b, &p) != nil {
		os.Remove(path)
		return nil
	}
	if rb, err := os.ReadFile(filepath.Join(u.opt.Dir, resultName)); err == nil {
		var r Result
		if json.Unmarshal(rb, &r) == nil {
			code := r.ExitCode
			p.ExitCode, p.Error, p.FinishedAt = &code, r.Error, r.FinishedAt
		}
	}
	// A service restarted by Windows while the installer still runs would
	// see the old version; give the installer an hour before calling it
	// failed.
	running := p.ExitCode == nil && time.Since(p.StartedAt) < time.Hour && u.opt.Current == p.From
	if running {
		return nil
	}
	p.Installed = u.opt.Current == p.To
	os.Remove(path)
	os.Remove(filepath.Join(u.opt.Dir, resultName))
	cleanDownloads(u.opt.Dir)
	u.mu.Lock()
	u.last = &p
	u.mu.Unlock()
	return &p
}
