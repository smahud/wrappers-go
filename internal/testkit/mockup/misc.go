// Parity: tests/e2e_runtime/mock_upstream.py:300-328 (models), openrouter/src/main.py:3534-3640 (provisioning keys) | CONTRACT-051
package mockup

import (
	"strings"
)

func (s *Server) modelsProgram(path string) program {
	p := strings.TrimPrefix(path, "/api")
	if strings.HasPrefix(p, "/v1/models/") {
		id := strings.TrimPrefix(p, "/v1/models/")
		if strings.HasSuffix(id, "/endpoints") {
			id = strings.TrimSuffix(id, "/endpoints")
			return jsonProgram(200, obj{{"data", obj{{"id", id}, {"endpoints", []interface{}{}}}}})
		}
		return jsonProgram(200, obj{{"id", id}, {"object", "model"}, {"created", 0}, {"owned_by", "mock"}})
	}
	s.mu.Lock()
	override := s.models
	s.mu.Unlock()
	if override != nil {
		return program{status: 200, header: map[string]string{"Content-Type": ctJSON}, segs: segsOf(override)}
	}
	if strings.HasPrefix(path, "/api/") {
		data := make([]interface{}, 0, len(Modes)+2)
		for _, m := range Modes {
			data = append(data, orModel("mock/"+m, "0", "0"))
		}
		data = append(data, orModel("mock/free-model:free", "0", "0"), orModel("mock/paid-model", "0.000001", "0.000002"))
		return jsonProgram(200, obj{{"data", data}})
	}
	data := make([]interface{}, 0, len(Modes)+1)
	for _, m := range Modes {
		data = append(data, obj{{"id", "mock/" + m}, {"object", "model"}, {"created", 0}, {"owned_by", "mock"}})
	}
	data = append(data, obj{{"id", "mock/default"}, {"object", "model"}, {"created", 0}, {"owned_by", "mock"}})
	return jsonProgram(200, obj{{"object", "list"}, {"data", data}})
}

func orModel(id, prompt, completion string) obj {
	return obj{{"id", id}, {"name", id}, {"created", 0}, {"context_length", 8192},
		{"pricing", obj{{"prompt", prompt}, {"completion", completion}}},
		{"top_provider", obj{{"context_length", 8192}, {"max_completion_tokens", 4096}}},
		{"supported_parameters", []interface{}{"tools", "temperature", "max_tokens"}}}
}

func (s *Server) catalogProgram(rec *Request) program {
	path := rec.Path
	switch {
	case path == "/api/v1/credits":
		return jsonProgram(200, obj{{"data", obj{{"total_credits", 10}, {"total_usage", 0}}}})
	case path == "/api/v1/key":
		return jsonProgram(200, obj{{"data", obj{{"label", "mock-key"}, {"limit", nil}, {"usage", 0}, {"is_free_tier", true}}}})
	}
	return s.otherProgram(rec, nil)
}

func keyObj(hash string) obj {
	return obj{{"hash", hash}, {"name", "mock-" + hash}, {"label", "mock"}, {"disabled", false}, {"limit", nil}, {"usage", 0}}
}

// otherProgram serves the provisioning keys API and a 404 for everything else.
func (s *Server) otherProgram(rec *Request, _ interface{}) program {
	p := rec.Path
	switch {
	case p == "/api/v1/keys" && rec.Method == "GET":
		return jsonProgram(200, obj{{"data", []interface{}{keyObj("mockhash1"), keyObj("mockhash2")}}})
	case p == "/api/v1/keys" && rec.Method == "POST":
		return jsonProgram(200, obj{{"data", keyObj("mockhashnew")}, {"key", "sk-or-v1-mock-new-key"}})
	case strings.HasPrefix(p, "/api/v1/keys/"):
		hash := strings.TrimPrefix(p, "/api/v1/keys/")
		switch rec.Method {
		case "GET", "PATCH":
			return jsonProgram(200, obj{{"data", keyObj(hash)}})
		case "DELETE":
			return jsonProgram(200, obj{{"data", obj{{"success", true}}}})
		}
	}
	return jsonProgram(404, errBody("mock: no route "+rec.Method+" "+p+" (page not found)", "not_found"))
}
