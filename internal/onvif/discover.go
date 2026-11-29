package onvif

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

// DiscoveryWait is how long a search listens for answers. WS-Discovery lets
// a device wait up to 500 ms before it answers; slow cameras take longer.
const DiscoveryWait = 3 * time.Second

// wsDiscoveryAddr is the WS-Discovery multicast group and port.
var wsDiscoveryAddr = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702}

// maxDevices caps one search's answers.
const maxDevices = 1024

// Device is an ONVIF device that answered a search.
type Device struct {
	// Address is the device's WS-Discovery endpoint reference, usually
	// urn:uuid:…; it stays the same when the device's IP address changes.
	Address string `json:"address"`
	// ServiceURL is the device service address to query (the first usable
	// XAddr); Host and Port are taken from it.
	ServiceURL  string   `json:"serviceUrl"`
	ServiceURLs []string `json:"serviceUrls"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	// Name, Hardware and Location come from the device's ONVIF scopes.
	Name     string `json:"name"`
	Hardware string `json:"hardware"`
	Location string `json:"location"`
	// Types are the device types it announced, such as
	// NetworkVideoTransmitter.
	Types []string `json:"types"`
	// From is the address its answer came from.
	From string `json:"from"`
}

// Result is the outcome of one search.
type Result struct {
	Devices []Device `json:"devices"`
	// Interfaces are the local IPv4 addresses the search was sent from.
	Interfaces []string `json:"interfaces"`
	Warnings   []string `json:"warnings"`
}

// Discover searches the local networks for ONVIF devices with WS-Discovery:
// it sends a Probe to the multicast group from every IPv4 interface and
// collects the answers for wait. Multicast does not cross routers, so only
// cameras on the server's own subnets answer.
func Discover(ctx context.Context, wait time.Duration) Result {
	res := Result{Devices: []Device{}, Interfaces: []string{}, Warnings: []string{}}
	ifaces, err := net.Interfaces()
	if err != nil {
		res.Warnings = append(res.Warnings, "The network interfaces could not be listed: "+err.Error())
		return res
	}
	type sender struct {
		conn *net.UDPConn
		ip   string
	}
	var senders []sender
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ipn.IP})
			if err != nil {
				res.Warnings = append(res.Warnings, "Could not search from "+ipn.IP.String()+": "+err.Error())
				continue
			}
			pc := ipv4.NewPacketConn(conn)
			ifc := ifi
			_ = pc.SetMulticastInterface(&ifc)
			_ = pc.SetMulticastTTL(1)
			senders = append(senders, sender{conn, ipn.IP.String()})
		}
	}
	if len(senders) == 0 {
		res.Warnings = append(res.Warnings, "This server has no network interface that can search for cameras.")
		return res
	}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		seen = map[string]int{}
	)
	for _, s := range senders {
		res.Interfaces = append(res.Interfaces, s.ip)
		wg.Add(1)
		go func(s sender) {
			defer wg.Done()
			devs, err := probe(ctx, s.conn, wsDiscoveryAddr, wait)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.Warnings = append(res.Warnings, "The search from "+s.ip+" failed: "+err.Error())
			}
			for _, d := range devs {
				res.Devices = merge(res.Devices, seen, d)
			}
		}(s)
	}
	wg.Wait()
	sortDevices(res.Devices)
	return res
}

// merge adds d unless a device with the same endpoint address is there.
func merge(list []Device, seen map[string]int, d Device) []Device {
	key := d.Address
	if key == "" {
		key = d.ServiceURL
	}
	if _, ok := seen[key]; ok || len(list) >= maxDevices {
		return list
	}
	seen[key] = len(list)
	return append(list, d)
}

func sortDevices(ds []Device) {
	sort.SliceStable(ds, func(a, b int) bool {
		ia, ib := net.ParseIP(ds[a].Host).To4(), net.ParseIP(ds[b].Host).To4()
		if ia != nil && ib != nil {
			return string(ia) < string(ib)
		}
		return ds[a].Host < ds[b].Host
	})
}

// probe sends Probes from conn to target and reads answers until wait has
// passed or ctx ends. It closes conn.
func probe(ctx context.Context, conn net.PacketConn, target net.Addr, wait time.Duration) ([]Device, error) {
	defer conn.Close()
	deadline := time.Now().Add(wait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	// Two Probes: most cameras answer the first, some only the second.
	// UDP may lose one, so each is sent twice.
	ids := map[string]bool{}
	var sendErr error
	for _, types := range []string{
		`<d:Types xmlns:dn="http://www.onvif.org/ver10/network/wsdl">dn:NetworkVideoTransmitter</d:Types>`,
		`<d:Types xmlns:tds="http://www.onvif.org/ver10/device/wsdl">tds:Device</d:Types>`,
	} {
		id := "uuid:" + newUUID()
		ids[id] = true
		msg := probeMessage(id, types)
		for range 2 {
			if _, err := conn.WriteTo(msg, target); err != nil {
				sendErr = err
			}
		}
	}

	seen := map[string]int{}
	var out []Device
	buf := make([]byte, 64<<10)
	for {
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				break
			}
			if errors.Is(err, net.ErrClosed) {
				break
			}
			continue
		}
		for _, d := range parseProbeMatches(buf[:n], ids) {
			if f, ok := from.(*net.UDPAddr); ok {
				d.From = f.IP.String()
				if d.Host == "" {
					d.Host = d.From
				}
			}
			out = merge(out, seen, d)
		}
	}
	if len(out) == 0 && sendErr != nil {
		return nil, sendErr
	}
	return out, nil
}

func probeMessage(id, types string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery">` +
		`<s:Header><a:Action s:mustUnderstand="1">http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</a:Action>` +
		`<a:MessageID>` + id + `</a:MessageID>` +
		`<a:ReplyTo><a:Address>http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</a:Address></a:ReplyTo>` +
		`<a:To s:mustUnderstand="1">urn:schemas-xmlsoap-org:ws:2005:04:discovery</a:To></s:Header>` +
		`<s:Body><d:Probe>` + types + `</d:Probe></s:Body></s:Envelope>`)
}

// parseProbeMatches reads a ProbeMatches message. Answers to other
// messages than ours are ignored when they say what they answer.
func parseProbeMatches(data []byte, ids map[string]bool) []Device {
	var env struct {
		Header struct {
			RelatesTo string `xml:"RelatesTo"`
		} `xml:"Header"`
		Body struct {
			PM struct {
				Matches []struct {
					EPR struct {
						Address string `xml:"Address"`
					} `xml:"EndpointReference"`
					Types  string `xml:"Types"`
					Scopes string `xml:"Scopes"`
					XAddrs string `xml:"XAddrs"`
				} `xml:"ProbeMatch"`
			} `xml:"ProbeMatches"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(data, &env); err != nil {
		return nil
	}
	if rel := strings.TrimSpace(env.Header.RelatesTo); rel != "" && !ids[rel] && !ids["uuid:"+strings.TrimPrefix(rel, "urn:uuid:")] {
		return nil
	}
	var out []Device
	for _, m := range env.Body.PM.Matches {
		d := Device{Address: strings.TrimSpace(m.EPR.Address), ServiceURLs: []string{}, Types: []string{}}
		for _, t := range strings.Fields(m.Types) {
			if _, local, ok := strings.Cut(t, ":"); ok {
				t = local
			}
			d.Types = append(d.Types, t)
		}
		for _, x := range strings.Fields(m.XAddrs) {
			u, err := url.Parse(x)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				continue
			}
			d.ServiceURLs = append(d.ServiceURLs, u.String())
		}
		d.ServiceURL = pickXAddr(d.ServiceURLs)
		if d.ServiceURL != "" {
			u, _ := url.Parse(d.ServiceURL)
			d.Host = u.Hostname()
			d.Port, _ = strconv.Atoi(u.Port())
			if d.Port == 0 {
				d.Port = 80
				if u.Scheme == "https" {
					d.Port = 443
				}
			}
		}
		for _, s := range strings.Fields(m.Scopes) {
			const prefix = "onvif://www.onvif.org/"
			if !strings.HasPrefix(strings.ToLower(s), prefix) {
				continue
			}
			kind, value, _ := strings.Cut(s[len(prefix):], "/")
			if v, err := url.PathUnescape(value); err == nil {
				value = v
			}
			value = strings.TrimSpace(value)
			switch strings.ToLower(kind) {
			case "name":
				d.Name = joinScope(d.Name, value)
			case "hardware":
				d.Hardware = joinScope(d.Hardware, value)
			case "location":
				d.Location = joinScope(d.Location, value)
			}
		}
		if d.Address == "" && d.ServiceURL == "" {
			continue
		}
		out = append(out, d)
	}
	return out
}

func joinScope(have, add string) string {
	if have == "" {
		return add
	}
	if add == "" || strings.Contains(have, add) {
		return have
	}
	return have + " " + add
}

// pickXAddr prefers a plain-HTTP IPv4 address: it needs no certificate and
// it is what most cameras serve best.
func pickXAddr(xs []string) string {
	best, score := "", -1
	for _, x := range xs {
		u, _ := url.Parse(x)
		s := 0
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.To4() != nil && !ip.IsLinkLocalUnicast() {
			s += 2
		}
		if u.Scheme == "http" {
			s++
		}
		if s > score {
			best, score = x, s
		}
	}
	return best
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
