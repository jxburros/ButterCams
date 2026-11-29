package simulator

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

// ONVIFProfile is one media profile of a simulated ONVIF camera.
type ONVIFProfile struct {
	Token    string
	Name     string
	Encoding string // H264, H265, JPEG
	Width    int
	Height   int
	FPS      int
	// URI is the stream address the camera reports; "" fails GetStreamUri.
	URI    string
	Source string
}

// ONVIFDevice simulates the ONVIF device and media services of a camera.
// It is an http.Handler serving /onvif/device_service and
// /onvif/media_service.
type ONVIFDevice struct {
	Manufacturer, Model, Firmware, Serial string
	Username, Password                    string
	// HTTPDigest asks for HTTP digest authentication instead of
	// WS-Security, like some cameras do.
	HTTPDigest bool
	// ClockOffset is how far the camera's clock is off. A WS-Security
	// token more than five minutes from the camera's time is refused.
	ClockOffset time.Duration
	// NoCapabilities makes GetCapabilities fail, so the media service must
	// be found with GetServices.
	NoCapabilities bool
	// MediaHost, when set, replaces the host in the media XAddr (for
	// example "0.0.0.0", as some cameras report).
	MediaHost string
	Profiles  []ONVIFProfile

	mu    sync.Mutex
	calls []string
}

// Calls returns the SOAP operations asked so far.
func (d *ONVIFDevice) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

var opRe = regexp.MustCompile(`<(?:[A-Za-z0-9_]+:)?Body[^>]*>\s*<(?:[A-Za-z0-9_]+:)?([A-Za-z]+)`)

func (d *ONVIFDevice) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	m := opRe.FindSubmatch(body)
	if r.Method != http.MethodPost || m == nil {
		http.Error(w, "not ONVIF", http.StatusNotFound)
		return
	}
	op := string(m[1])
	d.mu.Lock()
	d.calls = append(d.calls, op)
	d.mu.Unlock()

	if op != "GetSystemDateAndTime" && d.Username != "" {
		if d.HTTPDigest {
			if !d.digestOK(r) {
				nonce := make([]byte, 8)
				_, _ = rand.Read(nonce)
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Digest realm="camsim", qop="auth", nonce="%x", algorithm=MD5`, nonce))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		} else if !d.tokenOK(body) {
			fault(w, "ter:NotAuthorized", "Sender not Authorized")
			return
		}
	}
	host := r.Host
	media := "http://" + host + "/onvif/media_service"
	if d.MediaHost != "" {
		_, port, _ := net.SplitHostPort(host)
		media = "http://" + net.JoinHostPort(d.MediaHost, port) + "/onvif/media_service"
	}
	var out string
	switch op {
	case "GetSystemDateAndTime":
		t := time.Now().Add(d.ClockOffset).UTC()
		out = fmt.Sprintf(`<tds:GetSystemDateAndTimeResponse><tds:SystemDateAndTime><tt:DateTimeType>NTP</tt:DateTimeType><tt:UTCDateTime>`+
			`<tt:Time><tt:Hour>%d</tt:Hour><tt:Minute>%d</tt:Minute><tt:Second>%d</tt:Second></tt:Time>`+
			`<tt:Date><tt:Year>%d</tt:Year><tt:Month>%d</tt:Month><tt:Day>%d</tt:Day></tt:Date>`+
			`</tt:UTCDateTime></tds:SystemDateAndTime></tds:GetSystemDateAndTimeResponse>`,
			t.Hour(), t.Minute(), t.Second(), t.Year(), int(t.Month()), t.Day())
	case "GetDeviceInformation":
		out = fmt.Sprintf(`<tds:GetDeviceInformationResponse><tds:Manufacturer>%s</tds:Manufacturer><tds:Model>%s</tds:Model>`+
			`<tds:FirmwareVersion>%s</tds:FirmwareVersion><tds:SerialNumber>%s</tds:SerialNumber><tds:HardwareId>1</tds:HardwareId></tds:GetDeviceInformationResponse>`,
			esc(d.Manufacturer), esc(d.Model), esc(d.Firmware), esc(d.Serial))
	case "GetCapabilities":
		if d.NoCapabilities {
			fault(w, "ter:ActionNotSupported", "Not supported")
			return
		}
		out = `<tds:GetCapabilitiesResponse><tds:Capabilities><tt:Media><tt:XAddr>` + media + `</tt:XAddr></tt:Media></tds:Capabilities></tds:GetCapabilitiesResponse>`
	case "GetServices":
		out = `<tds:GetServicesResponse><tds:Service><tds:Namespace>http://www.onvif.org/ver10/device/wsdl</tds:Namespace><tds:XAddr>http://` + host + `/onvif/device_service</tds:XAddr></tds:Service>` +
			`<tds:Service><tds:Namespace>http://www.onvif.org/ver10/media/wsdl</tds:Namespace><tds:XAddr>` + media + `</tds:XAddr></tds:Service></tds:GetServicesResponse>`
	case "GetProfiles":
		var b strings.Builder
		b.WriteString(`<trt:GetProfilesResponse>`)
		for _, p := range d.Profiles {
			src := p.Source
			if src == "" {
				src = "src0"
			}
			fmt.Fprintf(&b, `<trt:Profiles token="%s" fixed="true"><tt:Name>%s</tt:Name>`+
				`<tt:VideoSourceConfiguration token="vsc"><tt:Name>v</tt:Name><tt:SourceToken>%s</tt:SourceToken></tt:VideoSourceConfiguration>`+
				`<tt:VideoEncoderConfiguration token="vec-%s"><tt:Name>e</tt:Name><tt:Encoding>%s</tt:Encoding>`+
				`<tt:Resolution><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:Resolution>`+
				`<tt:RateControl><tt:FrameRateLimit>%d</tt:FrameRateLimit><tt:EncodingInterval>1</tt:EncodingInterval><tt:BitrateLimit>2048</tt:BitrateLimit></tt:RateControl>`+
				`</tt:VideoEncoderConfiguration></trt:Profiles>`,
				esc(p.Token), esc(p.Name), esc(src), esc(p.Token), esc(p.Encoding), p.Width, p.Height, p.FPS)
		}
		b.WriteString(`</trt:GetProfilesResponse>`)
		out = b.String()
	case "GetStreamUri":
		tm := regexp.MustCompile(`ProfileToken>([^<]*)<`).FindSubmatch(body)
		for _, p := range d.Profiles {
			if tm != nil && string(tm[1]) == p.Token && p.URI != "" {
				out = `<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>` + esc(p.URI) + `</tt:Uri><tt:InvalidAfterConnect>false</tt:InvalidAfterConnect></trt:MediaUri></trt:GetStreamUriResponse>`
			}
		}
		if out == "" {
			fault(w, "ter:InvalidArgVal", "No such profile")
			return
		}
	default:
		fault(w, "ter:ActionNotSupported", "Not supported")
		return
	}
	writeSOAP(w, http.StatusOK, out)
}

func (d *ONVIFDevice) tokenOK(body []byte) bool {
	get := func(tag string) string {
		m := regexp.MustCompile(`<(?:[A-Za-z0-9_]+:)?` + tag + `(?:\s[^>]*)?>([^<]*)<`).FindSubmatch(body)
		if m == nil {
			return ""
		}
		return string(m[1])
	}
	user, digest, nonce64, created := get("Username"), get("Password"), get("Nonce"), get("Created")
	nonce, err := base64.StdEncoding.DecodeString(nonce64)
	if err != nil || user != d.Username {
		return false
	}
	h := sha1.New()
	h.Write(nonce)
	h.Write([]byte(created))
	h.Write([]byte(d.Password))
	if base64.StdEncoding.EncodeToString(h.Sum(nil)) != digest {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return false
	}
	skew := t.Sub(time.Now().Add(d.ClockOffset))
	return skew < 5*time.Minute && skew > -5*time.Minute
}

func (d *ONVIFDevice) digestOK(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Digest ") {
		return false
	}
	p := map[string]string{}
	for _, m := range regexp.MustCompile(`(\w+)=(?:"([^"]*)"|([^,\s]+))`).FindAllStringSubmatch(h, -1) {
		p[m[1]] = m[2] + m[3]
	}
	sum := func(s string) string { x := md5.Sum([]byte(s)); return hex.EncodeToString(x[:]) }
	ha1 := sum(d.Username + ":" + p["realm"] + ":" + d.Password)
	ha2 := sum(r.Method + ":" + p["uri"])
	want := sum(ha1 + ":" + p["nonce"] + ":" + p["nc"] + ":" + p["cnonce"] + ":" + p["qop"] + ":" + ha2)
	return p["username"] == d.Username && p["response"] == want
}

func esc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func fault(w http.ResponseWriter, code, reason string) {
	writeSOAP(w, http.StatusBadRequest, `<s:Fault><s:Code><s:Value>s:Sender</s:Value><s:Subcode><s:Value>`+code+`</s:Value></s:Subcode></s:Code>`+
		`<s:Reason><s:Text xml:lang="en">`+esc(reason)+`</s:Text></s:Reason></s:Fault>`)
}

func writeSOAP(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" `+
		`xmlns:tds="http://www.onvif.org/ver10/device/wsdl" xmlns:trt="http://www.onvif.org/ver10/media/wsdl" `+
		`xmlns:tt="http://www.onvif.org/ver10/schema" xmlns:ter="http://www.onvif.org/ver10/error"><s:Body>`+body+`</s:Body></s:Envelope>`)
}

// DiscoveryEntry is what a simulated device announces in a ProbeMatch.
type DiscoveryEntry struct {
	UUID   string // without urn:uuid:
	XAddrs []string
	Name   string
	Model  string
}

// ServeDiscovery answers WS-Discovery Probes that arrive on conn with one
// ProbeMatch per entry, until conn is closed.
func ServeDiscovery(conn net.PacketConn, entries []DiscoveryEntry) {
	buf := make([]byte, 64<<10)
	idRe := regexp.MustCompile(`MessageID[^>]*>([^<]*)<`)
	for {
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		msg := buf[:n]
		if !strings.Contains(string(msg), "Probe") || strings.Contains(string(msg), "ProbeMatches") {
			continue
		}
		id := ""
		if m := idRe.FindSubmatch(msg); m != nil {
			id = string(m[1])
		}
		for _, e := range entries {
			name := strings.ReplaceAll(e.Name, " ", "%20")
			reply := `<?xml version="1.0" encoding="UTF-8"?><SOAP-ENV:Envelope xmlns:SOAP-ENV="http://www.w3.org/2003/05/soap-envelope" ` +
				`xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" ` +
				`xmlns:dn="http://www.onvif.org/ver10/network/wsdl" xmlns:tds="http://www.onvif.org/ver10/device/wsdl">` +
				`<SOAP-ENV:Header><wsa:MessageID>urn:uuid:` + newSimUUID() + `</wsa:MessageID><wsa:RelatesTo>` + esc(id) + `</wsa:RelatesTo>` +
				`<wsa:To>http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</wsa:To>` +
				`<wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/ProbeMatches</wsa:Action></SOAP-ENV:Header>` +
				`<SOAP-ENV:Body><d:ProbeMatches><d:ProbeMatch><wsa:EndpointReference><wsa:Address>urn:uuid:` + e.UUID + `</wsa:Address></wsa:EndpointReference>` +
				`<d:Types>dn:NetworkVideoTransmitter tds:Device</d:Types>` +
				`<d:Scopes>onvif://www.onvif.org/type/video_encoder onvif://www.onvif.org/Profile/Streaming onvif://www.onvif.org/name/` + esc(name) +
				` onvif://www.onvif.org/hardware/` + esc(e.Model) + ` onvif://www.onvif.org/location/country/test</d:Scopes>` +
				`<d:XAddrs>` + esc(strings.Join(e.XAddrs, " ")) + `</d:XAddrs><d:MetadataVersion>1</d:MetadataVersion></d:ProbeMatch></d:ProbeMatches></SOAP-ENV:Body></SOAP-ENV:Envelope>`
			_, _ = conn.WriteTo([]byte(reply), from)
		}
	}
}

// ListenDiscovery joins the WS-Discovery multicast group on every
// multicast interface, for ServeDiscovery.
func ListenDiscovery() (net.PacketConn, error) {
	c, err := net.ListenPacket("udp4", "0.0.0.0:3702")
	if err != nil {
		return nil, err
	}
	pc := ipv4.NewPacketConn(c)
	group := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250)}
	ifaces, _ := net.Interfaces()
	joined := 0
	for i := range ifaces {
		if ifaces[i].Flags&net.FlagMulticast != 0 && ifaces[i].Flags&net.FlagUp != 0 && pc.JoinGroup(&ifaces[i], group) == nil {
			joined++
		}
	}
	if joined == 0 {
		c.Close()
		return nil, fmt.Errorf("could not join the WS-Discovery group on any interface")
	}
	return c, nil
}

func newSimUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
