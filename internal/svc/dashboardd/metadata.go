// Parity: dashboard/app.py:139-153 | DASHBOARD-003, DASHBOARD-007, DASHBOARD-008, DASHBOARD-036

package dashboardd

import (
	"fmt"
	"net/http"
	"sort"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/scope"
)

// httpError is FastAPI's HTTPException: a status and the {"detail": ...} message.
type httpError struct {
	Status int
	Detail string
}

func (e *httpError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Detail) }

// writeHTTPError answers with the FastAPI default error shape (never the OpenAI-style envelope, DASHBOARD-006).
func writeHTTPError(w *httpx.Writer, e *httpError) {
	_ = httpx.WriteJSON(w, e.Status, httpx.DetailBody(e.Detail), nil)
}

// snapshotScope is the result of metadata(): every entry, and the active (production, non-dashboard) entries
// sorted by (port, name).
type snapshotScope struct {
	all    *scope.Wrappers
	active []scope.Entry
}

func (m *snapshotScope) isActive(name string) bool {
	for _, e := range m.active {
		if e.Name == name {
			return true
		}
	}
	return false
}

// metadata re-reads wrappers.json (every request does, DASHBOARD-007). An unreadable or invalid file is 503
// "Authoritative wrapper scope is unavailable"; an active entry without a valid port is 503 "Invalid port
// metadata for <name>" (DASHBOARD-008). Pending entries are never port-validated.
func (s *Server) metadata() (*snapshotScope, *httpError) {
	w, err := s.src.Load()
	if err != nil {
		return nil, &httpError{http.StatusServiceUnavailable, "Authoritative wrapper scope is unavailable"}
	}
	var active []scope.Entry
	for _, e := range w.Entries() {
		if e.Production() && e.Name != "dashboard" && e.ServiceKind() != "dashboard" {
			active = append(active, e)
		}
	}
	sort.SliceStable(active, func(i, j int) bool {
		pi, pj := sortPort(active[i].Obj), sortPort(active[j].Obj)
		if pi != pj {
			return pi < pj
		}
		return active[i].Name < active[j].Name
	})
	for _, e := range active {
		if _, ok := e.Port(); !ok {
			return nil, &httpError{http.StatusServiceUnavailable, "Invalid port metadata for " + e.Name}
		}
	}
	return &snapshotScope{all: w, active: active}, nil
}

// sortPort is `entry.get("port", 65536)` as a sort key: JSON numbers (and booleans, which are ints in Python)
// by value, a missing or non-numeric port last.
func sortPort(o *jsonedit.Obj) float64 {
	raw, ok := o.Get("port")
	if !ok {
		return 65536
	}
	switch string(raw) {
	case "true":
		return 1
	case "false":
		return 0
	}
	if n, ok := parseNumber(raw); ok {
		return n.float()
	}
	return 65536
}

// pendingSortPort is the card sort key of pending entries: `port if isinstance(port, int) else 65536`.
func pendingSortPort(o *jsonedit.Obj) float64 {
	raw, ok := o.Get("port")
	if !ok {
		return 65536
	}
	switch string(raw) {
	case "true":
		return 1
	case "false":
		return 0
	}
	if n, ok := parseNumber(raw); ok && n.isInt {
		return n.float()
	}
	return 65536
}
