package onvif

import (
	"context"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jxburros/buttercams/test/simulator"
)

func camera() *simulator.ONVIFDevice {
	return &simulator.ONVIFDevice{
		Manufacturer: "Acme", Model: "Cam-4K", Firmware: "1.2.3", Serial: "SN1",
		Username: "admin", Password: "s3cret&<",
		Profiles: []ONVIFProfileAlias{
			{Token: "sub", Name: "Sub", Encoding: "H264", Width: 640, Height: 360, FPS: 15, URI: "rtsp://192.168.1.50:554/Streaming/Channels/102?transportmode=unicast"},
			{Token: "main", Name: "Main", Encoding: "H265", Width: 3840, Height: 2160, FPS: 25, URI: "rtsp://admin:pw@192.168.1.50:554/Streaming/Channels/101"},
			{Token: "mjpeg", Name: "Third", Encoding: "JPEG", Width: 320, Height: 240, FPS: 5, URI: "rtsp://192.168.1.50:554/Streaming/Channels/103"},
		},
	}
}

// ONVIFProfileAlias keeps the table above short.
type ONVIFProfileAlias = simulator.ONVIFProfile

func target(srv *httptest.Server, user, pass string) Target {
	return Target{ServiceURL: srv.URL + "/onvif/device_service", Username: user, Password: pass}
}

func TestQueryWithWSSecurity(t *testing.T) {
	dev := camera()
	srv := httptest.NewServer(dev)
	defer srv.Close()
	info := Query(context.Background(), target(srv, "admin", "s3cret&<"))
	if !info.OK {
		t.Fatalf("query failed: %s", info.Error)
	}
	if info.Manufacturer != "Acme" || info.Model != "Cam-4K" || info.Firmware != "1.2.3" || info.SerialNumber != "SN1" {
		t.Fatalf("device information: %+v", info)
	}
	if len(info.Profiles) != 3 {
		t.Fatalf("profiles: %+v", info.Profiles)
	}
	if info.MainProfile != "main" || info.SubProfile != "sub" {
		t.Fatalf("suggested main %q sub %q", info.MainProfile, info.SubProfile)
	}
	var main Profile
	for _, p := range info.Profiles {
		if p.Token == "main" {
			main = p
		}
	}
	if main.VideoCodec != "h265" || main.Width != 3840 || main.Host != "192.168.1.50" || main.Port != 554 || main.Path != "/Streaming/Channels/101" {
		t.Fatalf("main profile: %+v", main)
	}
	if strings.Contains(main.RTSPURL, "pw") || main.RTSPURL != "rtsp://192.168.1.50:554/Streaming/Channels/101" {
		t.Fatalf("stream address must not carry credentials: %q", main.RTSPURL)
	}
}

func TestQueryWrongPassword(t *testing.T) {
	srv := httptest.NewServer(camera())
	defer srv.Close()
	info := Query(context.Background(), target(srv, "admin", "wrong"))
	if info.OK || !strings.Contains(info.Error, "refused the user name or password") {
		t.Fatalf("want an authentication error, got ok=%v %q", info.OK, info.Error)
	}
}

func TestQueryHTTPDigest(t *testing.T) {
	dev := camera()
	dev.HTTPDigest = true
	srv := httptest.NewServer(dev)
	defer srv.Close()
	info := Query(context.Background(), target(srv, "admin", "s3cret&<"))
	if !info.OK {
		t.Fatalf("query failed: %s", info.Error)
	}
	dev2 := camera()
	dev2.HTTPDigest = true
	srv2 := httptest.NewServer(dev2)
	defer srv2.Close()
	if info := Query(context.Background(), target(srv2, "admin", "nope")); info.OK || !strings.Contains(info.Error, "refused") {
		t.Fatalf("want an authentication error, got %+v", info)
	}
}

func TestQueryCameraClockOff(t *testing.T) {
	dev := camera()
	dev.ClockOffset = -2 * time.Hour // a token with our time would be refused
	srv := httptest.NewServer(dev)
	defer srv.Close()
	info := Query(context.Background(), target(srv, "admin", "s3cret&<"))
	if !info.OK {
		t.Fatalf("query failed: %s", info.Error)
	}
	if info.ClockOffsetSeconds > -7100 || info.ClockOffsetSeconds < -7300 {
		t.Fatalf("clock offset %d", info.ClockOffsetSeconds)
	}
	if len(info.Warnings) == 0 || !strings.Contains(info.Warnings[0], "clock") {
		t.Fatalf("want a clock warning, got %v", info.Warnings)
	}
}

func TestQueryGetServicesAndBadMediaHost(t *testing.T) {
	dev := camera()
	dev.NoCapabilities = true
	dev.MediaHost = "0.0.0.0"
	srv := httptest.NewServer(dev)
	defer srv.Close()
	info := Query(context.Background(), target(srv, "admin", "s3cret&<"))
	if !info.OK {
		t.Fatalf("query failed: %s (calls %v)", info.Error, dev.Calls())
	}
	found := false
	for _, c := range dev.Calls() {
		found = found || c == "GetServices"
	}
	if !found {
		t.Fatalf("GetServices was not asked: %v", dev.Calls())
	}
}

func TestQueryNoONVIF(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().(*net.TCPAddr)
	ln.Close() // nothing listens there now
	info := Query(context.Background(), Target{Host: "127.0.0.1", Port: addr.Port})
	if info.OK || !strings.Contains(info.Error, "refused") {
		t.Fatalf("want connection refused, got %+v", info)
	}
	if info.ServiceURL != "http://127.0.0.1:"+strconv.Itoa(addr.Port)+"/onvif/device_service" {
		t.Fatalf("service URL %q", info.ServiceURL)
	}
	if info := Query(context.Background(), Target{}); info.OK || info.Error == "" {
		t.Fatalf("want an error without host")
	}
	if info := Query(context.Background(), Target{ServiceURL: "ftp://x"}); info.OK || !strings.Contains(info.Error, "http://") {
		t.Fatalf("want a scheme error, got %q", info.Error)
	}
}

func TestChooseKeepsSubOnSameSource(t *testing.T) {
	ps := []Profile{
		{Token: "a1", VideoCodec: "h264", Width: 1920, Height: 1080, Host: "h", Port: 554, Path: "/a/1", RTSPURL: "x", source: "A"},
		{Token: "b2", VideoCodec: "h264", Width: 352, Height: 288, Host: "h", Port: 554, Path: "/b/2", RTSPURL: "x", source: "B"},
		{Token: "a2", VideoCodec: "h264", Width: 640, Height: 480, Host: "h", Port: 554, Path: "/a/2", RTSPURL: "x", source: "A"},
	}
	if m, s := choose(ps); m != "a1" || s != "a2" {
		t.Fatalf("main %q sub %q", m, s)
	}
	if m, s := choose(ps[:1]); m != "a1" || s != "" {
		t.Fatalf("one profile: main %q sub %q", m, s)
	}
}

func TestDiscoverAnswers(t *testing.T) {
	responder, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer responder.Close()
	go simulator.ServeDiscovery(responder, []simulator.DiscoveryEntry{
		{UUID: "1111", XAddrs: []string{"http://[fe80::1]/onvif/device_service", "https://192.168.1.50/onvif/device_service", "http://192.168.1.50:8080/onvif/device_service"}, Name: "Front Door", Model: "DS-2CD2143"},
		{UUID: "2222", XAddrs: []string{"http://192.168.1.51/onvif/device_service"}, Name: "Yard", Model: "IPC"},
	})
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	devs, err := probe(context.Background(), conn, responder.LocalAddr(), 700*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 2 {
		t.Fatalf("want 2 devices (answers to both probes merged), got %+v", devs)
	}
	sortDevices(devs)
	d := devs[0]
	if d.Address != "urn:uuid:1111" || d.ServiceURL != "http://192.168.1.50:8080/onvif/device_service" || d.Host != "192.168.1.50" || d.Port != 8080 {
		t.Fatalf("device: %+v", d)
	}
	if d.Name != "Front Door" || d.Hardware != "DS-2CD2143" || d.From != "127.0.0.1" {
		t.Fatalf("scopes: %+v", d)
	}
	if devs[1].Port != 80 {
		t.Fatalf("default port: %+v", devs[1])
	}
}

func TestProbeIgnoresOtherAnswers(t *testing.T) {
	msg := `<Envelope><Header><RelatesTo>uuid:someone-else</RelatesTo></Header><Body><ProbeMatches><ProbeMatch>` +
		`<EndpointReference><Address>urn:uuid:9</Address></EndpointReference><XAddrs>http://10.0.0.9/onvif/device_service</XAddrs>` +
		`</ProbeMatch></ProbeMatches></Body></Envelope>`
	if got := parseProbeMatches([]byte(msg), map[string]bool{"uuid:mine": true}); len(got) != 0 {
		t.Fatalf("answer to another probe was taken: %+v", got)
	}
	if got := parseProbeMatches([]byte(strings.Replace(msg, "someone-else", "mine", 1)), map[string]bool{"uuid:mine": true}); len(got) != 1 {
		t.Fatalf("our answer was not taken: %+v", got)
	}
	if got := parseProbeMatches([]byte("not xml"), nil); got != nil {
		t.Fatalf("garbage: %+v", got)
	}
}

func TestDiscoverDoesNotFail(t *testing.T) {
	// On the real network this finds whatever is there (usually nothing in
	// CI); it must return quickly and never panic.
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res := Discover(ctx, 300*time.Millisecond)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if res.Devices == nil || res.Interfaces == nil || res.Warnings == nil {
		t.Fatalf("lists must not be nil: %+v", res)
	}
}
