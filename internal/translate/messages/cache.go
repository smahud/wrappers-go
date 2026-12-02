// Parity: common/translations/shared.py:213-229; nvidia-python/src/anthropic_compat.py:34-56,297-300 | TRANSLATIONS-049
package messages

import (
	"bytes"
	"encoding/json"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// StripCacheControl is strip_cache_control: it removes every "cache_control" key from nested objects, in place, and
// returns o. Cross-dialect Anthropic->Chat conversions call it on a clone; native paths never call it, and the
// Chat->Anthropic converter never emits cache_control. TRANSLATIONS-049.
func StripCacheControl(o *jsonedit.Obj) *jsonedit.Obj {
	if o == nil {
		return nil
	}
	stripObj(o)
	return o
}

// StripCacheControlRaw is StripCacheControl for any raw JSON value (object or array); the input is not modified and the
// returned value is the same bytes when nothing had to be removed.
func StripCacheControlRaw(r json.RawMessage) json.RawMessage {
	out, _ := stripRaw(raw(r))
	return out
}

func mayHaveCacheControl(r raw) bool {
	return bytes.Contains(r, []byte("cache_control")) || bytes.Contains(r, []byte(`\u`))
}

func stripObj(o *jsonedit.Obj) bool {
	changed := false
	if o.Has("cache_control") {
		o.Delete("cache_control")
		changed = true
	}
	for _, m := range o.Members() {
		if k := kindOf(raw(m.Raw)); k != kObj && k != kArr {
			continue
		}
		if nr, ch := stripRaw(raw(m.Raw)); ch {
			o.SetRaw(m.Key, nr)
			changed = true
		}
	}
	return changed
}

func stripRaw(r raw) (raw, bool) {
	if !mayHaveCacheControl(r) {
		return r, false
	}
	switch kindOf(r) {
	case kObj:
		o, ok := parseObj(r)
		if !ok {
			return r, false
		}
		stripObj(o)
		// Re-serialise whenever the text mentions cache_control: the parse collapses duplicate keys the way Python's
		// json.loads does, so a shadowed duplicate "cache_control" member cannot survive in the forwarded bytes.
		if nb := o.Bytes(); !bytes.Equal(nb, r) {
			return nb, true
		}
		return r, false
	case kArr:
		els, _ := arrElems(r)
		changed := false
		for i, e := range els {
			if ne, ch := stripRaw(e); ch {
				els[i] = ne
				changed = true
			}
		}
		if !changed {
			return r, false
		}
		return joinRaw(els), true
	}
	return r, false
}
