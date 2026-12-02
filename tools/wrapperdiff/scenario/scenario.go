// Parity: docs/architecture/CORE_V2_DESIGN.md:297-306 (section 5.5 scenario record) | enabling WP09, owns no contract IDs
// Package scenario defines the executable scenario record shared by the
// scenario generator (tools/scengen), the differential runner
// (tools/wrapperdiff) and the hand-written scenario files of every work package
// (tests/scenarios/<WP>/*.json).
//
// A scenario is plain data: which service to start with which environment and
// how many fake keys, what the mock upstream answers, which client requests to
// send, and how the two sides are compared. Its id is the hash of its canonical
// JSON, so the same scenario always has the same id on every machine.
package scenario

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
)

// Services the runner knows how to start.
var Services = []string{"nvidia-python", "nous", "openrouter"}

// Scenario is one executable differential scenario.
type Scenario struct {
	// ID is the hash of the canonical JSON of every other field (see Finalize).
	// Hand-written scenarios may carry a readable id instead; it is then kept.
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	// Contracts are the ids the scenario ASSERTS: a hand-written scenario whose
	// comparison proves them. A run that passes it is parity evidence for them
	// (results.json is read by contractcov).
	Contracts []string `json:"contracts,omitempty"`
	// Touched are ids the scenario merely exercises (the generator's dimension
	// table). They stratify and label results but never become PASS in results.json.
	Touched []string `json:"contracts_touched,omitempty"`
	Service string   `json:"service"`
	Surface string   `json:"surface,omitempty"`
	Tags    []string `json:"tags,omitempty"`

	// Env overrides the isolated service environment (call-time and boot
	// settings). Variables that name a local credential are rejected.
	Env map[string]string `json:"env,omitempty"`
	// EnvFile, when set, is written as the service env file (WRAPPER_ENV_FILE)
	// and hot reload is enabled (WRAPPER_SKIP_DOTENV unset); Events change it.
	EnvFile map[string]string `json:"env_file,omitempty"`
	// Keys is the number of fake upstream keys (PREFIX_API_KEY_1..N); zero is valid.
	Keys int `json:"keys"`
	// Token is the local BEARER_TOKEN; nil means DefaultToken, "" means unset.
	Token *string `json:"token,omitempty"`

	// Upstream scripts the mock upstream; without steps the model-selected modes apply.
	Upstream []UpStep `json:"upstream,omitempty"`
	// UpstreamPlan re-chunks every upstream response: "", "whole", "bytes",
	// "fixed:N", "random:SEED:MAX", "crlf", "rune", "jsonstring".
	UpstreamPlan string `json:"upstream_plan,omitempty"`

	Requests []Request `json:"requests"`
	// Events are env-file changes applied between requests (hot reload).
	Events []Event `json:"events,omitempty"`
	// Probes are authenticated GET paths read after the last request.
	Probes []string `json:"probes,omitempty"`

	Compare Compare `json:"compare,omitempty"`
	// Isolate starts fresh service processes for this scenario.
	Isolate bool `json:"isolate,omitempty"`
}

// DefaultToken is the local bearer token of scenarios that do not set one.
const DefaultToken = "scenario-local-token"

// Request is one client request.
type Request struct {
	Name    string            `json:"name,omitempty"`
	Method  string            `json:"method,omitempty"` // default POST when a body is present, else GET
	Path    string            `json:"path"`             // including the query string
	Headers map[string]string `json:"headers,omitempty"`
	// ExtraHeaders keeps order and duplicates ([name, value] pairs).
	ExtraHeaders [][2]string `json:"extra_headers,omitempty"`
	// Auth selects the credential: "" or "valid" (Authorization: Bearer <token>),
	// "none", "invalid", "x-api-key", "x-api-key-invalid", "bearer-lower"
	// (scheme in lower case), "raw" (token without scheme), "both-invalid".
	Auth    string          `json:"auth,omitempty"`
	JSON    json.RawMessage `json:"json,omitempty"`
	Body    string          `json:"body,omitempty"`
	BodyB64 string          `json:"body_b64,omitempty"`
	// Chunk sends the body with chunked transfer encoding in pieces of n bytes.
	Chunk int `json:"chunk,omitempty"`
	// DeclareLength overrides the Content-Length header (bytes actually sent differ).
	DeclareLength *int `json:"declare_length,omitempty"`
	// AbortAfter closes the client socket after n response body bytes (0: read all).
	AbortAfter int `json:"abort_after,omitempty"`
	// AbortRST closes with TCP RST instead of FIN.
	AbortRST bool `json:"abort_rst,omitempty"`
	// SlowMs makes the reader sleep between 64 byte reads (slow reader).
	SlowMs int `json:"slow_ms,omitempty"`
	// RawB64 replaces the whole request by these wire bytes.
	RawB64 string `json:"raw_b64,omitempty"`
	// TimeoutMs bounds the exchange (default 20000).
	TimeoutMs int `json:"timeout_ms,omitempty"`
	// WaitMs sleeps after the response (lets asynchronous effects settle).
	WaitMs int `json:"wait_ms,omitempty"`
}

// UpStep is one scripted answer of the mock upstream.
type UpStep struct {
	Label string `json:"label,omitempty"`
	// Match restricts the requests the step applies to.
	Match   UpMatch           `json:"match,omitempty"`
	Status  int               `json:"status,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	BodyB64 string            `json:"body_b64,omitempty"`
	Chunks  []UpChunk         `json:"chunks,omitempty"`
	DelayMs int               `json:"delay_ms,omitempty"`
	// Fault: "", "reset", "halfclose", "stall", "noheaders".
	Fault   string `json:"fault,omitempty"`
	FaultAt int    `json:"fault_at,omitempty"`
	// Times is how many requests use the step (0 or 1: one, -1: forever).
	Times int `json:"times,omitempty"`
}

// UpMatch selects upstream requests. Key is "k1".."kN" (the fake key index).
type UpMatch struct {
	Path   string `json:"path,omitempty"`
	Method string `json:"method,omitempty"`
	Key    string `json:"key,omitempty"`
}

// UpChunk is one upstream write.
type UpChunk struct {
	Data    string `json:"data,omitempty"`
	DataB64 string `json:"data_b64,omitempty"`
	DelayMs int    `json:"delay_ms,omitempty"`
}

// Event changes the service env file after request index After (0-based; -1
// before the first request).
type Event struct {
	After int `json:"after"`
	// Op: "write" (atomic replace from File), "write_inplace", "raw" (Raw text),
	// "delete".
	Op   string            `json:"op"`
	File map[string]string `json:"file,omitempty"`
	Raw  string            `json:"raw,omitempty"`
	// SettleMs waits for the reload (default 1500).
	SettleMs int `json:"settle_ms,omitempty"`
}

// Compare tunes the comparison. Zero values select the defaults of design 5.4.
type Compare struct {
	// Headers is the response header allow-list ("*" = every header except the volatile ones).
	Headers []string `json:"headers,omitempty"`
	// UpHeaders is the upstream request header allow-list.
	UpHeaders []string `json:"up_headers,omitempty"`
	// IgnorePaths lists JSON paths whose values are masked ("$.a.b", "$..pid", "$.a[*].id").
	IgnorePaths []string `json:"ignore_paths,omitempty"`
	// RawIDs compares identifiers verbatim instead of masking generated ids
	// (chatcmpl-..., call_..., uuids, long hex). Identifiers that the scenario
	// itself supplies (request bodies, scripted upstream answers) are never
	// masked even without it; set it where the service's own ids must match too.
	RawIDs bool `json:"raw_ids,omitempty"`
	// RawTimes compares clock members (created, ts, uptime, expires_at, ...)
	// verbatim instead of masking them; use it for model lists and status payloads
	// whose clock fields are deterministic.
	RawTimes bool `json:"raw_times,omitempty"`
	// ByteExact compares raw response bytes (L3) instead of normalised JSON/frames.
	ByteExact bool `json:"byte_exact,omitempty"`
	// KeyOrder compares object member order in JSON bodies.
	KeyOrder bool `json:"key_order,omitempty"`
	// Comments includes SSE comment frames (heartbeats) in the frame comparison.
	Comments bool `json:"comments,omitempty"`
	// NoUpstream skips the L4 comparison of upstream requests.
	NoUpstream bool `json:"no_upstream,omitempty"`
	// UpAll also records and compares non-generation upstream requests (model
	// lists, catalog and other paths). By default only generation requests count,
	// because wrappers fetch catalogs in the background at times that differ.
	UpAll bool `json:"up_all,omitempty"`
}

var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var contractRE = regexp.MustCompile(`^[A-Z]+-[0-9]{3}$`)

// Validate reports the first structural problem of s.
func (s *Scenario) Validate() error {
	if !idRE.MatchString(s.ID) {
		return fmt.Errorf("scenario id %q is not [A-Za-z0-9._-]{1,128}", s.ID)
	}
	ok := false
	for _, v := range Services {
		if s.Service == v {
			ok = true
		}
	}
	if !ok {
		return fmt.Errorf("%s: service %q is not one of %s", s.ID, s.Service, strings.Join(Services, ", "))
	}
	if s.Keys < 0 || s.Keys > 64 {
		return fmt.Errorf("%s: keys %d out of range 0..64", s.ID, s.Keys)
	}
	if len(s.Requests) == 0 {
		return fmt.Errorf("%s: no requests", s.ID)
	}
	for _, c := range append(append([]string(nil), s.Contracts...), s.Touched...) {
		if !contractRE.MatchString(c) {
			return fmt.Errorf("%s: contract id %q is malformed", s.ID, c)
		}
	}
	for k, v := range s.Env {
		if err := checkEnvName(k, false); err != nil {
			return fmt.Errorf("%s: %v", s.ID, err)
		}
		if err := CheckEnvValue(k, v); err != nil {
			return fmt.Errorf("%s: env: %v", s.ID, err)
		}
	}
	for k, v := range s.EnvFile {
		if err := checkEnvName(k, true); err != nil {
			return fmt.Errorf("%s: env_file: %v", s.ID, err)
		}
		if err := CheckEnvValue(k, v); err != nil {
			return fmt.Errorf("%s: env_file: %v", s.ID, err)
		}
		if strings.Contains(strings.ToUpper(k), "_API_KEY") && !strings.HasPrefix(v, "fake-") {
			return fmt.Errorf("%s: env_file: %s must hold a fake credential (fake-...)", s.ID, k)
		}
	}
	for i, e := range s.Events {
		for k, v := range e.File {
			if err := checkEnvName(k, true); err != nil {
				return fmt.Errorf("%s: event %d: %v", s.ID, i, err)
			}
			if err := CheckEnvValue(k, v); err != nil {
				return fmt.Errorf("%s: event %d: %v", s.ID, i, err)
			}
			if strings.Contains(strings.ToUpper(k), "_API_KEY") && !strings.HasPrefix(v, "fake-") {
				return fmt.Errorf("%s: event %d: %s must hold a fake credential (fake-...)", s.ID, i, k)
			}
		}
	}
	for i, r := range s.Requests {
		if r.RawB64 == "" && !strings.HasPrefix(r.Path, "/") {
			return fmt.Errorf("%s: request %d: path %q must start with /", s.ID, i, r.Path)
		}
		n := 0
		if len(r.JSON) > 0 {
			n++
		}
		if r.Body != "" {
			n++
		}
		if r.BodyB64 != "" {
			n++
		}
		if n > 1 {
			return fmt.Errorf("%s: request %d: json, body and body_b64 are mutually exclusive", s.ID, i)
		}
		if len(r.JSON) > 0 && !json.Valid(r.JSON) {
			return fmt.Errorf("%s: request %d: json is not valid JSON (use body for malformed bodies)", s.ID, i)
		}
	}
	for i, e := range s.Events {
		if mentionsReference(e.Raw) {
			return fmt.Errorf("%s: event %d: raw text names the read-only reference tree %s", s.ID, i, refcopy.Reference)
		}
		switch e.Op {
		case "write", "write_inplace", "raw", "delete":
		default:
			return fmt.Errorf("%s: event %d: unknown op %q", s.ID, i, e.Op)
		}
		if e.After < -1 || e.After >= len(s.Requests) {
			return fmt.Errorf("%s: event %d: after %d out of range", s.ID, i, e.After)
		}
		if s.EnvFile == nil {
			return fmt.Errorf("%s: event %d needs env_file (hot reload)", s.ID, i)
		}
	}
	for i, st := range s.Upstream {
		switch st.Fault {
		case "", "reset", "halfclose", "stall", "noheaders":
		default:
			return fmt.Errorf("%s: upstream step %d: unknown fault %q", s.ID, i, st.Fault)
		}
	}
	return nil
}

// checkEnvName rejects variables the runner controls. Process environment
// variables ("env") may not carry credentials (scenarios use keys/token); the
// service env FILE may, because hot reload of credentials is what it tests, but
// every API key in it must be a fake one.
func checkEnvName(k string, file bool) error {
	if k == "" || strings.ContainsAny(k, "=\x00 \n") {
		return fmt.Errorf("env name %q is invalid", k)
	}
	u := strings.ToUpper(k)
	if strings.HasSuffix(u, "_BASE_URL") || u == "PYTHONPATH" || u == "PATH" || u == "HOME" || u == "LISTEN_PORT" || u == "LISTEN_HOST" ||
		u == "WRAPPER_ENV_FILE" || u == "WRAPPER_SKIP_DOTENV" {
		return fmt.Errorf("env %s is controlled by the runner and may not be set by a scenario", k)
	}
	if !file && (u == "BEARER_TOKEN" || strings.Contains(u, "_API_KEY")) {
		return fmt.Errorf("env %s is a credential: use keys/token (or env_file for hot reload)", k)
	}
	return nil
}

// pathLikeName reports whether an environment variable name designates a
// file or directory (state files, databases, caches, the temp dir).
func pathLikeName(k string) bool {
	u := strings.ToUpper(k)
	for _, suf := range []string{"_FILE", "_DB", "_PATH", "_DIR", "_ROOT", "_HOME"} {
		if strings.HasSuffix(u, suf) {
			return true
		}
	}
	return u == "TMPDIR" || u == "TMP" || u == "TEMP"
}

// mentionsReference reports whether text names the read-only reference tree
// as a path (so "/root/wrapper" and "/root/wrapper/x", but not "/root/wrappers").
func mentionsReference(text string) bool {
	ref := refcopy.Reference
	for i := 0; ; {
		j := strings.Index(text[i:], ref)
		if j < 0 {
			return false
		}
		end := i + j + len(ref)
		if end == len(text) {
			return true
		}
		if c := text[end]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return true
		}
		i = end
	}
}

// CheckEnvValue enforces design 5.3 rule 1 on a scenario environment value: a
// scenario may not send the service to read or write inside /root/wrapper. It
// rejects a value that names the reference tree anywhere (path lists, URLs), an
// absolute value that resolves into it (through symlinks), and, for variables
// that designate a file or directory, a relative value that climbs out of the
// service's working directory.
func CheckEnvValue(k, v string) error {
	if mentionsReference(v) {
		return fmt.Errorf("env %s names the read-only reference tree %s", k, refcopy.Reference)
	}
	if strings.HasPrefix(v, "/") {
		if err := refcopy.Guard(v); err != nil {
			return fmt.Errorf("env %s: %v", k, err)
		}
	}
	if pathLikeName(k) && !strings.HasPrefix(v, "/") {
		for _, seg := range strings.FieldsFunc(v, func(r rune) bool { return r == '/' || r == '\\' }) {
			if seg == ".." {
				return fmt.Errorf("env %s: path %q climbs out of the service directory", k, v)
			}
		}
	}
	return nil
}

// Canonical returns the canonical JSON of s without its id (struct order,
// compact, no HTML escaping); it is what ID hashes.
func (s *Scenario) Canonical() []byte {
	c := *s
	c.ID = ""
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(&c); err != nil {
		panic("scenario: canonical encoding failed: " + err.Error())
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

// Hash is the full sha256 (hex) of the canonical JSON; goldens record it to
// detect a scenario that changed after it was recorded.
func (s *Scenario) Hash() string {
	sum := sha256.Sum256(s.Canonical())
	return hex.EncodeToString(sum[:])
}

// Finalize normalises ordering that must not affect identity (sorted contracts
// and tags) and, when the id is empty, sets it to "s-" + first 16 hex of Hash.
func (s *Scenario) Finalize() {
	sort.Strings(s.Contracts)
	s.Contracts = dedupe(s.Contracts)
	sort.Strings(s.Touched)
	s.Touched = dedupe(s.Touched)
	sort.Strings(s.Tags)
	s.Tags = dedupe(s.Tags)
	if s.ID == "" {
		s.ID = "s-" + s.Hash()[:16]
	}
}

func dedupe(in []string) []string {
	if len(in) < 2 {
		return in
	}
	out := in[:1]
	for _, v := range in[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

// Clone deep-copies s through its JSON form.
func (s *Scenario) Clone() *Scenario {
	b, err := json.Marshal(s)
	if err != nil {
		panic("scenario: clone: " + err.Error())
	}
	var c Scenario
	if err := json.Unmarshal(b, &c); err != nil {
		panic("scenario: clone: " + err.Error())
	}
	return &c
}

// TokenValue resolves the local bearer token.
func (s *Scenario) TokenValue() string {
	if s.Token == nil {
		return DefaultToken
	}
	return *s.Token
}

// Parse decodes one scenario (unknown fields are errors so typos fail loudly).
func Parse(b []byte) (*Scenario, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var s Scenario
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("trailing data after scenario")
	}
	s.Finalize()
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

// LoadFile reads a .json file holding one scenario or an array of scenarios, or
// a .jsonl file with one scenario per line.
func LoadFile(path string) ([]*Scenario, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []*Scenario
	switch {
	case strings.HasSuffix(path, ".jsonl"):
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		line := 0
		for sc.Scan() {
			line++
			t := bytes.TrimSpace(sc.Bytes())
			if len(t) == 0 {
				continue
			}
			s, err := Parse(t)
			if err != nil {
				return nil, fmt.Errorf("%s:%d: %v", path, line, err)
			}
			out = append(out, s)
		}
		return out, sc.Err()
	default:
		t := bytes.TrimSpace(b)
		if len(t) > 0 && t[0] == '[' {
			var raws []json.RawMessage
			if err := json.Unmarshal(t, &raws); err != nil {
				return nil, fmt.Errorf("%s: %v", path, err)
			}
			for i, r := range raws {
				s, err := Parse(r)
				if err != nil {
					return nil, fmt.Errorf("%s[%d]: %v", path, i, err)
				}
				out = append(out, s)
			}
			return out, nil
		}
		s, err := Parse(t)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", path, err)
		}
		return []*Scenario{s}, nil
	}
}

// ScenarioExt is the file suffix that marks scenario files inside a directory
// (name.scn.json holds one scenario or an array, name.scn.jsonl one per line);
// other json files of tests/scenarios/<WP>/ (unit vectors, recorders) are not
// scenarios. A file passed explicitly is always loaded.
const ScenarioExt = ".scn.json"

// SelfTestDir is the directory name of the harness self-test scenarios
// (tests/scenarios/_shared/selftest): LoadPaths does not descend into a directory
// of that name unless it was passed explicitly, so a walk over tests/scenarios
// never turns the self-test scenarios into parity evidence for contract ids.
const SelfTestDir = "selftest"

// LoadPaths loads files and directories (recursively, files with the suffix
// ScenarioExt or ScenarioExt+"l", in sorted order; a nested directory named
// SelfTestDir is skipped). A scenario file that fails to parse is an error and
// duplicate ids are errors.
func LoadPaths(paths ...string) ([]*Scenario, error) {
	var files []string
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			files = append(files, p)
			continue
		}
		err = filepath.Walk(p, func(f string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() {
				if f != p && info.Name() == SelfTestDir {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(f, ScenarioExt) || strings.HasSuffix(f, ScenarioExt+"l") {
				files = append(files, f)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	seen := map[string]string{}
	var out []*Scenario
	for _, f := range files {
		ss, err := LoadFile(f)
		if err != nil {
			return nil, err
		}
		for _, s := range ss {
			if prev, dup := seen[s.ID]; dup {
				return nil, fmt.Errorf("duplicate scenario id %s in %s and %s", s.ID, prev, f)
			}
			seen[s.ID] = f
			out = append(out, s)
		}
	}
	return out, nil
}

// MarshalLine renders s as one JSONL line (no trailing newline).
func MarshalLine(s *Scenario) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
