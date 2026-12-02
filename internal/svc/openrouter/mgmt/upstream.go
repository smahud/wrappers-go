// Parity: openrouter/src/main.py:3511-3554,562-576 (_mgmt_request, get_agent); aiohttp client_reqrep.ClientResponse.json | OPENROUTER-043
package mgmt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// ProvisioningBase is the hard-coded OpenRouter Provisioning API root. It is deliberately NOT derived from
// OPENROUTER_BASE_URL: management calls never follow the inference base (OPENROUTER-043).
const ProvisioningBase = "https://openrouter.ai/api/v1/keys"

const (
	msgNotEnabled = "OpenRouter management not enabled. Set OPENROUTER_MANAGEMENT_ENABLED=yes and configure OPENROUTER_MANAGEMENT_KEY"
	msgNoKey      = "OPENROUTER_MANAGEMENT_KEY not configured"

	// defaultMaxResponseBytes bounds how much of an upstream answer is read. The Provisioning API returns small
	// JSON documents; the bound only protects the process from a hostile or broken upstream.
	defaultMaxResponseBytes = 32 << 20
)

// reply is a fully rendered local response.
type reply struct {
	status int
	body   []byte
}

// errReply is _error_response({"error": msg}, status): the bare string-valued envelope, counted in the error
// metric like every locally generated error.
func (m *mount) errReply(status int, msg string) *reply {
	o := jsonedit.NewObj()
	_ = o.Set("error", msg)
	b, _ := o.Encode(jsonedit.Starlette)
	if m.d.RecordError != nil {
		m.d.RecordError(status)
	}
	return &reply{status: status, body: b}
}

// request is _mgmt_request. method is the upstream method, path the part after ".../keys/" (empty for the
// collection), body the JSON payload to send (nil: none), query the already formed query string (no "?").
func (m *mount) request(ctx context.Context, method, path string, body []byte, query string) *reply {
	if !m.d.Enabled {
		return m.errReply(http.StatusNotImplemented, msgNotEnabled)
	}
	key := strings.TrimFunc(m.d.env("OPENROUTER_MANAGEMENT_KEY"), isPySpace)
	if key == "" {
		return m.errReply(http.StatusNotImplemented, msgNoKey)
	}
	rep, err := m.roundTrip(ctx, key, method, path, body, query)
	if err != nil {
		m.d.Log.Errorf("[openrouter] Management API error: %s", err.Error())
		return m.errReply(http.StatusBadGateway, err.Error())
	}
	return rep
}

func isPySpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// upstreamTarget builds the request URL the way aiohttp does from the string f"{base}/{path.lstrip('/')}":
// the string is parsed as a URL (so a "?" or "#" inside a path value is a query or fragment delimiter), the path
// is re-quoted and its dot segments are resolved.
func upstreamTarget(base, path, query string) (target string, err error) {
	s := base
	if path != "" {
		s = base + "/" + strings.TrimLeft(path, "/")
	}
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	rawQuery := ""
	if i := strings.IndexByte(s, '?'); i >= 0 {
		rawQuery = queryQuoter.quote(s[i+1:])
		s = s[:i]
	}
	sep := strings.Index(s, "://")
	if sep < 0 {
		return "", fmt.Errorf("Invalid URL: %s", base)
	}
	rest := s[sep+3:]
	host, p := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host, p = rest[:i], rest[i:]
	}
	if host == "" {
		return "", fmt.Errorf("Invalid URL: host is missing: %s", base)
	}
	if p != "" {
		p = normalizePath(pathQuoter.quote(p))
	}
	if query != "" {
		if rawQuery != "" {
			rawQuery += "&"
		}
		rawQuery += query
	}
	target = s[:sep+3] + host + p
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	return target, nil
}

func (m *mount) roundTrip(ctx context.Context, key, method, path string, body []byte, query string) (*reply, error) {
	client, err := m.client()
	if err != nil {
		return nil, err
	}
	target, err := upstreamTarget(m.d.base(), path, query)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "*/*")
	resp, err := client.Do(req)
	if err != nil {
		return nil, unwrapURLError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, m.d.maxResponse()+1))
	if err != nil {
		return nil, unwrapURLError(err)
	}
	if int64(len(data)) > m.d.maxResponse() {
		return nil, errors.New("Response payload is too large")
	}
	finalURL := target
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	rendered, err := decodeJSONResponse(resp.StatusCode, resp.Header.Get("Content-Type"), data, finalURL)
	if err != nil {
		return nil, err
	}
	return &reply{status: resp.StatusCode, body: rendered}, nil
}

// unwrapURLError drops the *url.Error wrapper so the text is the transport error itself (the aiohttp exception
// text names the failure, not the request).
func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

var jsonCTRe = regexp.MustCompile(`^application/(?:[\w.+-]+?\+)?json`)

// decodeJSONResponse is `await resp.json()` followed by JSONResponse(data) rendering: the content type must be
// a JSON type (aiohttp ContentTypeError otherwise), an empty body is None (rendered "null"), the body is decoded
// with the declared charset (default UTF-8), parsed like json.loads and rendered compactly (Starlette).
// Every failure is the text of the corresponding Python exception.
func decodeJSONResponse(status int, contentType string, data []byte, finalURL string) ([]byte, error) {
	ctype := strings.ToLower(contentType)
	if !jsonCTRe.MatchString(ctype) {
		msg := "Attempt to decode JSON with unexpected mimetype: " + ctype
		return nil, fmt.Errorf("%d, message=%s, url=%s", status, model.PyReprStr(msg), model.PyReprStr(finalURL))
	}
	stripped := bytes.Trim(data, " \t\n\r\x0b\x0c")
	if len(stripped) == 0 {
		return []byte("null"), nil
	}
	text, err := decodeCharset(stripped, charsetOf(ctype))
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(text, []byte{0xEF, 0xBB, 0xBF}) {
		return nil, errors.New("Unexpected UTF-8 BOM (decode using utf-8-sig): line 1 column 1 (char 0)")
	}
	out, err := jsonedit.Reformat(text, jsonedit.Starlette)
	if err != nil {
		if errors.Is(err, jsonedit.ErrSurrogate) {
			return nil, errors.New("'utf-8' codec can't encode character: surrogates not allowed")
		}
		return nil, err
	}
	return out, nil
}

// charsetOf extracts the codec name of the charset parameter ("" when absent or unknown), normalised the way
// codecs.lookup(...).name reports the supported codecs.
func charsetOf(ctype string) string {
	parts := strings.Split(ctype, ";")
	for _, p := range parts[1:] {
		kv := strings.SplitN(p, "=", 2)
		if len(kv) != 2 || strings.TrimSpace(kv[0]) != "charset" {
			continue
		}
		v := strings.Trim(strings.TrimSpace(kv[1]), `"`)
		switch strings.NewReplacer("-", "_", " ", "_").Replace(v) {
		case "utf_8", "utf8", "u8", "utf", "utf8_ucs2", "utf8_ucs4", "cp65001":
			return "utf-8"
		case "latin_1", "latin1", "iso8859_1", "iso_8859_1", "8859", "cp819", "l1", "latin", "iso_ir_100":
			return "iso8859-1"
		case "ascii", "us_ascii", "646", "ansi_x3.4_1968", "iso646_us", "us":
			return "ascii"
		}
	}
	return ""
}

// decodeCharset converts the stripped body to UTF-8. Latin-1 and ASCII are decoded as Python does (ASCII rejects
// bytes >= 0x80 with the UnicodeDecodeError text); every other charset, and the default, is UTF-8.
func decodeCharset(b []byte, charset string) ([]byte, error) {
	switch charset {
	case "iso8859-1":
		out := make([]byte, 0, len(b)+len(b)/4)
		for _, c := range b {
			out = append(out, string(rune(c))...)
		}
		return out, nil
	case "ascii":
		for i, c := range b {
			if c >= 0x80 {
				return nil, fmt.Errorf("'ascii' codec can't decode byte 0x%02x in position %d: ordinal not in range(128)", c, i)
			}
		}
	}
	return b, nil
}

// client returns the shared HTTP session, building it from the environment on first use exactly like
// get_agent(): MAX_CONNECTIONS (200), MAX_CONNECTIONS_PER_HOST (100), REQUEST_TIMEOUT_SEC (600) and
// CONNECT_TIMEOUT_SEC (30), each parsed with int(); a malformed value is the ValueError text and the session is
// built again on the next call.
func (m *mount) client() (*http.Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cl != nil {
		return m.cl, nil
	}
	if m.d.Client != nil {
		m.cl = m.d.Client
		return m.cl, nil
	}
	geti := func(name string, def int64) (int64, error) {
		v := m.d.env(name)
		if v == "" {
			return def, nil
		}
		return envfile.PyInt(v)
	}
	maxConns, err := geti("MAX_CONNECTIONS", 200)
	if err != nil {
		return nil, err
	}
	perHost, err := geti("MAX_CONNECTIONS_PER_HOST", 100)
	if err != nil {
		return nil, err
	}
	total, err := geti("REQUEST_TIMEOUT_SEC", 600)
	if err != nil {
		return nil, err
	}
	connect, err := geti("CONNECT_TIMEOUT_SEC", 30)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		// aiohttp does not read proxy variables (trust_env is off) and speaks HTTP/1.1.
		DialContext:         (&net.Dialer{Timeout: time.Duration(connect) * time.Second}).DialContext,
		MaxIdleConns:        int(maxConns),
		MaxConnsPerHost:     int(perHost),
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	m.cl = &http.Client{Transport: tr, Timeout: time.Duration(total) * time.Second}
	return m.cl, nil
}
