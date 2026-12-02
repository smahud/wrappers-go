// Parity: docs/architecture/CORE_V2_DESIGN.md:283-295 (sections 5.3-5.4: runner, targets, observation) | enabling WP09, owns no contract IDs
package runner

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
	"github.com/smahud/wrappers-go/internal/testkit/isolation"
	"github.com/smahud/wrappers-go/internal/testkit/mockup"
	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// Target is one side of a differential run.
type Target interface {
	// Info labels the side in results.
	Info() diff.TargetInfo
	// Observe runs the scenario and records what happened.
	Observe(sc *scenario.Scenario) (*diff.Observation, error)
	// Close stops every process and mock the target started.
	Close() error
}

// Kinds of a ServiceTarget.
const (
	KindPyRef = "pyref"
	KindGo    = "go"
)

// ServiceConfig configures a ServiceTarget.
type ServiceConfig struct {
	Kind  string // KindPyRef or KindGo
	Label string
	// CopyDir is the isolated reference copy (KindPyRef); it must hold _launch.py's
	// service directories as built by tools/refcopy.
	CopyDir string
	// Bins maps service name to the Go binary (KindGo).
	Bins map[string]string
	// StateDir is the parent of the per-group state directories (default: a new temp dir).
	StateDir string
}

// ServiceTarget runs scenarios against real service processes.
type ServiceTarget struct {
	cfg    ServiceConfig
	python string
	mu     sync.Mutex
	groups map[string]*group
	state  string
	own    bool
	leaks  []string
	// imports counts the Python services whose import report was verified
	imports int
}

// ImportsVerified is the number of Python services this target started whose
// import report proved that nothing was loaded from outside the isolated copy.
func (t *ServiceTarget) ImportsVerified() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.imports
}

// verifyImports reads the launcher's import report of the service whose state
// directory is dir and applies VerifyImportReport.
func verifyImports(dir, copyDir string) error {
	raw, err := os.ReadFile(filepath.Join(dir, ImportReportName))
	if err != nil {
		return fmt.Errorf("runner: the Python launcher wrote no import report: %v", err)
	}
	return VerifyImportReport(raw, copyDir)
}

// NewServiceTarget validates cfg (every path is checked against the read-only
// reference tree) and returns a target; processes start lazily per scenario group.
func NewServiceTarget(cfg ServiceConfig) (*ServiceTarget, error) {
	t := &ServiceTarget{cfg: cfg, groups: map[string]*group{}}
	switch cfg.Kind {
	case KindPyRef:
		if cfg.CopyDir == "" {
			return nil, fmt.Errorf("runner: pyref target needs CopyDir")
		}
		if err := refcopy.Guard(cfg.CopyDir); err != nil {
			return nil, err
		}
		// the launcher is written once here, before any worker runs a scenario, so
		// groups started later find it unchanged and never rewrite it
		if _, err := writeLauncher(cfg.CopyDir); err != nil {
			return nil, err
		}
		launcherMu.Lock()
		bad, err := refcopy.Scan(cfg.CopyDir)
		launcherMu.Unlock()
		if err != nil || len(bad) > 0 {
			return nil, fmt.Errorf("runner: copy %s fails the deny-list scan: %v %v", cfg.CopyDir, bad, err)
		}
		py, err := pythonExe()
		if err != nil {
			return nil, err
		}
		t.python = py
	case KindGo:
		for name, b := range cfg.Bins {
			if err := refcopy.Guard(b); err != nil {
				return nil, err
			}
			if st, err := os.Stat(b); err != nil || st.IsDir() {
				return nil, fmt.Errorf("runner: go binary for %s not found: %s", name, b)
			}
		}
	default:
		return nil, fmt.Errorf("runner: unknown target kind %q", cfg.Kind)
	}
	t.state = cfg.StateDir
	if t.state == "" {
		d, err := os.MkdirTemp("", "wrapperdiff-"+cfg.Kind+"-")
		if err != nil {
			return nil, err
		}
		t.state, t.own = d, true
	}
	if err := refcopy.Guard(t.state); err != nil {
		return nil, err
	}
	return t, nil
}

// Info implements Target.
func (t *ServiceTarget) Info() diff.TargetInfo {
	l := t.cfg.Label
	if l == "" {
		l = t.cfg.Kind
	}
	return diff.TargetInfo{Kind: t.cfg.Kind, Label: l}
}

// group is one running service with its mock upstream; scenarios with the same
// configuration share it.
type group struct {
	key   string
	proc  *isolation.Proc
	mock  *mockup.Server
	dir   string
	svc   svcInfo
	keys  []string
	token string
	// labels maps the mock's key label to "k<i>".
	labels  map[string]string
	envFile bool
	// logOff is how much of the process log has been scanned for the fake keys (O2).
	logOff int
}

func groupKey(s *scenario.Scenario) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%d|%q|", s.Service, s.Keys, s.TokenValue())
	for _, m := range []map[string]string{s.Env, s.EnvFile} {
		fmt.Fprintf(h, "%v|", sortedPairs(m))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func sortedPairs(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// stateReaders are paths whose answer shows process history (counters, pool state).
var stateReaders = []string{"/health", "/ready", "/metrics", "/stats", "/v1/models", "/api/tags", "/v1/capabilities"}

// inferencePaths reach the key pool: with several keys the answer depends on the
// round-robin position left by earlier requests.
var inferencePaths = []string{"/v1/chat/completions", "/v1/completions", "/v1/complete", "/v1/messages", "/v1/responses", "/v1/embeddings", "/v1/images", "/v1/ranking", "/v1/native"}

// needsFreshProcess reports whether a scenario must not share a process. Its
// outcome would otherwise depend on which scenarios ran before it (and a golden
// recorded in one order could not be replayed in another): it mutates pool
// state (errors, faults, scripted failures), hot-reloads, reads counters or pool
// state, rotates over several keys, or asked for isolation.
func needsFreshProcess(s *scenario.Scenario) bool {
	if s.Isolate || len(s.Upstream) > 0 || s.EnvFile != nil || len(s.Events) > 0 || len(s.Probes) > 0 {
		return true
	}
	for _, r := range s.Requests {
		for _, p := range stateReaders {
			if strings.HasPrefix(r.Path, p) {
				return true
			}
		}
		if s.Keys >= 2 {
			for _, p := range inferencePaths {
				if strings.HasPrefix(r.Path, p) {
					return true
				}
			}
		}
	}
	for _, r := range s.Requests {
		text := string(r.JSON) + r.Body
		for _, m := range []string{"http429", "http500", "error", "abrupt", "midstream", "slow", "noterminator", "nofinish"} {
			if strings.Contains(text, m) {
				return true
			}
		}
		if r.AbortAfter > 0 || r.RawB64 != "" {
			return true
		}
	}
	return false
}

func (t *ServiceTarget) acquire(s *scenario.Scenario) (*group, error) {
	info, ok := svcTable[s.Service]
	if !ok {
		return nil, fmt.Errorf("runner: unknown service %s", s.Service)
	}
	// design 5.3 rule 1 again at the point of use (a scenario built in code, or
	// edited by the shrinker, never went through scenario.Validate)
	for k, v := range s.Env {
		if err := scenario.CheckEnvValue(k, v); err != nil {
			return nil, fmt.Errorf("runner: %s: %v", s.ID, err)
		}
	}
	key := groupKey(s)
	fresh := needsFreshProcess(s)
	t.mu.Lock()
	if g, ok := t.groups[key]; ok && !fresh {
		t.mu.Unlock()
		return g, nil
	}
	if g, ok := t.groups[key]; ok && fresh {
		delete(t.groups, key)
		t.mu.Unlock()
		t.recordLeaks(t.stopGroup(g))
		t.mu.Lock()
	}
	t.mu.Unlock()

	mock, err := mockup.New(mockup.Config{Now: func() int64 { return 1700000000 }})
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(t.state, "grp-")
	if err != nil {
		mock.Close()
		return nil, err
	}
	g := &group{key: key, mock: mock, dir: dir, svc: info, token: s.TokenValue(), labels: map[string]string{}, envFile: s.EnvFile != nil}
	g.keys = isolation.FakeKeys(info.Provider, s.Keys)
	for i, k := range g.keys {
		g.labels[mockup.KeyLabel("Bearer "+k)] = "k" + strconv.Itoa(i+1)
		g.labels[mockup.KeyLabel(k)] = "k" + strconv.Itoa(i+1)
	}
	if s.EnvFile != nil {
		if err := os.WriteFile(filepath.Join(dir, "service.env"), renderEnvFile(s.EnvFile), 0o600); err != nil {
			mock.Close()
			return nil, err
		}
	}
	env := baseEnv(dir, s, info, mock.URL())
	var ls launchSpec
	switch t.cfg.Kind {
	case KindPyRef:
		launcher, err := writeLauncher(t.cfg.CopyDir)
		if err != nil {
			mock.Close()
			return nil, err
		}
		wdir := filepath.Join(t.cfg.CopyDir, info.Dir)
		ls = launchSpec{Bin: t.python, Args: []string{"-I", "-B", launcher, t.cfg.CopyDir, wdir, "127.0.0.1"}, Dir: wdir, PortFlag: "--port"}
	case KindGo:
		bin := t.cfg.Bins[s.Service]
		if bin == "" {
			mock.Close()
			return nil, fmt.Errorf("runner: no Go binary configured for %s", s.Service)
		}
		ls = launchSpec{Bin: bin, Args: []string{"--host", "127.0.0.1"}, Dir: dir, PortFlag: "--port"}
	}
	p, err := start(ls, env)
	if err != nil {
		mock.Close()
		return nil, err
	}
	if t.cfg.Kind == KindPyRef {
		if err := verifyImports(dir, t.cfg.CopyDir); err != nil {
			p.Stop()
			mock.Close()
			_ = os.RemoveAll(dir)
			return nil, err
		}
		t.mu.Lock()
		t.imports++
		t.mu.Unlock()
	}
	g.proc = p
	t.mu.Lock()
	t.groups[key] = g
	t.mu.Unlock()
	return g, nil
}

// drop stops a group, forgets it and returns the fake keys its log held.
func (t *ServiceTarget) drop(g *group) []string {
	t.mu.Lock()
	if t.groups[g.key] == g {
		delete(t.groups, g.key)
	}
	t.mu.Unlock()
	return t.stopGroup(g)
}

// scanLog scans the part of the process log written since the last scan, up to
// the last complete line (a secret must not be missed because a line was cut
// at the scan boundary), or to its very end when final is set. It returns one
// description per fake key found: invariant O2 covers log lines (design 5.5, 5.6).
func (g *group) scanLog(final bool) []string {
	if g.proc == nil {
		return nil
	}
	log := g.proc.Log()
	if g.logOff > len(log) {
		g.logOff = 0
	}
	chunk := log[g.logOff:]
	if !final {
		cut := strings.LastIndexByte(chunk, '\n') + 1
		chunk = chunk[:cut]
	}
	g.logOff += len(chunk)
	var out []string
	sc := inv.NewScanner(g.keys...)
	for _, f := range sc.ScanLines("process log", strings.NewReader(chunk)) {
		out = append(out, fmt.Sprintf("%s log: credential %s (%s)", g.svc.Prefix, f.Masked, f.Form))
	}
	return out
}

// stopGroup stops the service and mock, removes the state and returns the log
// findings the last scan produced.
func (t *ServiceTarget) stopGroup(g *group) []string {
	var leaks []string
	if g.proc != nil {
		g.proc.Stop()
		leaks = g.scanLog(true)
	}
	g.mock.Close()
	_ = os.RemoveAll(g.dir)
	return leaks
}

func (t *ServiceTarget) recordLeaks(l []string) {
	if len(l) == 0 {
		return
	}
	t.mu.Lock()
	t.leaks = append(t.leaks, l...)
	t.mu.Unlock()
}

// LogLeaks lists the fake credentials found in service logs that no scenario
// observation carries: the log tail of a shared process written after its last
// scenario, found when it stopped. Findings during a scenario are attached to
// that scenario's Observation.Leaks (and so to its verdict) instead.
func (t *ServiceTarget) LogLeaks() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.leaks...)
}

// Close stops every service and mock and removes the state directories.
func (t *ServiceTarget) Close() error {
	t.mu.Lock()
	gs := make([]*group, 0, len(t.groups))
	for _, g := range t.groups {
		gs = append(gs, g)
	}
	t.groups = map[string]*group{}
	t.mu.Unlock()
	for _, g := range gs {
		t.recordLeaks(t.stopGroup(g))
	}
	if t.own {
		return os.RemoveAll(t.state)
	}
	return nil
}

// ---- scenario execution ----

// Observe implements Target.
func (t *ServiceTarget) Observe(s *scenario.Scenario) (obs *diff.Observation, err error) {
	g, err := t.acquire(s)
	if err != nil {
		return nil, err
	}
	if needsFreshProcess(s) {
		// a fresh process serves exactly this scenario and is stopped afterwards;
		// its whole log is scanned then, and findings belong to this scenario
		defer func() {
			leaks := t.drop(g)
			if obs != nil {
				obs.Leaks = append(obs.Leaks, leaks...)
			} else {
				t.recordLeaks(leaks)
			}
		}()
	}
	m := g.mock
	m.Clear()
	plan, err := parsePlan(s.UpstreamPlan)
	if err != nil {
		return nil, err
	}
	m.SetPlan(plan)
	for _, st := range s.Upstream {
		step, match, err := toStep(st, g)
		if err != nil {
			return nil, err
		}
		m.On(match, step)
	}
	obs = &diff.Observation{}
	scan := inv.NewScanner(g.keys...)
	addr := strings.TrimPrefix(g.proc.URL, "http://")
	events := func(after int) error {
		for _, e := range s.Events {
			if e.After == after {
				if err := applyEvent(g, e); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := events(-1); err != nil {
		return nil, err
	}
	for i, r := range s.Requests {
		resp := do(addr, r, g.token)
		recordLeaks(obs, scan, fmt.Sprintf("response[%d]", i), resp)
		obs.Responses = append(obs.Responses, resp)
		if r.WaitMs > 0 {
			time.Sleep(time.Duration(r.WaitMs) * time.Millisecond)
		}
		if err := events(i); err != nil {
			return nil, err
		}
	}
	for _, p := range s.Probes {
		resp := do(addr, scenario.Request{Method: "GET", Path: p, Name: p}, g.token)
		recordLeaks(obs, scan, "probe "+p, resp)
		obs.Probes = append(obs.Probes, resp)
	}
	settleMock(m)
	obs.Upstream = upstreamObs(m, g, s.Compare.UpAll)
	if len(obs.Upstream) > 0 {
		for _, t := range s.Tags {
			if t == "native-sse" {
				obs.NativeExpect = replayNative(g, obs.Upstream[0])
			}
		}
	}
	if hasHoldingFault(s) {
		m.Release()
	}
	// a shared process keeps running: scan what it logged during this scenario
	obs.Leaks = append(obs.Leaks, g.scanLog(false)...)
	return obs, nil
}

func recordLeaks(o *diff.Observation, sc *inv.Scanner, where string, r diff.Resp) {
	for _, f := range sc.Scan(where+" body", r.Body) {
		o.Leaks = append(o.Leaks, fmt.Sprintf("%s: credential %s (%s)", f.Source, f.Masked, f.Form))
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			for _, f := range sc.Scan(where+" header "+k, []byte(v)) {
				o.Leaks = append(o.Leaks, fmt.Sprintf("%s: credential %s (%s)", f.Source, f.Masked, f.Form))
			}
		}
	}
}

// hasHoldingFault: stalls and never-answering steps hold a mock handler; the
// group is discarded after such a scenario (needsFreshProcess), and the mock is
// released so its handlers return.
func hasHoldingFault(s *scenario.Scenario) bool {
	for _, st := range s.Upstream {
		if st.Fault == "stall" || st.Fault == "noheaders" {
			return true
		}
	}
	return false
}

// settleMock waits until every recorded upstream request has finished.
func settleMock(m *mockup.Server) {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		reqs := m.Requests()
		done := 0
		for _, r := range reqs {
			if r.Done {
				done++
			}
		}
		if done == len(reqs) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

var upSkipHeaders = map[string]bool{"authorization": true, "x-api-key": true, "host": true, "content-length": true,
	"user-agent": true, "accept-encoding": true, "connection": true}

func upstreamObs(m *mockup.Server, g *group, all bool) []diff.Up {
	var out []diff.Up
	for _, r := range m.Requests() {
		if !all && !r.Dialect.Inference() {
			continue
		}
		u := diff.Up{Seq: len(out) + 1, Method: r.Method, Path: r.Path, Query: r.RawQuery, Body: diff.Blob(r.Body),
			Mode: r.Mode, Status: r.Status, ClientGone: r.ClientGone, Header: map[string][]string{}}
		if r.KeyLabel != "" {
			if k, ok := g.labels[r.KeyLabel]; ok {
				u.Key = k
			} else {
				u.Key = "k?"
			}
		}
		for k, vs := range r.Header {
			l := strings.ToLower(k)
			if upSkipHeaders[l] {
				continue
			}
			u.Header[l] = append([]string(nil), vs...)
		}
		out = append(out, u)
	}
	return out
}

func toStep(st scenario.UpStep, g *group) (mockup.Step, mockup.Match, error) {
	step := mockup.Step{Label: st.Label, Status: st.Status, Delay: time.Duration(st.DelayMs) * time.Millisecond, FaultAt: st.FaultAt, Times: st.Times}
	if len(st.Headers) > 0 {
		step.Header = http.Header{}
		for k, v := range st.Headers {
			step.Header.Set(k, v)
		}
	}
	body, err := bodyOf(st.Body, st.BodyB64)
	if err != nil {
		return step, mockup.Match{}, err
	}
	step.Body = body
	for _, c := range st.Chunks {
		d, err := bodyOf(c.Data, c.DataB64)
		if err != nil {
			return step, mockup.Match{}, err
		}
		step.Chunks = append(step.Chunks, fault.Segment{Data: d, Delay: time.Duration(c.DelayMs) * time.Millisecond})
	}
	switch st.Fault {
	case "":
	case "reset":
		step.Fault = mockup.FaultReset
	case "halfclose":
		step.Fault = mockup.FaultHalfClose
	case "stall":
		step.Fault = mockup.FaultStall
	case "noheaders":
		step.Fault = mockup.FaultNoHeaders
	}
	match := mockup.Match{Path: st.Match.Path, Method: st.Match.Method}
	if k := st.Match.Key; k != "" {
		i := keyIndex(k)
		if !strings.HasPrefix(k, "k") || i < 0 || i >= len(g.keys) {
			return step, match, fmt.Errorf("upstream match key %q does not name one of the %d fake keys", k, len(g.keys))
		}
		// wrappers send the key as "Authorization: Bearer <key>"
		match.Key = mockup.KeyLabel("Bearer " + g.keys[i])
	}
	return step, match, nil
}

func keyIndex(name string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(name, "k"))
	return n - 1
}

func bodyOf(text, b64 string) ([]byte, error) {
	if b64 != "" {
		return base64.StdEncoding.DecodeString(b64)
	}
	return []byte(text), nil
}

func parsePlan(s string) (fault.Plan, error) {
	parts := strings.Split(s, ":")
	num := func(i, def int) int {
		if i < len(parts) {
			if n, err := strconv.Atoi(parts[i]); err == nil {
				return n
			}
		}
		return def
	}
	switch parts[0] {
	case "":
		return fault.Natural(), nil
	case "whole":
		return fault.Whole(), nil
	case "bytes":
		return fault.Bytes(), nil
	case "fixed":
		return fault.Fixed(num(1, 7)), nil
	case "random":
		return fault.Random(int64(num(1, 1)), num(2, 16)), nil
	case "crlf":
		return fault.InsideCRLF(), nil
	case "rune":
		return fault.InsideRune(), nil
	case "jsonstring":
		return fault.InsideJSONString(), nil
	}
	return fault.Plan{}, fmt.Errorf("unknown upstream_plan %q", s)
}

// applyEvent changes the service env file and waits for the reload.
func applyEvent(g *group, e scenario.Event) error {
	path := filepath.Join(g.dir, "service.env")
	switch e.Op {
	case "delete":
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	case "write", "raw", "write_inplace":
		content := []byte(e.Raw)
		if e.Op != "raw" {
			content = renderEnvFile(e.File)
		}
		if e.Op == "write_inplace" {
			if err := os.WriteFile(path, content, 0o600); err != nil {
				return err
			}
		} else {
			tmp := path + ".tmp"
			if err := os.WriteFile(tmp, content, 0o600); err != nil {
				return err
			}
			if err := os.Rename(tmp, path); err != nil {
				return err
			}
		}
	}
	settle := e.SettleMs
	if settle <= 0 {
		settle = 1500
	}
	time.Sleep(time.Duration(settle) * time.Millisecond)
	return nil
}

// replayNative fetches the bytes the mock answers for an upstream request by
// sending that request to the mock directly (the expected native stream).
func replayNative(g *group, u diff.Up) diff.Blob {
	target := g.mock.URL() + u.Path
	if u.Query != "" {
		target += "?" + u.Query
	}
	req, err := http.NewRequest(u.Method, target, strings.NewReader(string(u.Body)))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	if len(g.keys) > 0 {
		req.Header.Set("Authorization", "Bearer "+g.keys[0])
	}
	c := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	resp, err := c.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return diff.Blob(b)
}
