// Parity: n/a (archlint fixture)
package proxy

import "encoding/json"

type Req struct {
	Model string `json:"model"` // want R2
}

func parse(b []byte) {
	var r Req
	_ = json.Unmarshal(b, &r) // want R2
}
