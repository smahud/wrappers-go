// Parity: nvidia-python/src/alert_history.py:23-103 | ALERT-001, ALERT-002
package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// AlertClassifier classifies events into alert categories.
type AlertClassifier struct {
	mu       sync.Mutex
	dedupe   map[string]float64 // key -> last emit timestamp (ms)
	windowMs float64
}

// AlertKind represents the kind of alert.
type AlertKind string

const (
	AlertKindExhaustion       AlertKind = "exhaustion"
	AlertKindRateLimit        AlertKind = "rate_limit"
	AlertKindUpstream5xx      AlertKind = "upstream_5xx"
	AlertKindModelUnavailable AlertKind = "model_unavailable"
	AlertKindPacing           AlertKind = "pacing"
	AlertKindKeyDisabled      AlertKind = "key_disabled"
)

// AlertSeverity represents the severity of an alert.
type AlertSeverity string

const (
	AlertSeverityCritical AlertSeverity = "critical"
	AlertSeverityWarn     AlertSeverity = "warn"
	AlertSeverityInfo     AlertSeverity = "info"
)

// AlertRecord is a deduplicated alert record written to the output file.
type AlertRecord struct {
	TSISO     string        `json:"ts_iso"`
	TSSource  string        `json:"ts_source,omitempty"`
	Kind      AlertKind     `json:"kind"`
	Severity  AlertSeverity `json:"severity"`
	Msg       string        `json:"msg,omitempty"`
	Model     string        `json:"model,omitempty"`
	KeyLabel  string        `json:"key_label,omitempty"`
	Attempt   interface{}   `json:"attempt,omitempty"`
	Status    interface{}   `json:"status,omitempty"`
	ClientIP  string        `json:"client_ip,omitempty"`
	Scope     string        `json:"scope,omitempty"`
	InFlight  interface{}   `json:"in_flight,omitempty"`
	Scheme    string        `json:"scheme,omitempty"`
	RPM       interface{}   `json:"rpm,omitempty"`
	LatencyMs interface{}   `json:"latency_ms,omitempty"`
}

// NewAlertClassifier creates a new alert classifier with the given dedupe window.
func NewAlertClassifier(dedupeWindowSec float64) *AlertClassifier {
	return &AlertClassifier{
		dedupe:   make(map[string]float64),
		windowMs: dedupeWindowSec * 1000,
	}
}

// Classification regexes (compiled once, case-insensitive).
var (
	rxExhaust  = regexp.MustCompile(`(?i)exhaust|all.*keys.*failed`)
	rx429      = regexp.MustCompile(`(?i)429|rate\.limit`)
	rx5xx      = regexp.MustCompile(`(?i)5\d\d|upstream.*5\d\d`)
	rxUnavail  = regexp.MustCompile(`(?i)unavailable|model.*not.*found`)
	rxPacing   = regexp.MustCompile(`(?i)pacing|throttle|enabled_pacing`)
	rxDisabled = regexp.MustCompile(`(?i)key_disabled|key.*disabled`)
)

// Classify classifies an event into an alert kind and severity.
// Returns nil if the event doesn't match any alert pattern.
func (c *AlertClassifier) Classify(ev map[string]interface{}) *AlertRecord {
	msg, _ := ev["msg"].(string)

	var kind AlertKind
	var severity AlertSeverity

	switch {
	case rxExhaust.MatchString(msg):
		kind = AlertKindExhaustion
		severity = AlertSeverityCritical
	case rx429.MatchString(msg):
		kind = AlertKindRateLimit
		severity = AlertSeverityWarn
	case rx5xx.MatchString(msg):
		kind = AlertKindUpstream5xx
		severity = AlertSeverityWarn
	case rxUnavail.MatchString(msg):
		kind = AlertKindModelUnavailable
		severity = AlertSeverityWarn
	case rxPacing.MatchString(msg):
		kind = AlertKindPacing
		severity = AlertSeverityInfo
	case rxDisabled.MatchString(msg):
		kind = AlertKindKeyDisabled
		severity = AlertSeverityWarn
	default:
		return nil
	}

	model, _ := ev["model"].(string)
	key := string(kind) + ":" + model

	// Check dedupe window
	c.mu.Lock()
	nowMs := float64(time.Now().UnixNano()) / 1e6
	last := c.dedupe[key]
	if nowMs-last < c.windowMs {
		c.mu.Unlock()
		return nil
	}
	c.dedupe[key] = nowMs
	c.mu.Unlock()

	// Build record
	rec := &AlertRecord{
		TSISO:     time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		TSSource:  getString(ev, "ts"),
		Kind:      kind,
		Severity:  severity,
		Msg:       msg,
		Model:     model,
		KeyLabel:  getStringOr(ev, "key_label", getString(ev, "key")),
		Attempt:   ev["attempt"],
		Status:    ev["status"],
		ClientIP:  getString(ev, "client_ip"),
		Scope:     getString(ev, "scope"),
		InFlight:  ev["in_flight"],
		Scheme:    getString(ev, "scheme"),
		RPM:       ev["rpm"],
		LatencyMs: ev["latency_ms"],
	}

	return rec
}

// ShouldEmit checks if an alert should be emitted based on the dedupe window.
// Returns true if the alert should be emitted, false if it's within the dedupe window.
func (c *AlertClassifier) ShouldEmit(kind AlertKind, model string) bool {
	key := string(kind) + ":" + model
	c.mu.Lock()
	defer c.mu.Unlock()
	nowMs := float64(time.Now().UnixNano()) / 1e6
	last := c.dedupe[key]
	if nowMs-last < c.windowMs {
		return false
	}
	c.dedupe[key] = nowMs
	return true
}

// EmitAlert creates an alert record from an event and its classification.
func (c *AlertClassifier) EmitAlert(ev map[string]interface{}, cls *AlertRecord) *AlertRecord {
	return cls
}

// PruneDedupe removes stale entries from the dedupe map.
// Should be called periodically (e.g., every dedupeWindowSec * 2).
func (c *AlertClassifier) PruneDedupe() {
	c.mu.Lock()
	defer c.mu.Unlock()
	cutoff := float64(time.Now().UnixNano())/1e6 - c.windowMs*2
	for key, ts := range c.dedupe {
		if ts < cutoff {
			delete(c.dedupe, key)
		}
	}
}

// AlertProcessor processes events from a source file and writes alerts to an output file.
type AlertProcessor struct {
	Source      string
	Output      string
	Classifier  *AlertClassifier
	pruneWG     sync.WaitGroup
	pruneCtx    context.Context
	pruneCancel context.CancelFunc
}

// NewAlertProcessor creates a new alert processor.
func NewAlertProcessor(source, output string, dedupeWindowSec float64) *AlertProcessor {
	return &AlertProcessor{
		Source:     source,
		Output:     output,
		Classifier: NewAlertClassifier(dedupeWindowSec),
	}
}

// ProcessLine processes a single JSONL line.
// Python quirk (ALERT-003): non-object JSON lines (123, "x", null) raise
// AttributeError when accessing .get() on the decoded value, which is not
// caught per-line; the daemon's outer handler logs and drops the rest of the batch.
func (p *AlertProcessor) ProcessLine(line string) error {
	line = trimSpace(line)
	if line == "" {
		return nil
	}

	var raw interface{}
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		// Invalid JSON: treat as raw message (Python catches JSONDecodeError)
		dummyEv := map[string]interface{}{
			"msg": line,
			"ts":  time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		}
		if cls := p.Classifier.Classify(dummyEv); cls != nil {
			return p.writeAlert(cls)
		}
		return nil
	}

	// Python: json.loads returns int/string/null for non-object JSON,
	// then ev.get() raises AttributeError. We replicate by asserting to map.
	ev, ok := raw.(map[string]interface{})
	if !ok {
		// Non-object JSON: let it fail like Python's AttributeError
		// This will propagate up and cause the batch to be dropped
		return fmt.Errorf("non-object JSON line: %s", line)
	}

	if cls := p.Classifier.Classify(ev); cls != nil {
		return p.writeAlert(cls)
	}
	return nil
}

// writeAlert writes an alert record to the output file.
func (p *AlertProcessor) writeAlert(rec *AlertRecord) error {
	// Ensure output directory exists
	if err := os.MkdirAll(filepath.Dir(p.Output), 0755); err != nil {
		return err
	}

	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(p.Output, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	_, err = f.Write(append(data, '\n'))
	return err
}

// ModeOnce processes the entire source file once and exits.
func (p *AlertProcessor) ModeOnce() (int, error) {
	data, err := os.ReadFile(p.Source)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, err // caller handles exit code
		}
		return 0, err
	}

	lines := splitLines(string(data))
	count := 0
	for _, line := range lines {
		p.ProcessLine(line)
		count++
	}
	return count, nil
}

// ModeDaemon tails the source file and processes new lines continuously.
func (p *AlertProcessor) ModeDaemon(ctx context.Context) error {
	// Start at current end of file
	pos := int64(0)
	if info, err := os.Stat(p.Source); err == nil {
		pos = info.Size()
	}

	// Start dedupe pruning with context cancellation (archlint R7 fix)
	p.pruneCtx, p.pruneCancel = context.WithCancel(context.Background())
	pruneTicker := time.NewTicker(time.Duration(p.Classifier.windowMs) * time.Millisecond)
	if p.Classifier.windowMs < 60000 {
		pruneTicker = time.NewTicker(60 * time.Second)
	}
	defer pruneTicker.Stop()

	p.pruneWG.Add(1)
	go func() {
		defer p.pruneWG.Done()
		for {
			select {
			case <-p.pruneCtx.Done():
				return
			case <-pruneTicker.C:
				p.Classifier.PruneDedupe()
			}
		}
	}()

	readTicker := time.NewTicker(500 * time.Millisecond)
	defer readTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			// Stop prune goroutine and wait for it to exit
			if p.pruneCancel != nil {
				p.pruneCancel()
			}
			p.pruneWG.Wait()
			return nil
		case <-readTicker.C:
			info, err := os.Stat(p.Source)
			if err != nil {
				if !os.IsNotExist(err) {
					continue
				}
				continue
			}
			// Python behavior: if file was rotated (os.replace), size may be < pos.
			// We stay stalled until the new file grows past the old offset.
			if info.Size() <= pos {
				continue
			}

			f, err := os.Open(p.Source)
			if err != nil {
				continue
			}
			if _, err := f.Seek(pos, 0); err != nil {
				f.Close()
				continue
			}
			buf := make([]byte, info.Size()-pos)
			_, _ = f.Read(buf)
			pos = info.Size()
			f.Close()

			lines := splitLines(string(buf))
			for _, line := range lines {
				p.ProcessLine(line)
			}
		}
	}
}

// ModeTop prints the top N alerts by count.
func (p *AlertProcessor) ModeTop(n int) error {
	data, err := os.ReadFile(p.Output)
	if err != nil {
		if os.IsNotExist(err) {
			println("(no alert-history yet)")
			return nil
		}
		return err
	}

	lines := splitLines(string(data))
	type aggKey struct {
		kind, model, severity string
	}
	seen := make(map[aggKey]struct {
		count int
		last  string
	})

	for _, line := range lines {
		line = trimSpace(line)
		if line == "" {
			continue
		}
		var rec AlertRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		k := aggKey{string(rec.Kind), rec.Model, string(rec.Severity)}
		entry := seen[k]
		entry.count++
		if rec.TSISO > entry.last {
			entry.last = rec.TSISO
		}
		seen[k] = entry
	}

	type topItem struct {
		Kind     string
		Model    string
		Severity string
		Count    int
		Last     string
	}
	var items []topItem
	for k, v := range seen {
		items = append(items, topItem{
			Kind:     k.kind,
			Model:    k.model,
			Severity: k.severity,
			Count:    v.count,
			Last:     v.last,
		})
	}

	// Sort by count descending
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if items[j].Count > items[i].Count {
				items[i], items[j] = items[j], items[i]
			}
		}
	}

	if n > len(items) {
		n = len(items)
	}
	for i := 0; i < n; i++ {
		it := items[i]
		sev := it.Severity
		if len(sev) < 8 {
			sev += strings.Repeat(" ", 8-len(sev))
		}
		kind := it.Kind
		if len(kind) < 18 {
			kind += strings.Repeat(" ", 18-len(kind))
		}
		countStr := itoa(it.Count)
		if len(countStr) < 5 {
			countStr = strings.Repeat(" ", 5-len(countStr)) + countStr
		}
		println(sev + " | " + kind + " | " + countStr + " alerts | last: " + it.Last + " | model=" + it.Model)
	}

	return nil
}

// ModeTail runs tail -n 100 -f on the output file.
func (p *AlertProcessor) ModeTail() error {
	// Use os/exec to run tail -n 100 -f
	cmd := exec.Command("tail", "-n", "100", "-f", p.Output)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// Helpers

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func getStringOr(m map[string]interface{}, key, fallback string) string {
	if v, ok := m[key].(string); ok && v != "" {
		return v
	}
	return fallback
}
