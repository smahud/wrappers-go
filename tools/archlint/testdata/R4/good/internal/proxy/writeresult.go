// Parity: n/a (archlint fixture)
package proxy

import "net/http"

func h(w http.ResponseWriter) {
	w.WriteHeader(200)
}
