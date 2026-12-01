// Parity: n/a (archlint fixture)
package x

import "net/http"

func h(w http.ResponseWriter) {
	w.WriteHeader(200) // want R4
}
