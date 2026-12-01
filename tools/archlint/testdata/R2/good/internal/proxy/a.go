// Parity: n/a (archlint fixture)
package proxy

import "encoding/json"

func parse(b []byte) {
	var o map[string]json.RawMessage
	_ = json.Unmarshal(b, &o)
	var v interface{}
	_ = json.Unmarshal(b, &v)
}
