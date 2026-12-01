package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
)

type action func(*http.Request) (any, error)

func endpoint(fn action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		result, err := fn(r)
		if err != nil {
			status, detail := 500, "Could not update publication"
			var p *problem
			var tooLarge *http.MaxBytesError
			switch {
			case errors.As(err, &p):
				status, detail = p.status, p.message
			case errors.As(err, &tooLarge):
				status, detail = 413, "Request body is too large"
			}
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]any{"status": status, "detail": detail})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	}
}

func readJSON(r *http.Request, dst any) error {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "application/json" {
		return &problem{415, "Expected application/json"}
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if json.Unmarshal(body, dst) != nil {
		return bad("Invalid JSON body")
	}
	return nil
}

func (c *catalog) admin() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/openapi/publication", endpoint(func(*http.Request) (any, error) { return c.live.Load().publication, nil }))
	mux.HandleFunc("POST /admin/openapi/import", endpoint(func(r *http.Request) (any, error) {
		kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		switch kind {
		case "application/yaml", "application/json", "text/yaml", "application/octet-stream":
		default:
			return nil, &problem{415, "Expected an OpenAPI YAML or JSON document"}
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		op, err := selectOperation(data, r.URL.Query().Get("operationId"))
		if err != nil {
			return nil, err
		}
		return c.stage(op)
	}))
	mux.HandleFunc("POST /admin/openapi/drafts/{id}/try", endpoint(func(r *http.Request) (any, error) {
		var args json.RawMessage
		if err := readJSON(r, &args); err != nil {
			return nil, err
		}
		return c.trial(r.Context(), r.PathValue("id"), args)
	}))
	mux.HandleFunc("POST /admin/openapi/drafts/{id}/publish", endpoint(func(r *http.Request) (any, error) {
		var grants struct {
			Subjects []string `json:"subjects"`
		}
		if err := readJSON(r, &grants); err != nil {
			return nil, err
		}
		return c.publish(r.PathValue("id"), grants.Subjects)
	}))
	mux.HandleFunc("DELETE /admin/openapi/tools/{name}", endpoint(func(r *http.Request) (any, error) { return c.revoke(r.PathValue("name")) }))
	return mux
}
