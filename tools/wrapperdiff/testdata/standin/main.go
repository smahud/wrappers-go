// Parity: n/a (test stand-in for a Go wrapper binary used by the wrapperdiff end-to-end test; stdlib only, never part of a production build)
//
// Command standin is a tiny Nous-shaped HTTP service: it implements just enough of
// POST /v1/chat/completions (bearer check, tags injection, forwarding to the mock
// upstream) to match the recorded Python goldens of the harness self-test
// scenarios selftest-nous-auth-401 and selftest-nous-native-sse. Built with
// -X main.mode=mutated it changes the 401 message and stops injecting tags, which
// the differential run must report as diffs.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
)

var mode = "ok"

func main() {
	host := flag.String("host", "127.0.0.1", "")
	port := flag.Int("port", 0, "")
	flag.Parse()
	token := os.Getenv("BEARER_TOKEN")
	base := os.Getenv("NOUS_BASE_URL")
	key := os.Getenv("NOUS_API_KEY_1")
	mux := http.NewServeMux()
	stamp := func(w http.ResponseWriter) {
		w.Header().Set("X-Process-Time", "1.00ms")
		w.Header().Set("X-Request-ID", "N/A")
	}
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		stamp(w)
		if r.Header.Get("Authorization") != "Bearer "+token {
			msg := "Unauthorized"
			if mode == "mutated" {
				msg = "Not authorized"
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":{"type":"authentication_error","message":%q}}`, msg)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]interface{}
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if mode != "mutated" {
			body["tags"] = []string{"product=wrapper-nous", "client=wrapper-nous", "user=wrapper-nous"}
		}
		out, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/chat/completions", strings.NewReader(string(out)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "*/*")
		if st, _ := body["stream"].(bool); st {
			req.Header.Set("Accept", "text/event-stream")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		ct := resp.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "text/event-stream") {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no")
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
		w.WriteHeader(resp.StatusCode)
		fl, _ := w.(http.Flusher)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				w.Write(buf[:n])
				if fl != nil {
					fl.Flush()
				}
			}
			if err != nil {
				return
			}
		}
	})
	l, err := net.Listen("tcp", fmt.Sprintf("%s:%d", *host, *port))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("standin listening on", l.Addr())
	_ = http.Serve(l, mux)
}
