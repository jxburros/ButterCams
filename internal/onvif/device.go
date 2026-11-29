package onvif

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jxburros/buttercams/internal/config"
)

// maxProfiles caps how many media profiles are asked for their stream
// address. A camera has two to four; an NVR has some per channel.
const maxProfiles = 32

// clockWarnLimit: a camera clock further off than this is reported, because
// recordings are named by ButterCams' clock but the camera's on-screen time
// is burnt into the picture.
const clockWarnLimit = 2 * time.Minute

// Target says which camera to ask.
type Target struct {
	// ServiceURL is the device service address (an XAddr from discovery).
	// When empty it is built from Host and Port.
	ServiceURL string
	Host       string
	// Port is the camera's ONVIF (HTTP) port; 0 means 80.
	Port     int
	Username string
	Password string
}

// DeviceServiceURL returns the device service address for t.
func (t Target) DeviceServiceURL() (string, error) {
	if s := strings.TrimSpace(t.ServiceURL); s != "" {
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", fmt.Errorf("the ONVIF address must start with http:// or https://")
		}
		return u.String(), nil
	}
	host := strings.TrimSpace(t.Host)
	if host == "" {
		return "", fmt.Errorf("enter the camera's host")
	}
	port := t.Port
	if port == 0 {
		port = 80
	}
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("the ONVIF port must be between 1 and 65535")
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/onvif/device_service", nil
}

// Profile is one media profile: a stream the camera offers.
type Profile struct {
	Token       string  `json:"token"`
	Name        string  `json:"name"`
	VideoCodec  string  `json:"videoCodec"` // h264, h265, jpeg, mpeg4 or as the camera says
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	FPS         float64 `json:"fps"`
	BitrateKbps int     `json:"bitrateKbps"`
	AudioCodec  string  `json:"audioCodec"`
	// RTSPURL is the stream address without credentials, split into the
	// camera form's fields. Empty when the camera gave none.
	RTSPURL string `json:"rtspUrl"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Path    string `json:"path"`
	Error   string `json:"error"`
	source  string
}

// Info is what a camera says about itself.
type Info struct {
	OK           bool      `json:"ok"`
	Error        string    `json:"error"`
	ServiceURL   string    `json:"serviceUrl"`
	Manufacturer string    `json:"manufacturer"`
	Model        string    `json:"model"`
	Firmware     string    `json:"firmware"`
	SerialNumber string    `json:"serialNumber"`
	HardwareID   string    `json:"hardwareId"`
	Profiles     []Profile `json:"profiles"`
	// MainProfile and SubProfile are the tokens ButterCams suggests for
	// recording and for the live grid; "" when none fits.
	MainProfile string `json:"mainProfile"`
	SubProfile  string `json:"subProfile"`
	// ClockOffsetSeconds is the camera clock minus the server clock.
	ClockOffsetSeconds int      `json:"clockOffsetSeconds"`
	Warnings           []string `json:"warnings"`
}

// Query asks a camera who it is and which streams it offers. Failures are
// reported in Info.Error, written for the camera form.
func Query(ctx context.Context, t Target) Info {
	info := Info{Profiles: []Profile{}, Warnings: []string{}}
	dev, err := t.DeviceServiceURL()
	if err != nil {
		info.Error = err.Error()
		return info
	}
	info.ServiceURL = dev
	c := newClient(t.Username, t.Password)
	defer c.close()

	// The camera's clock, asked without credentials, so the token below
	// carries a time the camera accepts.
	var dt struct {
		R struct {
			S struct {
				UTC struct {
					Date struct{ Year, Month, Day int }     `xml:"Date"`
					Time struct{ Hour, Minute, Second int } `xml:"Time"`
				} `xml:"UTCDateTime"`
			} `xml:"SystemDateAndTime"`
		} `xml:"GetSystemDateAndTimeResponse"`
	}
	clockKnown := false
	if err := c.call(ctx, dev, nsDevice+"/GetSystemDateAndTime", `<tds:GetSystemDateAndTime xmlns:tds="`+nsDevice+`"/>`, false, &dt); err == nil {
		u := dt.R.S.UTC
		if u.Date.Year > 2000 {
			camTime := time.Date(u.Date.Year, time.Month(u.Date.Month), u.Date.Day, u.Time.Hour, u.Time.Minute, u.Time.Second, 0, time.UTC)
			c.offset = time.Until(camTime)
			clockKnown = true
		}
	} else if !errors.Is(err, ErrAuth) {
		var fe *FaultError
		if !errors.As(err, &fe) {
			// Nothing ONVIF answers there at all.
			info.Error = err.Error() + "."
			return info
		}
	}
	if clockKnown {
		info.ClockOffsetSeconds = int(c.offset.Round(time.Second) / time.Second)
		if c.offset > clockWarnLimit || c.offset < -clockWarnLimit {
			info.Warnings = append(info.Warnings, fmt.Sprintf(
				"The camera's clock is %s off from this server's. Set the camera to get its time from an NTP server, so the time shown in the picture matches the recordings.",
				offsetText(c.offset)))
		}
	}

	var di struct {
		R struct {
			Manufacturer, Model, FirmwareVersion, SerialNumber, HardwareId string
		} `xml:"GetDeviceInformationResponse"`
	}
	if err := c.call(ctx, dev, nsDevice+"/GetDeviceInformation", `<tds:GetDeviceInformation xmlns:tds="`+nsDevice+`"/>`, true, &di); err != nil {
		info.Error = describe(err)
		return info
	}
	info.Manufacturer = strings.TrimSpace(di.R.Manufacturer)
	info.Model = strings.TrimSpace(di.R.Model)
	info.Firmware = strings.TrimSpace(di.R.FirmwareVersion)
	info.SerialNumber = strings.TrimSpace(di.R.SerialNumber)
	info.HardwareID = strings.TrimSpace(di.R.HardwareId)

	media, err := c.mediaURL(ctx, dev)
	if err != nil {
		info.Error = describe(err)
		return info
	}
	media = sameHost(media, dev)

	var gp struct {
		R struct {
			Profiles []struct {
				Token string `xml:"token,attr"`
				Name  string `xml:"Name"`
				VSC   struct {
					SourceToken string `xml:"SourceToken"`
				} `xml:"VideoSourceConfiguration"`
				VEC *struct {
					Encoding   string `xml:"Encoding"`
					Resolution struct {
						Width  int `xml:"Width"`
						Height int `xml:"Height"`
					} `xml:"Resolution"`
					RateControl struct {
						FrameRateLimit float64 `xml:"FrameRateLimit"`
						BitrateLimit   int     `xml:"BitrateLimit"`
					} `xml:"RateControl"`
				} `xml:"VideoEncoderConfiguration"`
				AEC *struct {
					Encoding string `xml:"Encoding"`
				} `xml:"AudioEncoderConfiguration"`
			} `xml:"Profiles"`
		} `xml:"GetProfilesResponse"`
	}
	if err := c.call(ctx, media, nsMedia+"/GetProfiles", `<trt:GetProfiles xmlns:trt="`+nsMedia+`"/>`, true, &gp); err != nil {
		info.Error = describe(err)
		return info
	}
	if len(gp.R.Profiles) > maxProfiles {
		info.Warnings = append(info.Warnings, fmt.Sprintf("The camera has %d stream profiles; only the first %d are shown.", len(gp.R.Profiles), maxProfiles))
		gp.R.Profiles = gp.R.Profiles[:maxProfiles]
	}
	for _, p := range gp.R.Profiles {
		pr := Profile{Token: p.Token, Name: strings.TrimSpace(p.Name), source: p.VSC.SourceToken}
		if p.VEC == nil {
			continue // audio-only or metadata profile: nothing to record
		}
		pr.VideoCodec = codecName(p.VEC.Encoding)
		pr.Width, pr.Height = p.VEC.Resolution.Width, p.VEC.Resolution.Height
		pr.FPS = p.VEC.RateControl.FrameRateLimit
		pr.BitrateKbps = p.VEC.RateControl.BitrateLimit
		if p.AEC != nil {
			pr.AudioCodec = audioName(p.AEC.Encoding)
		}
		uri, err := c.streamURI(ctx, media, p.Token)
		if err != nil {
			if errors.Is(err, ErrAuth) {
				info.Error = describe(err)
				return info
			}
			pr.Error = describe(err)
		} else if parts, perr := config.ParseRTSPURL(uri); perr != nil {
			pr.Error = "The camera gave a stream address that is not rtsp://: " + uri
		} else {
			if ip := net.ParseIP(parts.Host); ip != nil && (ip.IsUnspecified() || ip.IsLoopback()) {
				if du, err := url.Parse(dev); err == nil {
					parts.Host = du.Hostname()
				}
			}
			pr.Host, pr.Port, pr.Path = parts.Host, parts.Port, parts.Path
			pr.RTSPURL = "rtsp://" + net.JoinHostPort(parts.Host, strconv.Itoa(parts.Port)) + parts.Path
		}
		info.Profiles = append(info.Profiles, pr)
	}
	if len(info.Profiles) == 0 {
		info.Error = "The camera answered but offers no video stream profiles."
		return info
	}
	info.MainProfile, info.SubProfile = choose(info.Profiles)
	if info.MainProfile == "" {
		info.Warnings = append(info.Warnings, "None of the camera's streams is H.264 or H.265, which ButterCams records. Change the video encoding in the camera.")
	}
	info.OK = true
	return info
}

// mediaURL finds the media service address: from GetCapabilities, which
// every Profile S camera answers, else from GetServices.
func (c *client) mediaURL(ctx context.Context, dev string) (string, error) {
	var caps struct {
		R struct {
			C struct {
				Media struct {
					XAddr string `xml:"XAddr"`
				} `xml:"Media"`
			} `xml:"Capabilities"`
		} `xml:"GetCapabilitiesResponse"`
	}
	err := c.call(ctx, dev, nsDevice+"/GetCapabilities",
		`<tds:GetCapabilities xmlns:tds="`+nsDevice+`"><tds:Category>Media</tds:Category></tds:GetCapabilities>`, true, &caps)
	if errors.Is(err, ErrAuth) {
		return "", err
	}
	if err == nil {
		if x := strings.TrimSpace(caps.R.C.Media.XAddr); x != "" {
			return x, nil
		}
	}
	var svc struct {
		R struct {
			Service []struct {
				Namespace string `xml:"Namespace"`
				XAddr     string `xml:"XAddr"`
			} `xml:"Service"`
		} `xml:"GetServicesResponse"`
	}
	if err := c.call(ctx, dev, nsDevice+"/GetServices",
		`<tds:GetServices xmlns:tds="`+nsDevice+`"><tds:IncludeCapability>false</tds:IncludeCapability></tds:GetServices>`, true, &svc); err != nil {
		return "", err
	}
	for _, s := range svc.R.Service {
		if strings.TrimSpace(s.Namespace) == nsMedia && strings.TrimSpace(s.XAddr) != "" {
			return strings.TrimSpace(s.XAddr), nil
		}
	}
	return "", errors.New("the camera does not offer the ONVIF media service (Profile S), so it cannot list its streams")
}

func (c *client) streamURI(ctx context.Context, media, token string) (string, error) {
	var r struct {
		R struct {
			M struct {
				URI string `xml:"Uri"`
			} `xml:"MediaUri"`
		} `xml:"GetStreamUriResponse"`
	}
	body := `<trt:GetStreamUri xmlns:trt="` + nsMedia + `" xmlns:tt="` + nsSchema + `">` +
		`<trt:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream><tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trt:StreamSetup>` +
		`<trt:ProfileToken>` + xmlEscape(token) + `</trt:ProfileToken></trt:GetStreamUri>`
	if err := c.call(ctx, media, nsMedia+"/GetStreamUri", body, true, &r); err != nil {
		return "", err
	}
	uri := strings.TrimSpace(r.R.M.URI)
	if uri == "" {
		return "", errors.New("the camera gave no stream address for this profile")
	}
	return uri, nil
}

// sameHost replaces the host of a service address with the one the device
// service was reached on, when the camera reports an address that cannot
// be right (0.0.0.0, a loopback address). Cameras behind NAT or with a
// stale address do this.
func sameHost(service, dev string) string {
	su, err1 := url.Parse(service)
	du, err2 := url.Parse(dev)
	if err1 != nil || err2 != nil || su.Host == "" {
		return dev
	}
	ip := net.ParseIP(su.Hostname())
	if ip != nil && (ip.IsUnspecified() || ip.IsLoopback()) {
		port := su.Port()
		if port == "" {
			su.Host = du.Hostname()
		} else {
			su.Host = net.JoinHostPort(du.Hostname(), port)
		}
	}
	return su.String()
}

// choose suggests the profile to record (the largest H.264 or H.265 one) and
// one for the live grid (the smallest other H.264 one of the same video
// source on the same RTSP host and port, so it fits subStreamPath).
func choose(ps []Profile) (main, sub string) {
	idx := make([]int, 0, len(ps))
	for i, p := range ps {
		if p.RTSPURL != "" && (p.VideoCodec == "h264" || p.VideoCodec == "h265") {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return "", ""
	}
	area := func(p Profile) int { return p.Width * p.Height }
	sort.SliceStable(idx, func(a, b int) bool { return area(ps[idx[a]]) > area(ps[idx[b]]) })
	m := ps[idx[0]]
	for k := len(idx) - 1; k > 0; k-- {
		s := ps[idx[k]]
		if s.VideoCodec == "h264" && area(s) < area(m) && s.Host == m.Host && s.Port == m.Port &&
			s.Path != m.Path && (m.source == "" || s.source == "" || s.source == m.source) {
			return m.Token, s.Token
		}
	}
	return m.Token, ""
}

func codecName(enc string) string {
	switch strings.ToUpper(strings.TrimSpace(enc)) {
	case "H264":
		return "h264"
	case "H265", "HEVC":
		return "h265"
	case "JPEG":
		return "jpeg"
	case "MPEG4":
		return "mpeg4"
	}
	return strings.TrimSpace(enc)
}

func audioName(enc string) string {
	switch strings.ToUpper(strings.TrimSpace(enc)) {
	case "G711":
		return "G.711"
	case "G726":
		return "G.726"
	case "AAC":
		return "aac"
	}
	return strings.TrimSpace(enc)
}

// describe turns an error into a sentence for the camera form.
func describe(err error) string {
	if errors.Is(err, ErrAuth) {
		return "The camera refused the user name or password for ONVIF. Some cameras (Hikvision among them) keep a separate list of ONVIF users: add one in the camera's settings, or enter its user name and password here."
	}
	s := err.Error()
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

func offsetText(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	d = d.Round(time.Second)
	if d >= time.Hour {
		return fmt.Sprintf("%.1f hours", d.Hours())
	}
	if d >= time.Minute {
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	return fmt.Sprintf("%d seconds", int(d.Seconds()))
}
