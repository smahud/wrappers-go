// Parity: nvidia-python/src/main.py:4955-4957 (body reading) | NVIDIA-040
package httpx

import (
	"io"
	"net/http"
)

// ReadBody reads the entire request body and returns it as bytes.
// It handles errors by returning an empty slice and the error.
// The caller is responsible for closing the request body if needed.
func ReadBody(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	return io.ReadAll(req.Body)
}
