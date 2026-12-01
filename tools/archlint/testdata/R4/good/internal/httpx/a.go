// Parity: n/a (archlint fixture)
package httpx

import "net/http"

func h(w http.ResponseWriter) {
	w.WriteHeader(200)
}
