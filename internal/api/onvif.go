package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jxburros/buttercams/internal/config"
	"github.com/jxburros/buttercams/internal/onvif"
)

// discoveredDevice is a device found by a search, with the cameras already
// set up on its host.
type discoveredDevice struct {
	onvif.Device
	// Cameras are the IDs of saved cameras whose host is this device's.
	Cameras []string `json:"cameras"`
}

// handleONVIFDiscover searches the server's local networks for ONVIF
// cameras (spec 11.4). It only listens for answers; it changes nothing.
func (s *Server) handleONVIFDiscover(w http.ResponseWriter, r *http.Request) {
	if !s.onvifSearch.TryLock() {
		writeError(w, http.StatusConflict, "busy", "A search for cameras is already running. Wait a few seconds and try again.")
		return
	}
	defer s.onvifSearch.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), onvif.DiscoveryWait+2*time.Second)
	defer cancel()
	res := onvif.Discover(ctx, onvif.DiscoveryWait)

	byHost := map[string][]string{}
	for _, c := range s.backend.Config().Cameras {
		h := strings.ToLower(c.Host)
		byHost[h] = append(byHost[h], c.ID)
	}
	devices := make([]discoveredDevice, 0, len(res.Devices))
	for _, d := range res.Devices {
		ids := byHost[strings.ToLower(d.Host)]
		if ids == nil {
			ids = []string{}
		}
		devices = append(devices, discoveredDevice{Device: d, Cameras: ids})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices":    devices,
		"interfaces": res.Interfaces,
		"warnings":   res.Warnings,
	})
}

// onvifQueryInput is the body of POST /cameras/onvif/query.
type onvifQueryInput struct {
	// ID names a saved camera whose password is used when none is given.
	ID         string `json:"id"`
	ServiceURL string `json:"serviceUrl"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	Password   string `json:"password"`
}

// handleONVIFQuery asks one camera over ONVIF for its make, model and
// stream addresses, so the camera form can be filled in (spec 11.4).
func (s *Server) handleONVIFQuery(w http.ResponseWriter, r *http.Request) {
	var in onvifQueryInput
	if err := readJSON(r, &in); err != nil {
		s.writeFail(w, err)
		return
	}
	t := onvif.Target{
		ServiceURL: strings.TrimSpace(in.ServiceURL),
		Host:       strings.TrimSpace(in.Host),
		Port:       in.Port,
		Username:   strings.TrimSpace(in.Username),
		Password:   in.Password,
	}
	if t.ServiceURL == "" {
		if t.Host == "" {
			s.writeFail(w, FieldErr("host", "Enter the camera's host first."))
			return
		}
		if t.Port < 0 || t.Port > 65535 {
			s.writeFail(w, FieldErr("onvifPort", "The ONVIF port must be between 1 and 65535."))
			return
		}
	}
	if _, err := t.DeviceServiceURL(); err != nil {
		s.writeFail(w, FieldErr("serviceUrl", "The ONVIF address must start with http:// or https://."))
		return
	}
	if in.Password == "" && in.ID != "" {
		if c, ok := s.backend.Config().Camera(in.ID); ok && c.PasswordEnc != "" && (t.Username == "" || t.Username == c.Username) {
			pw, err := config.Unprotect(c.PasswordEnc)
			if err != nil {
				s.writeFail(w, FieldErr("password", "The saved password cannot be read on this computer. Enter the camera password again."))
				return
			}
			t.Username, t.Password = c.Username, pw
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), HandlerTimeout-5*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, onvif.Query(ctx, t))
}
