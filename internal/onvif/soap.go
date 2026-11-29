// Package onvif asks cameras about themselves over ONVIF (spec 11.4): who
// they are and which RTSP streams they offer, and finds them on the local
// network with WS-Discovery. It only reads; it never changes a camera's
// settings. Nothing here is used by the recorder: the web server calls it
// when an Admin asks, with a time limit.
package onvif

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Namespaces of the services used here.
const (
	nsDevice = "http://www.onvif.org/ver10/device/wsdl"
	nsMedia  = "http://www.onvif.org/ver10/media/wsdl"
	nsSchema = "http://www.onvif.org/ver10/schema"
)

// maxResponse caps what is read from one answer. ONVIF answers are a few
// kilobytes; a camera with many profiles stays well below this.
const maxResponse = 2 << 20

// requestTimeout limits one SOAP call.
const requestTimeout = 8 * time.Second

// ErrAuth means the camera refused the user name or password.
var ErrAuth = errors.New("the camera refused the user name or password")

// client talks SOAP to one camera.
type client struct {
	http     *http.Client
	username string
	password string
	// offset is camera clock minus ours; WS-Security tokens carry the
	// camera's time because many cameras reject a token that is minutes off.
	offset time.Duration
	// digest is set once the camera has asked for HTTP digest
	// authentication; later calls answer it straight away.
	digest *digestChallenge
	nc     int
}

func newClient(username, password string) *client {
	tr := &http.Transport{
		Proxy:                 nil, // cameras are on the local network
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: requestTimeout,
		MaxIdleConnsPerHost:   2,
		// Cameras that offer HTTPS use certificates they made themselves.
		// The password is never sent in clear text either way: both
		// WS-Security and HTTP digest send a hash.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // see above
	}
	return &client{
		http:     &http.Client{Transport: tr, Timeout: requestTimeout},
		username: username,
		password: password,
	}
}

func (c *client) close() { c.http.CloseIdleConnections() }

// envelope wraps body (an XML element) in a SOAP 1.2 envelope, with a
// WS-Security UsernameToken when there is a user name and auth is true.
func (c *client) envelope(body string, auth bool) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString(`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope">`)
	if auth && c.username != "" {
		b.WriteString(`<s:Header>`)
		b.WriteString(usernameToken(c.username, c.password, time.Now().Add(c.offset)))
		b.WriteString(`</s:Header>`)
	}
	b.WriteString(`<s:Body>`)
	b.WriteString(body)
	b.WriteString(`</s:Body></s:Envelope>`)
	return b.Bytes()
}

// usernameToken builds a WS-Security UsernameToken with a password digest:
// Base64(SHA-1(nonce + created + password)).
func usernameToken(username, password string, now time.Time) string {
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	created := now.UTC().Format("2006-01-02T15:04:05.000Z")
	h := sha1.New()
	h.Write(nonce)
	h.Write([]byte(created))
	h.Write([]byte(password))
	digest := base64.StdEncoding.EncodeToString(h.Sum(nil))
	return `<wsse:Security s:mustUnderstand="1" xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd" xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">` +
		`<wsse:UsernameToken><wsse:Username>` + xmlEscape(username) + `</wsse:Username>` +
		`<wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">` + digest + `</wsse:Password>` +
		`<wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">` + base64.StdEncoding.EncodeToString(nonce) + `</wsse:Nonce>` +
		`<wsu:Created>` + created + `</wsu:Created></wsse:UsernameToken></wsse:Security>`
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// soapFault is a SOAP 1.2 (Code/Reason) or SOAP 1.1 (faultcode/faultstring)
// fault.
type soapFault struct {
	Code struct {
		Value   string `xml:"Value"`
		Subcode struct {
			Value   string `xml:"Value"`
			Subcode struct {
				Value string `xml:"Value"`
			} `xml:"Subcode"`
		} `xml:"Subcode"`
	} `xml:"Code"`
	Reason struct {
		Text []string `xml:"Text"`
	} `xml:"Reason"`
	FaultCode   string `xml:"faultcode"`
	FaultString string `xml:"faultstring"`
}

func (f *soapFault) codes() string {
	return strings.Join([]string{f.Code.Value, f.Code.Subcode.Value, f.Code.Subcode.Subcode.Value, f.FaultCode}, " ")
}

func (f *soapFault) text() string {
	for _, t := range f.Reason.Text {
		if t = strings.TrimSpace(t); t != "" {
			return t
		}
	}
	if t := strings.TrimSpace(f.FaultString); t != "" {
		return t
	}
	return strings.TrimSpace(f.codes())
}

// isAuth reports whether a fault means "not authorised".
func (f *soapFault) isAuth() bool {
	all := strings.ToLower(f.codes() + " " + f.text())
	for _, word := range []string{"notauthorized", "not authorized", "failedauthentication", "sender not authorized", "unauthorized", "invalidsecurity"} {
		if strings.Contains(all, word) {
			return true
		}
	}
	return false
}

// FaultError is a SOAP fault the camera answered with.
type FaultError struct{ Text string }

func (e *FaultError) Error() string { return "the camera answered with an error: " + e.Text }

// call posts body to url and decodes the SOAP body into out. auth says
// whether to send credentials (GetSystemDateAndTime is asked without).
func (c *client) call(ctx context.Context, url, action, body string, auth bool, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, data, err := c.post(ctx, url, action, body, auth)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized && auth && c.username != "" && c.digest == nil {
		ch, ok := parseDigest(resp.Header.Values("WWW-Authenticate"))
		if !ok {
			return ErrAuth
		}
		c.digest = &ch
		resp, data, err = c.post(ctx, url, action, body, auth)
		if err != nil {
			return err
		}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrAuth
	}
	var env struct {
		Body struct {
			Fault *soapFault `xml:"Fault"`
			Inner []byte     `xml:",innerxml"`
		} `xml:"Body"`
	}
	if xerr := xml.Unmarshal(data, &env); xerr != nil {
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("the camera answered HTTP %d instead of ONVIF", resp.StatusCode)
		}
		return fmt.Errorf("the camera's answer is not ONVIF: %v", xerr)
	}
	if f := env.Body.Fault; f != nil {
		if f.isAuth() {
			return ErrAuth
		}
		return &FaultError{Text: f.text()}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the camera answered HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	// Decode the body's content; struct tags match local names, so the
	// prefixes each camera chooses do not matter.
	wrapped := append(append([]byte("<x>"), env.Body.Inner...), "</x>"...)
	if err := xml.Unmarshal(wrapped, out); err != nil {
		return fmt.Errorf("the camera's answer could not be read: %v", err)
	}
	return nil
}

func (c *client) post(ctx context.Context, url, action, body string, auth bool) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(c.envelope(body, auth)))
	if err != nil {
		return nil, nil, fmt.Errorf("the ONVIF address %q is not usable", url)
	}
	req.Header.Set("Content-Type", `application/soap+xml; charset=utf-8; action="`+action+`"`)
	if auth && c.digest != nil {
		c.nc++
		req.Header.Set("Authorization", c.digest.answer(c.username, c.password, http.MethodPost, req.URL.RequestURI(), c.nc))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, connError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, nil, connError(err)
	}
	return resp, data, nil
}

// connError turns a network error into a sentence for the camera form.
func connError(err error) error {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return errors.New("the camera did not answer in time")
	case strings.Contains(err.Error(), "connection refused"):
		return errors.New("nothing answers on that port (connection refused); check the ONVIF port and that ONVIF is switched on in the camera")
	case strings.Contains(err.Error(), "no such host"):
		return errors.New("the host name could not be found")
	}
	return fmt.Errorf("the camera could not be reached: %v", err)
}

// ----------------------------------------------------------- HTTP digest

type digestChallenge struct {
	realm, nonce, opaque, algorithm, qop string
}

// parseDigest reads a Digest challenge from WWW-Authenticate headers.
func parseDigest(headers []string) (digestChallenge, bool) {
	for _, h := range headers {
		scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
		if !strings.EqualFold(scheme, "Digest") {
			continue
		}
		var ch digestChallenge
		for _, part := range splitParams(rest) {
			k, v, _ := strings.Cut(part, "=")
			v = strings.Trim(strings.TrimSpace(v), `"`)
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "realm":
				ch.realm = v
			case "nonce":
				ch.nonce = v
			case "opaque":
				ch.opaque = v
			case "algorithm":
				ch.algorithm = v
			case "qop":
				for _, q := range strings.Split(v, ",") {
					if strings.TrimSpace(q) == "auth" {
						ch.qop = "auth"
					}
				}
			}
		}
		if ch.nonce != "" && (ch.algorithm == "" || strings.EqualFold(ch.algorithm, "MD5")) {
			return ch, true
		}
	}
	return digestChallenge{}, false
}

// splitParams splits a comma-separated parameter list, keeping commas
// inside quotes.
func splitParams(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ',' && !quoted:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(out, cur.String())
}

func md5hex(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // HTTP digest is defined with MD5
	return hex.EncodeToString(sum[:])
}

func (ch *digestChallenge) answer(username, password, method, uri string, nc int) string {
	ha1 := md5hex(username + ":" + ch.realm + ":" + password)
	ha2 := md5hex(method + ":" + uri)
	var resp, extra string
	if ch.qop == "auth" {
		cb := make([]byte, 8)
		_, _ = rand.Read(cb)
		cnonce := hex.EncodeToString(cb)
		ncs := fmt.Sprintf("%08x", nc)
		resp = md5hex(ha1 + ":" + ch.nonce + ":" + ncs + ":" + cnonce + ":auth:" + ha2)
		extra = fmt.Sprintf(`, qop=auth, nc=%s, cnonce="%s"`, ncs, cnonce)
	} else {
		resp = md5hex(ha1 + ":" + ch.nonce + ":" + ha2)
	}
	h := fmt.Sprintf(`Digest username="%s", realm="%s", nonce="%s", uri="%s", response="%s"%s`,
		quote(username), quote(ch.realm), quote(ch.nonce), quote(uri), resp, extra)
	if ch.opaque != "" {
		h += fmt.Sprintf(`, opaque="%s"`, quote(ch.opaque))
	}
	if ch.algorithm != "" {
		h += ", algorithm=" + ch.algorithm
	}
	return h
}

func quote(s string) string { return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) }
