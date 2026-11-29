package api

import (
	"net/http/httptest"
	"testing"

	"github.com/jxburros/buttercams/test/simulator"
)

func TestONVIFQuery(t *testing.T) {
	a := newTestAPI(t)
	a.login("admin", "correct horse")
	dev := &simulator.ONVIFDevice{
		Manufacturer: "Acme", Model: "Cam", Username: "admin", Password: "s3cret",
		Profiles: []simulator.ONVIFProfile{
			{Token: "main", Encoding: "H264", Width: 1920, Height: 1080, FPS: 25, URI: "rtsp://192.168.1.50/live/main"},
			{Token: "sub", Encoding: "H264", Width: 640, Height: 360, FPS: 15, URI: "rtsp://192.168.1.50/live/sub"},
		},
	}
	srv := httptest.NewServer(dev)
	defer srv.Close()

	// No host and no address: a field error.
	status, out := a.do("POST", "/cameras/onvif/query", map[string]any{})
	if status != 400 || fieldsOf(out)["host"] == "" {
		t.Fatalf("empty query: %d %v", status, out)
	}
	status, out = a.do("POST", "/cameras/onvif/query", map[string]any{"serviceUrl": "ftp://x"})
	if status != 400 || fieldsOf(out)["serviceUrl"] == "" {
		t.Fatalf("bad address: %d %v", status, out)
	}

	// A saved camera's password is used when none is sent.
	status, out = a.do("POST", "/cameras", map[string]any{"name": "Cam", "host": "192.168.1.50", "port": 554, "path": "/x", "username": "admin", "password": "s3cret"})
	if status != 201 {
		t.Fatalf("create: %d %v", status, out)
	}
	status, out = a.do("POST", "/cameras/onvif/query", map[string]any{"id": "cam", "serviceUrl": srv.URL + "/onvif/device_service", "username": "admin"})
	if status != 200 || out["ok"] != true || out["mainProfile"] != "main" || out["subProfile"] != "sub" || out["model"] != "Cam" {
		t.Fatalf("query: %d %v", status, out)
	}

	// The camera's own failure is a 200 with ok false, like Test connection.
	status, out = a.do("POST", "/cameras/onvif/query", map[string]any{"serviceUrl": srv.URL + "/onvif/device_service", "username": "admin", "password": "wrong"})
	if status != 200 || out["ok"] != false || out["error"] == "" {
		t.Fatalf("wrong password: %d %v", status, out)
	}

}
