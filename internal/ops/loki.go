// Parity: nvidia-python/src/loki_push.py:21-217 | LOKI-001, LOKI-002, LOKI-003
package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

// LokiConfig holds configuration for the Loki pusher.
type LokiConfig struct {
	PushURL          string
	SourceFile       string
	BatchSize        int
	FlushInterval    time.Duration
	Labels           map[string]string
	TenantID         string
	TLSVerify        bool
	MaxBuffer        int
	AuthFailureLimit int
}

// LokiPusher reads events from a source file and pushes them to Loki in batches.
// Uses synchronous push with mutex-protected batch queue (LOKI-001/002 fix).
type LokiPusher struct {
	cfg          LokiConfig
	batch        []string
	lastFlush    time.Time
	client       *http.Client
	authFailures int
	disabled     bool
	mu           sync.Mutex
}

// NewLokiPusher creates a new Loki pusher with the given config.
func NewLokiPusher(cfg LokiConfig) *LokiPusher {
	return &LokiPusher{
		cfg:       cfg,
		batch:     make([]string, 0, cfg.BatchSize),
		lastFlush: time.Now(),
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// ProcessLine adds a line to the batch and flushes if batch size is reached.
// Uses synchronous push to match Python's fire-and-forget with task retention (LOKI-002 fix).
func (p *LokiPusher) ProcessLine(line string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.disabled {
		return
	}
	line = trimSpace(line)
	if line == "" {
		return
	}
	p.batch = append(p.batch, line)
	if len(p.batch) > p.cfg.MaxBuffer {
		dropped := len(p.batch) - p.cfg.MaxBuffer
		p.batch = p.batch[dropped:]
		fmt.Fprintf(os.Stderr, "[loki_push] buffer cap %d exceeded — dropped %d oldest records\n", p.cfg.MaxBuffer, dropped)
	}
	if len(p.batch) >= p.cfg.BatchSize {
		snapshot := p.batch[:p.cfg.BatchSize]
		p.batch = p.batch[p.cfg.BatchSize:]
		// Push synchronously (Python uses fire-and-forget with retained task reference)
		p.doPushChunk(snapshot)
	}
}

// doPushChunk sends the current batch to Loki (internal, called by worker).
func (p *LokiPusher) doPushChunk(snapshot []string) {
	baseTimeNs := time.Now().UnixNano()

	streams := make([]map[string]interface{}, 1)
	streams[0] = map[string]interface{}{
		"stream": p.cfg.Labels,
		"values": make([][]string, len(snapshot)),
	}
	for i, line := range snapshot {
		streams[0]["values"].([][]string)[i] = []string{
			fmt.Sprintf("%d", baseTimeNs+int64(i)),
			line,
		}
	}

	payload := map[string]interface{}{"streams": streams}
	payloadBytes, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", p.cfg.PushURL, bytes.NewReader(payloadBytes))
	if err != nil {
		fmt.Fprintf(os.Stderr, "[loki_push] error creating request: %v\n", err)
		p.handlePushError(len(snapshot), 0)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if p.cfg.TenantID != "" {
		req.Header.Set("X-Scope-OrgID", p.cfg.TenantID)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[loki_push] error: %v\n", err)
		p.handlePushError(len(snapshot), 0)
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)

	if 200 <= resp.StatusCode && resp.StatusCode < 300 {
		p.handleSuccess(len(snapshot))
	} else if resp.StatusCode == 401 || resp.StatusCode == 403 {
		p.handleAuthFailure(len(snapshot), resp.StatusCode)
	} else if 400 <= resp.StatusCode && resp.StatusCode < 500 {
		p.handleClientError(len(snapshot), resp.StatusCode)
	} else {
		fmt.Fprintf(os.Stderr, "[loki_push] HTTP %d\n", resp.StatusCode)
		p.handlePushError(len(snapshot), resp.StatusCode)
	}
}

func (p *LokiPusher) handleSuccess(sent int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.authFailures = 0
	p.batch = p.batch[sent:]
	fmt.Fprintf(os.Stdout, "[loki_push] flushed %d records\n", sent)
}

func (p *LokiPusher) handleAuthFailure(sent, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.authFailures++
	// doPushChunk already sliced the batch, don't slice again (LOKI-002 fix)
	if p.authFailures >= p.cfg.AuthFailureLimit && !p.disabled {
		p.disabled = true
		p.batch = nil
		fmt.Fprintf(os.Stderr, "[loki_push] HTTP %d auth failure repeated %dx — Loki pushes DISABLED (fix LOKI_TENANT_ID/credentials and restart to re-enable)\n", status, p.authFailures)
	} else {
		fmt.Fprintf(os.Stderr, "[loki_push] HTTP %d\n", status)
	}
}

func (p *LokiPusher) handleClientError(sent, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// doPushChunk already sliced the batch, don't slice again (LOKI-002 fix)
	fmt.Fprintf(os.Stderr, "[loki_push] HTTP %d — dropped %d records\n", status, sent)
}

func (p *LokiPusher) handlePushError(sent, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// doPushChunk already sliced the batch, don't slice again (LOKI-002 fix)
	if len(p.batch) > p.cfg.MaxBuffer {
		dropped := len(p.batch) - p.cfg.MaxBuffer
		p.batch = p.batch[dropped:]
		fmt.Fprintf(os.Stderr, "[loki_push] buffer cap %d exceeded — dropped %d oldest records\n", p.cfg.MaxBuffer, dropped)
	}
	p.lastFlush = time.Now()
}

// Tail reads the entire source file and pushes all lines (once mode).
func (p *LokiPusher) Tail(ctx context.Context) error {
	data, err := os.ReadFile(p.cfg.SourceFile)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	lines := splitLines(string(data))
	for _, line := range lines {
		p.ProcessLine(line)
	}
	p.flushBatch()
	// flush remaining batch synchronously
	p.mu.Lock()
	if !p.disabled && len(p.batch) > 0 {
		snapshot := p.batch
		p.batch = nil
		p.mu.Unlock()
		p.doPushChunk(snapshot)
	} else {
		p.mu.Unlock()
	}
	return nil
}

// Daemon tails the source file continuously and pushes new lines.
func (p *LokiPusher) Daemon(ctx context.Context) error {
	pos := int64(0)
	if info, err := os.Stat(p.cfg.SourceFile); err == nil {
		pos = info.Size()
	}
	fmt.Fprintf(os.Stdout, "[loki_push] daemon watching %s\n", p.cfg.SourceFile)

	readTicker := time.NewTicker(500 * time.Millisecond)
	defer readTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			// Flush remaining batch on shutdown
			p.mu.Lock()
			if !p.disabled && len(p.batch) > 0 {
				snapshot := p.batch
				p.batch = nil
				p.mu.Unlock()
				p.doPushChunk(snapshot)
			} else {
				p.mu.Unlock()
			}
			return nil
		case <-readTicker.C:
			info, err := os.Stat(p.cfg.SourceFile)
			if err != nil {
				if time.Since(p.lastFlush) >= p.cfg.FlushInterval && len(p.batch) > 0 {
					p.flushBatch()
				}
				continue
			}
			if info.Size() <= pos {
				if time.Since(p.lastFlush) >= p.cfg.FlushInterval && len(p.batch) > 0 {
					p.flushBatch()
				}
				continue
			}

			f, err := os.Open(p.cfg.SourceFile)
			if err != nil {
				continue
			}
			f.Seek(pos, 0)
			buf := make([]byte, info.Size()-pos)
			f.Read(buf)
			pos = info.Size()
			f.Close()

			lines := splitLines(string(buf))
			for _, line := range lines {
				p.ProcessLine(line)
			}
			p.lastFlush = time.Now()

			if time.Since(p.lastFlush) >= p.cfg.FlushInterval && len(p.batch) > 0 {
				p.flushBatch()
			}
		}
	}
}

// flushBatch sends any remaining batch synchronously.
func (p *LokiPusher) flushBatch() {
	p.mu.Lock()
	if p.disabled || len(p.batch) == 0 {
		p.mu.Unlock()
		return
	}
	snapshot := p.batch
	p.batch = nil
	p.mu.Unlock()
	p.doPushChunk(snapshot)
}
