// Parity: openrouter/src/metrics.py:25-95 ; nous/src/main.py:2559-2606,3178 | METRICS-016, CONTRACT-042
package metrics

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// marshalLocked serialises the snapshot document (requests, tokens_in,
// tokens_out, errors, per_model, per_key, hourly, activity, saved_at). It must
// be called with j.mu held and returns the bytes and a monotonically
// increasing sequence number used to order concurrent file writes.
func (j *JSONStore) marshalLocked() ([]byte, uint64) {
	var b bytes.Buffer
	put := func(v interface{}) {
		raw, err := marshalNoEscape(v)
		if err != nil {
			raw = []byte("null")
		}
		b.Write(raw)
	}
	fmt.Fprintf(&b, `{"requests":%d,"tokens_in":%d,"tokens_out":%d,"errors":%d,`, j.requests, j.tokensIn, j.tokensOut, j.errors)
	b.WriteString(`"per_model":{`)
	for i, k := range j.perModel.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		put(k)
		b.WriteByte(':')
		put(j.perModel.m[k])
	}
	b.WriteString(`},"per_key":{`)
	for i, k := range j.perKey.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		put(k)
		b.WriteByte(':')
		put(j.perKey.m[k])
	}
	b.WriteString(`},"hourly":{`)
	first := true
	for _, k := range j.legacyHourly.keys {
		// A legacy string key equal to a live int key is dropped: after the
		// original's duplicate-key dump the live (later) value wins on load.
		if n, err := strconv.ParseInt(k, 10, 64); err == nil {
			if _, live := j.hourly[n]; live {
				continue
			}
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		put(k)
		b.WriteByte(':')
		put(j.legacyHourly.m[k])
	}
	for _, k := range j.hourlyOrder {
		if !first {
			b.WriteByte(',')
		}
		first = false
		put(strconv.FormatInt(k, 10))
		b.WriteByte(':')
		put(j.hourly[k])
	}
	b.WriteString(`},"activity":[`)
	for i := range j.activity {
		if i > 0 {
			b.WriteByte(',')
		}
		put(j.activity[i])
	}
	b.WriteString(`],"saved_at":`)
	put(unixSeconds(j.clock.Now()))
	b.WriteByte('}')
	j.seq++
	return b.Bytes(), j.seq
}

// Persist writes the snapshot now (shutdown flush and tests). Errors are
// swallowed like the original and counted in PersistErrors.
func (j *JSONStore) Persist() error {
	j.mu.Lock()
	snap, seq := j.marshalLocked()
	j.lastPersist = j.clock.Now()
	j.mu.Unlock()
	j.writeSnapshot(snap, seq, true)
	return nil
}

// Close performs the final snapshot flush. Idempotent.
func (j *JSONStore) Close() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	j.closed = true
	j.mu.Unlock()
	return j.Persist()
}

// writeSnapshot writes snap atomically (tmp file + rename; fsync only for the
// explicit flush/shutdown path, never on the request path). Older sequence
// numbers never overwrite a newer snapshot.
func (j *JSONStore) writeSnapshot(snap []byte, seq uint64, durable bool) {
	if snap == nil || j.path == "" {
		return
	}
	j.fileMu.Lock()
	defer j.fileMu.Unlock()
	if seq <= j.writtenSeq {
		return
	}
	if err := writeFileAtomic(j.path, snap, durable); err != nil {
		j.persistErrs++
		j.logf("warn", "[metrics] snapshot write failed: %v", err)
		return
	}
	j.writtenSeq = seq
}

func writeFileAtomic(path string, data []byte, durable bool) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if durable {
		if err := f.Sync(); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// toInt mirrors int(data.get(key, 0)) for a JSON value: numbers truncate,
// numeric strings parse, booleans are 0/1; anything else is an error (the
// original raises and swallows, leaving earlier assignments in place).
func toInt(raw json.RawMessage, present bool) (int64, error) {
	if !present {
		return 0, nil
	}
	s := strings.TrimSpace(string(raw))
	switch {
	case s == "true":
		return 1, nil
	case s == "false":
		return 0, nil
	case s == "null" || s == "":
		return 0, fmt.Errorf("null")
	case s[0] == '"':
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, err
		}
		n, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
		return n, err
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return int64(f), nil
}

func isJSONObject(raw json.RawMessage) bool {
	s := bytes.TrimSpace(raw)
	return len(s) > 0 && s[0] == '{'
}

// decodeOrdered walks a JSON object in document order; a duplicate key
// replaces the value but keeps its first position (Python dict semantics).
func decodeOrdered(raw json.RawMessage, fn func(key string, val json.RawMessage)) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return
		}
		key, ok := kt.(string)
		if !ok {
			return
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return
		}
		fn(key, v)
	}
}

// loadPersisted restores the last snapshot. Any failure is swallowed; fields
// are assigned in the original order so a malformed counter keeps the
// earlier ones, like the original.
func (j *JSONStore) loadPersisted() {
	if j.path == "" {
		return
	}
	data, err := os.ReadFile(j.path)
	if err != nil {
		return
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || top == nil {
		return
	}
	get := func(k string) (json.RawMessage, bool) { v, ok := top[k]; return v, ok }
	var err2 error
	if raw, ok := get("requests"); true {
		if j.requests, err2 = toInt(raw, ok); err2 != nil {
			return
		}
	}
	if raw, ok := get("tokens_in"); true {
		if j.tokensIn, err2 = toInt(raw, ok); err2 != nil {
			return
		}
	}
	if raw, ok := get("tokens_out"); true {
		if j.tokensOut, err2 = toInt(raw, ok); err2 != nil {
			return
		}
	}
	if raw, ok := get("errors"); true {
		if j.errors, err2 = toInt(raw, ok); err2 != nil {
			return
		}
	}
	if raw, ok := get("per_model"); ok && isJSONObject(raw) {
		decodeOrdered(raw, func(k string, v json.RawMessage) {
			if !isJSONObject(v) {
				return
			}
			m := &modelCounters{}
			if json.Unmarshal(v, m) == nil {
				j.perModel.set(k, m)
			}
		})
	}
	if raw, ok := get("per_key"); ok && isJSONObject(raw) {
		decodeOrdered(raw, func(k string, v json.RawMessage) {
			if !isJSONObject(v) {
				return
			}
			c := &keyCounters{}
			if json.Unmarshal(v, c) == nil {
				j.perKey.set(k, c)
			}
		})
	}
	if raw, ok := get("hourly"); ok && isJSONObject(raw) {
		decodeOrdered(raw, func(k string, v json.RawMessage) {
			if !isJSONObject(v) {
				return
			}
			h := &hourBucket{}
			if json.Unmarshal(v, h) == nil {
				j.legacyHourly.set(k, h)
			}
		})
	}
	if raw, ok := get("activity"); ok {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) == nil {
			if len(items) > activityCap {
				items = items[len(items)-activityCap:]
			}
			for _, it := range items {
				if !isJSONObject(it) {
					continue
				}
				var row ActivityRow
				if json.Unmarshal(it, &row) == nil {
					j.activity = append(j.activity, row)
				}
			}
		}
	}
}
