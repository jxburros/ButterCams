// Command camsim runs the camera simulator: any number of looping RTSP
// streams that behave like IP cameras, including the awkward ones.
//
//	camsim --count 60 --pad 33000              sixty 4 Mbit/s H.264 cameras
//	camsim --video h265 --audio pcmu           H.265 with G.711 audio
//	camsim --single-session --keyint 4         cameras that refuse a second session
//	camsim --stall-every 5m --stall-for 20s    streams that stall at random
//	camsim --user admin --password secret      cameras that require a login
//	camsim --sub                               add a low-resolution sub stream to each
//	camsim --sub --sub-video h265              … an H.265 one
//	camsim --sub --sub-refuse                  … one that refuses connections
//	camsim --sub --onvif-port 8080 --discovery ONVIF on ports 8080…, answering searches
//
// Streams are served at rtsp://<listen>/cam1 … /camN, sub streams at
// rtsp://<listen>/cam1/sub … /camN/sub.
package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jxburros/buttercams/test/simulator"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8554", "address to listen on")
	count := flag.Int("count", 1, "number of cameras")
	video := flag.String("video", "h264", "video codec: h264, h265 or mjpeg (unsupported by ButterCams)")
	audio := flag.String("audio", "none", "audio codec: none, aac, opus, pcmu, pcma, g726 or speex (unsupported)")
	keyint := flag.Int("keyint", 1, "keyframe interval in seconds: 1 or 4 (H.264 only)")
	single := flag.Bool("single-session", false, "refuse a second concurrent session per camera")
	user := flag.String("user", "", "require this user name")
	password := flag.String("password", "", "require this password")
	stallEvery := flag.Duration("stall-every", 0, "average time between random stalls (0 = never)")
	stallFor := flag.Duration("stall-for", 15*time.Second, "length of a random stall")
	pad := flag.Int("pad", 0, "filler bytes added to every frame (33000 is about 4 Mbit/s)")
	sub := flag.Bool("sub", false, "also serve a low-resolution sub stream at /camN/sub")
	subVideo := flag.String("sub-video", "h264", "codec of the sub stream: h264 or h265")
	subRefuse := flag.Bool("sub-refuse", false, "the sub stream refuses every connection")
	onvifPort := flag.Int("onvif-port", 0, "serve ONVIF for camera N on this port + N - 1 (0 = no ONVIF)")
	discovery := flag.Bool("discovery", false, "answer ONVIF WS-Discovery searches (needs --onvif-port)")
	flag.Parse()

	var streams []simulator.Stream
	for i := 1; i <= *count; i++ {
		streams = append(streams, simulator.Stream{
			Path: fmt.Sprintf("/cam%d", i), Video: *video, Audio: *audio,
			KeyframeInterval: time.Duration(*keyint) * time.Second, SingleSession: *single,
			Username: *user, Password: *password, StallEvery: *stallEvery, StallFor: *stallFor, PadBytes: *pad,
		})
		if *sub {
			streams = append(streams, simulator.Stream{
				Path: simulator.SubPath(fmt.Sprintf("/cam%d", i)), Video: *subVideo, Small: *subVideo == "h264",
				Refuse: *subRefuse, Username: *user, Password: *password,
			})
		}
	}
	srv, err := simulator.Start(*listen, streams)
	if err != nil {
		fmt.Fprintln(os.Stderr, "camsim:", err)
		os.Exit(1)
	}
	fmt.Printf("camsim: %d camera(s) at rtsp://%s/cam1 … /cam%d\n", *count, srv.Addr(), *count)
	if *onvifPort > 0 {
		serveONVIF(srv.Addr(), *onvifPort, *count, *sub, *video, *user, *password, *discovery)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	srv.Close()
}

// serveONVIF gives each simulated camera an ONVIF device service.
func serveONVIF(rtspAddr string, base, count int, sub bool, video, user, password string, discovery bool) {
	host, _, _ := net.SplitHostPort(rtspAddr)
	enc := map[string]string{"h264": "H264", "h265": "H265", "mjpeg": "JPEG"}[video]
	var entries []simulator.DiscoveryEntry
	for i := 1; i <= count; i++ {
		path := fmt.Sprintf("/cam%d", i)
		dev := &simulator.ONVIFDevice{
			Manufacturer: "camsim", Model: "Simulated " + strings.ToUpper(video), Firmware: "1.0", Serial: strconv.Itoa(i),
			Username: user, Password: password,
			Profiles: []simulator.ONVIFProfile{{Token: "main", Name: "Main stream", Encoding: enc, Width: 1280, Height: 720, FPS: 25, URI: "rtsp://" + rtspAddr + path}},
		}
		if sub {
			dev.Profiles = append(dev.Profiles, simulator.ONVIFProfile{Token: "sub", Name: "Sub stream", Encoding: "H264", Width: 320, Height: 180, FPS: 25, URI: "rtsp://" + rtspAddr + simulator.SubPath(path)})
		}
		addr := net.JoinHostPort(host, strconv.Itoa(base+i-1))
		go func() {
			if err := http.ListenAndServe(addr, dev); err != nil {
				fmt.Fprintln(os.Stderr, "camsim: onvif:", err)
			}
		}()
		entries = append(entries, simulator.DiscoveryEntry{
			UUID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), Name: fmt.Sprintf("Sim camera %d", i), Model: "camsim",
			XAddrs: []string{"http://" + addr + "/onvif/device_service"},
		})
	}
	fmt.Printf("camsim: ONVIF at http://%s:%d/onvif/device_service …\n", host, base)
	if discovery {
		conn, err := simulator.ListenDiscovery()
		if err != nil {
			fmt.Fprintln(os.Stderr, "camsim: discovery:", err)
			return
		}
		go simulator.ServeDiscovery(conn, entries)
		fmt.Println("camsim: answering ONVIF searches")
	}
}
