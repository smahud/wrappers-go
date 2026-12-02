// Parity: dashboard/app.py:171-196,321-413,415-561 | DASHBOARD-010, DASHBOARD-011, DASHBOARD-012, DASHBOARD-013, DASHBOARD-014, DASHBOARD-015, DASHBOARD-016, DASHBOARD-017, DASHBOARD-019, DASHBOARD-020, DASHBOARD-021, DASHBOARD-022, DASHBOARD-036

package dashboardd

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/scope"
)

// card is one finished wrapper card plus the fields the counts need.
type card struct {
	name   string
	status string
	ready  *bool
	raw    []byte
}

// policyOf is model_policy: the FREE_ONLY block (DASHBOARD-016).
type policy struct {
	freeOnly string // "true", "false" or "null"
	mode     string
	source   string
}

func (p policy) raw() json.RawMessage {
	o := jsonedit.NewObj()
	o.SetRaw("free_only", json.RawMessage(p.freeOnly))
	_ = o.Set("mode", p.mode)
	_ = o.Set("source", p.source)
	return o.Bytes()
}

func modelPolicy(name string, entry scope.Entry, bodies ...body) policy {
	reported := ""
	for _, b := range bodies {
		if o := b.dict(); o != nil {
			if v, ok := o.Bool("free_only"); ok {
				reported = strconv.FormatBool(v)
				break
			}
		}
	}
	upstream, _ := entry.Obj.Str("upstream")
	if name == "nvidia-python" || strings.ToLower(upstream) == "nvidia nim" {
		return policy{"true", "provider_inherent_free", "NVIDIA NIM wrapper contract"}
	}
	switch reported {
	case "true":
		mode := "free_suffix_or_allowlist"
		if name == "openrouter" {
			mode = "provider_free_suffix_only"
		}
		return policy{"true", mode, "live wrapper policy"}
	case "false":
		return policy{"false", "paid_and_free_allowed", "live wrapper policy"}
	}
	return policy{"null", "not_reported", "wrapper did not report policy"}
}

// derive is the status/readiness derivation of service_status (DASHBOARD-012/013).
type derived struct {
	status    string
	reachable bool
	ready     *bool
	readiness string
}

func isAuthCode(code int) bool { return code == 401 || code == 403 }

func deriveStatus(health, ready probeResult) derived {
	d := derived{reachable: health.reached}
	if ready.reached && ready.code == 200 {
		if raw, ok := ready.body.rawMember("ready"); ok {
			switch string(raw) {
			case "true":
				t := true
				d.ready = &t
			case "false":
				f := false
				d.ready = &f
			}
		}
	}
	healthBad := false
	if raw, ok := health.body.rawMember("status"); ok && len(raw) > 0 && raw[0] == '"' {
		switch decodeString(raw) {
		case "degraded", "error", "unhealthy":
			healthBad = true
		}
	}
	switch {
	case health.reached && isAuthCode(health.code):
		d.status = "protected"
	case !health.reached:
		d.status = "offline"
	case health.code != 200 || healthBad || (d.ready != nil && !*d.ready):
		d.status = "degraded"
	default:
		d.status = "online"
	}
	switch {
	case d.ready != nil && *d.ready:
		d.readiness = "ready"
	case d.ready != nil:
		d.readiness = "not_ready"
	case ready.reached && isAuthCode(ready.code):
		d.readiness = "protected"
	default:
		d.readiness = "unknown"
	}
	return d
}

// entryRaw is entry.get(key, default) echoed through the Starlette encoder.
func entryRaw(e scope.Entry, key string, def json.RawMessage) json.RawMessage {
	if raw, ok := e.Obj.Get(key); ok {
		return normRaw(raw)
	}
	return def
}

func strRaw(s string) json.RawMessage {
	b, _ := jsonedit.Marshal(s, jsonedit.Starlette)
	return b
}

func intRaw(n int) json.RawMessage { return json.RawMessage(strconv.Itoa(n)) }

// serviceStatus is service_status: the eight concurrent probes, the /metrics fallback and the card (DASHBOARD-011,
// DASHBOARD-017).
func (s *Server) serviceStatus(ctx context.Context, e scope.Entry, fwd map[string]string) card {
	port, _ := e.Port()
	var r [8]probeResult
	var wg sync.WaitGroup
	paths := [8]struct {
		path  string
		limit int
	}{
		{"/health", probeLimit}, {"/ready", probeLimit}, {"/stats", probeLimit},
		{"/v1/models?availability=all", modelsLimit}, {"/v1/capabilities?availability=all", modelsLimit},
		{"/metrics/models", probeLimit}, {"/metrics/activity?limit=50", activityLimit},
		{"/metrics/chart/hourly?hours=24", activityLimit},
	}
	for i := range paths {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r[i] = s.probe(ctx, port, paths[i].path, fwd, paths[i].limit)
		}(i)
	}
	wg.Wait()
	health, ready, stats, models, caps, usage, activity, chart := r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7]

	metricsCode := []byte("null")
	statsBody := stats.body
	if stats.reached && stats.code == 404 {
		m := s.probe(ctx, port, "/metrics", fwd, probeLimit)
		metricsCode = m.codeRaw()
		// /metrics is a counter fallback; the real /stats status stays visible in endpoint_status.
		statsBody = m.body
	}
	d := deriveStatus(health, ready)

	endpoint := jsonedit.NewObj()
	endpoint.SetRaw("health", health.codeRaw())
	endpoint.SetRaw("ready", ready.codeRaw())
	endpoint.SetRaw("stats", stats.codeRaw())
	endpoint.SetRaw("metrics", metricsCode)
	endpoint.SetRaw("models", models.codeRaw())
	endpoint.SetRaw("capabilities", caps.codeRaw())
	endpoint.SetRaw("usage", usage.codeRaw())
	endpoint.SetRaw("activity", activity.codeRaw())
	endpoint.SetRaw("chart_hourly", chart.codeRaw())
	authRequired := false
	for _, p := range []probeResult{health, ready, stats, models, caps, usage, activity, chart} {
		if p.reached && isAuthCode(p.code) {
			authRequired = true
		}
	}
	if metricsCode[0] != 'n' {
		if c, _ := strconv.Atoi(string(metricsCode)); isAuthCode(c) {
			authRequired = true
		}
	}

	counters := counterSet(mergeCounters(safeNumbers(health.body), safeNumbers(statsBody)))
	pol := modelPolicy(e.Name, e, health.body, ready.body, statsBody)

	qualification := jsonedit.NewObj()
	if q, ok := e.Obj.Obj("client_qualification"); ok {
		qualification = q
	}
	verified := nullRaw
	if raw, ok := qualification.Get("verified_model"); ok {
		verified = normRaw(raw)
	}
	var serviceKind = entryRaw(e, "service_kind", nullRaw)

	readyRaw := nullRaw
	if d.ready != nil {
		readyRaw = boolRaw(*d.ready)
	}
	o := jsonedit.NewObj()
	_ = o.Set("name", e.Name)
	o.SetRaw("upstream", entryRaw(e, "upstream", strRaw(e.Name)))
	o.SetRaw("port", intRaw(port))
	_ = o.Set("lifecycle", "production")
	_ = o.Set("status", d.status)
	o.SetRaw("reachable", boolRaw(d.reachable))
	o.SetRaw("health_http_status", health.codeRaw())
	o.SetRaw("ready_http_status", ready.codeRaw())
	o.SetRaw("ready", readyRaw)
	_ = o.Set("readiness", d.readiness)
	o.SetRaw("counters", countersJSON(counters))
	o.SetRaw("key_summary", keySummary(counters))
	o.SetRaw("free_only", json.RawMessage(pol.freeOnly))
	_ = o.Set("free_policy", pol.mode)
	o.SetRaw("model_policy", pol.raw())
	o.SetRaw("models_count", collectionCount(models.body, "data", "models"))
	o.SetRaw("capabilities_count", collectionCount(caps.body, "models", "data"))
	o.SetRaw("endpoint_status", endpoint.Bytes())
	o.SetRaw("auth_required", boolRaw(authRequired))
	o.SetRaw("realtime", entryRaw(e, "dashboard_stream", strRaw("polling")))
	o.SetRaw("service_kind", serviceKind)
	o.SetRaw("verified_model", verified)
	o.SetRaw("dashboard_available", falseRaw)
	tel := jsonedit.NewObj()
	tel.SetRaw("health", publicJSON(health.body))
	tel.SetRaw("ready", publicJSON(ready.body))
	tel.SetRaw("stats", publicJSON(statsBody))
	tel.SetRaw("models", publicCollection(models.body, "data", "models"))
	tel.SetRaw("capabilities", publicCollection(caps.body, "models", "data"))
	tel.SetRaw("usage", publicJSON(usage.body))
	tel.SetRaw("activity", publicJSON(activity.body))
	tel.SetRaw("chart_hourly", publicJSON(chart.body))
	o.SetRaw("telemetry", tel.Bytes())
	return card{name: e.Name, status: d.status, ready: d.ready, raw: o.Bytes()}
}

// pendingCard is the metadata-only card of a non-production entry (DASHBOARD-019): no probe, no file access.
func pendingCard(e scope.Entry) card {
	o := jsonedit.NewObj()
	_ = o.Set("name", e.Name)
	o.SetRaw("upstream", entryRaw(e, "upstream", strRaw(e.Name)))
	o.SetRaw("port", entryRaw(e, "port", nullRaw))
	_ = o.Set("lifecycle", e.Status())
	_ = o.Set("status", "pending")
	o.SetRaw("reachable", nullRaw)
	o.SetRaw("ready", nullRaw)
	_ = o.Set("readiness", "not_probed")
	o.SetRaw("counters", json.RawMessage("{}"))
	o.SetRaw("models_count", nullRaw)
	o.SetRaw("capabilities_count", nullRaw)
	o.SetRaw("free_only", nullRaw)
	_ = o.Set("free_policy", "not_probed")
	o.SetRaw("endpoint_status", json.RawMessage("{}"))
	o.SetRaw("auth_required", falseRaw)
	o.SetRaw("realtime", entryRaw(e, "dashboard_stream", strRaw("polling")))
	o.SetRaw("service_kind", entryRaw(e, "service_kind", nullRaw))
	o.SetRaw("dashboard_available", falseRaw)
	return card{name: e.Name, status: "pending", raw: o.Bytes()}
}

// sourceState is the model-plane source_state (DASHBOARD-021): unlike a wrapper, a non-200 ready degrades it.
func sourceState(health, ready probeResult) string {
	switch {
	case !health.reached:
		return "offline"
	case isAuthCode(health.code) || (ready.reached && isAuthCode(ready.code)):
		return "protected"
	case health.code != 200 || (ready.reached && ready.code != 200):
		return "degraded"
	}
	if raw, ok := ready.body.rawMember("ready"); ok && string(raw) == "false" {
		return "degraded"
	}
	return "online"
}

func codesObj(kv ...any) json.RawMessage {
	o := jsonedit.NewObj()
	for i := 0; i+1 < len(kv); i += 2 {
		o.SetRaw(kv[i].(string), kv[i+1].(probeResult).codeRaw())
	}
	return o.Bytes()
}

// registryPort is `int(entries.get("model-registry", {}).get("port", 9200))`.
func registryPort(w *scope.Wrappers) (int, error) {
	e, ok := w.Get(scope.Registry)
	if !ok {
		return 9200, nil
	}
	raw, ok := e.Obj.Get("port")
	if !ok {
		return 9200, nil
	}
	switch string(raw) {
	case "true":
		return 1, nil
	case "false":
		return 0, nil
	}
	if len(raw) > 0 && raw[0] == '"' {
		return strconv.Atoi(strings.TrimSpace(decodeString(raw)))
	}
	n, ok := parseNumber(raw)
	if !ok {
		return 0, &httpError{500, "invalid registry port"}
	}
	if n.isInt && n.i.IsInt64() {
		return int(n.i.Int64()), nil
	}
	return int(n.float()), nil
}

// modelPlaneSnapshot reads the model-fetcher, its MCP transport and the registry (DASHBOARD-020). A plane outage
// only changes that plane's status.
func (s *Server) modelPlaneSnapshot(ctx context.Context, w *scope.Wrappers, fwd map[string]string) ([]byte, error) {
	regPort, err := registryPort(w)
	if err != nil {
		return nil, err
	}
	fp, mp := s.cfg.FetcherPort, s.cfg.MCPPort
	type job struct {
		port  int
		path  string
		limit int
	}
	jobs := []job{
		{fp, "/health", probeLimit}, {fp, "/ready", probeLimit}, {fp, "/stats", probeLimit},
		{fp, "/providers", probeLimit}, {fp, "/models?limit=250", fetcherLimit},
		{mp, "/health", probeLimit}, {mp, "/ready", probeLimit}, {mp, "/mcp", probeLimit},
		{regPort, "/health", probeLimit}, {regPort, "/ready", probeLimit}, {regPort, "/stats", probeLimit},
	}
	res := make([]probeResult, len(jobs))
	var wg sync.WaitGroup
	for i := range jobs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res[i] = s.probe(ctx, jobs[i].port, jobs[i].path, fwd, jobs[i].limit)
		}(i)
	}
	wg.Wait()
	fHealth, fReady, fStats, fProviders, fModels := res[0], res[1], res[2], res[3], res[4]
	mHealth, mReady, mProto := res[5], res[6], res[7]
	rHealth, rReady, rStats := res[8], res[9], res[10]

	fetcher := jsonedit.NewObj()
	_ = fetcher.Set("service", "model-fetcher-catalog-api")
	_ = fetcher.Set("port", fp)
	_ = fetcher.Set("role", "auxiliary_metadata_only")
	fetcher.SetRaw("public_model_feed", falseRaw)
	fetcher.SetRaw("backend_uplink", falseRaw)
	_ = fetcher.Set("status", sourceState(fHealth, fReady))
	fetcher.SetRaw("endpoint_status", codesObj("health", fHealth, "ready", fReady, "stats", fStats, "providers", fProviders, "models", fModels))
	fetcher.SetRaw("health", publicJSON(fHealth.body))
	fetcher.SetRaw("ready", publicJSON(fReady.body))
	fetcher.SetRaw("stats", publicJSON(fStats.body))
	fetcher.SetRaw("providers", publicCollection(fProviders.body, "providers"))
	fetcher.SetRaw("models", publicCollection(fModels.body, "models", "data"))
	fetcher.SetRaw("models_count", collectionCount(fModels.body, "models", "data"))
	fetcher.SetRaw("dashboard_available", falseRaw)
	_ = fetcher.Set("note", "Reference metadata only; live wrapper /v1/models remains the public model feed and inference backend.")

	mcp := jsonedit.NewObj()
	_ = mcp.Set("service", "model-fetcher-mcp")
	_ = mcp.Set("port", mp)
	_ = mcp.Set("status", sourceState(mHealth, mReady))
	mcp.SetRaw("endpoint_status", codesObj("health", mHealth, "ready", mReady, "mcp", mProto))
	mcp.SetRaw("health", publicJSON(mHealth.body))
	mcp.SetRaw("ready", publicJSON(mReady.body))
	proto := jsonedit.NewObj()
	proto.SetRaw("http_status", mProto.codeRaw())
	_ = proto.Set("transport", "streamable_http")
	mcp.SetRaw("protocol", proto.Bytes())
	mcp.SetRaw("dashboard_available", falseRaw)
	_ = mcp.Set("note", "MCP transport remains available; its local dashboard is disabled.")

	reg := jsonedit.NewObj()
	_ = reg.Set("service", "model-registry")
	_ = reg.Set("port", regPort)
	_ = reg.Set("status", sourceState(rHealth, rReady))
	reg.SetRaw("endpoint_status", codesObj("health", rHealth, "ready", rReady, "stats", rStats))
	reg.SetRaw("health", publicJSON(rHealth.body))
	reg.SetRaw("ready", publicJSON(rReady.body))
	reg.SetRaw("stats", publicJSON(rStats.body))
	reg.SetRaw("providers", json.RawMessage("{}"))
	reg.SetRaw("models_count", json.RawMessage("0"))
	reg.SetRaw("dashboard_available", falseRaw)
	_ = reg.Set("model_feed", "excluded")
	_ = reg.Set("note", "Control-plane dependency only; provider model rows are excluded from the dashboard feed. Runtime wrappers own their live model metadata and call plans.")

	out := jsonedit.NewObj()
	_ = out.Set("stream_transport", "server_poll_to_sse")
	_ = out.Set("refresh_interval_sec", 5)
	out.SetRaw("model_fetcher", fetcher.Bytes())
	out.SetRaw("model_fetcher_mcp", mcp.Bytes())
	out.SetRaw("model_registry", reg.Bytes())
	return out.Bytes(), nil
}

// buildStatus probes every active wrapper and both model planes concurrently and renders the snapshot
// (DASHBOARD-022). The cache mutex is never held here.
func (s *Server) buildStatus(ctx context.Context, m *snapshotScope, fwd map[string]string) ([]byte, error) {
	cards := make([]card, len(m.active))
	var wg sync.WaitGroup
	for i := range m.active {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cards[i] = s.serviceStatus(ctx, m.active[i], fwd)
		}(i)
	}
	var planes []byte
	var planeErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		planes, planeErr = s.modelPlaneSnapshot(ctx, m.all, fwd)
	}()
	wg.Wait()
	if planeErr != nil {
		return nil, planeErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var pending []scope.Entry
	for _, e := range m.all.Entries() {
		if !m.isActive(e.Name) && e.Name != "dashboard" && e.ServiceKind() != "dashboard" {
			pending = append(pending, e)
		}
	}
	sort.SliceStable(pending, func(i, j int) bool {
		pi, pj := pendingSortPort(pending[i].Obj), pendingSortPort(pending[j].Obj)
		if pi != pj {
			return pi < pj
		}
		return pending[i].Name < pending[j].Name
	})
	for _, e := range pending {
		cards = append(cards, pendingCard(e))
	}

	internal := map[string]bool{}
	inferenceActive, internalActive := 0, 0
	for _, e := range m.active {
		if e.ServiceKind() == "internal" {
			internal[e.Name] = true
			internalActive++
		} else {
			inferenceActive++
		}
	}
	isActive := map[string]bool{}
	for _, e := range m.active {
		isActive[e.Name] = true
	}
	var online, ready, infOnline, infReady, intOnline, pend int
	for _, c := range cards {
		if c.status == "online" {
			online++
		}
		if c.ready != nil && *c.ready {
			ready++
		}
		if c.status == "pending" {
			pend++
		}
		if isActive[c.name] && c.status != "pending" {
			if internal[c.name] {
				if c.status == "online" {
					intOnline++
				}
			} else {
				if c.status == "online" {
					infOnline++
				}
				if c.ready != nil && *c.ready {
					infReady++
				}
			}
		}
	}

	var arr []byte
	arr = append(arr, '[')
	for i, c := range cards {
		if i > 0 {
			arr = append(arr, ',')
		}
		arr = append(arr, c.raw...)
	}
	arr = append(arr, ']')

	counts := jsonedit.NewObj()
	_ = counts.Set("active", len(m.active))
	_ = counts.Set("inference_active", inferenceActive)
	_ = counts.Set("internal_active", internalActive)
	_ = counts.Set("online", online)
	_ = counts.Set("ready", ready)
	_ = counts.Set("inference_online", infOnline)
	_ = counts.Set("inference_ready", infReady)
	_ = counts.Set("internal_online", intOnline)
	_ = counts.Set("pending", pend)

	stream := jsonedit.NewObj()
	_ = stream.Set("transport", "sse")
	_ = stream.Set("source", "bounded server-side snapshots")
	_ = stream.Set("interval_sec", 5)
	stream.SetRaw("authenticated", boolRaw(len(fwd) > 0))

	top := jsonedit.NewObj()
	_ = top.Set("checked_at", s.cfg.Now().Unix())
	top.SetRaw("read_only", trueRaw)
	top.SetRaw("stream", stream.Bytes())
	top.SetRaw("wrappers", arr)
	top.SetRaw("model_planes", planes)
	top.SetRaw("counts", counts.Bytes())
	return top.Bytes(), nil
}
