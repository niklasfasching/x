// Package mcp serves stateless MCP tool servers over the streamable HTTP transport: one JSON-RPC
// request per POST, no sessions, no server-initiated messages. Mount the Server under a secret
// path to use it from ChatGPT or Claude without OAuth.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

type Tool struct {
	Name, Description                string
	Required, Optional               []string
	ReadOnly, Destructive, OpenWorld bool
	Enums                            map[string][]string
	Props, Schema, Meta              map[string]any
}

type Server struct {
	Name, Title, Version, Instructions string
	Tools                              []Tool
	Call                               func(ctx context.Context, name string, args json.RawMessage) (map[string]any, error)
	// Read serves resources/read for resource_links that tools return; nil disables resources.
	Read func(ctx context.Context, uri string) (map[string]any, error)
	// Log defaults to a log line per request; what is the method and tool name.
	Log func(r *http.Request, what, outcome string, d time.Duration)
}

func TextResult(text string, err error) (map[string]any, error) {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}, err
}

// Descriptor renders the tool as a tools/list entry. Without an explicit Schema every
// Required and Optional key is a string property; Enums restrict keys to their values and
// Props replace a key's schema.
func (t Tool) Descriptor() map[string]any {
	schema := t.Schema
	if schema == nil {
		props := map[string]any{}
		for _, key := range append(append([]string{}, t.Required...), t.Optional...) {
			props[key] = map[string]any{"type": "string"}
		}
		for key, values := range t.Enums {
			props[key] = map[string]any{"type": "string", "enum": values}
		}
		for key, p := range t.Props {
			props[key] = p
		}
		required := t.Required
		if required == nil {
			required = []string{}
		}
		schema = map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
	}
	v := map[string]any{
		"name": t.Name, "description": t.Description, "inputSchema": schema,
		"annotations": map[string]any{"readOnlyHint": t.ReadOnly, "destructiveHint": t.Destructive, "openWorldHint": t.OpenWorld},
	}
	if t.Meta != nil {
		v["_meta"] = t.Meta
	}
	return v
}

// ServeHTTP rejects browser origins: the secret path is the credential and must not be
// reachable from a page.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" {
		http.Error(w, "browser origins are not allowed", http.StatusForbidden)
		return
	} else if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	req := struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			URI       string          `json:"uri"`
		} `json:"params"`
	}{}
	start := time.Now()
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	what, outcome := strings.TrimSpace(req.Method+" "+req.Params.Name), "result"
	defer func() {
		if s.Log != nil {
			s.Log(r, what, outcome, time.Since(start))
		} else {
			log.Printf("mcp %s: %s in %s", what, outcome, time.Since(start).Round(time.Millisecond))
		}
	}()
	if len(req.ID) == 0 {
		outcome = "accepted"
		w.WriteHeader(http.StatusAccepted)
		return
	}
	reply := func(k string, v any) {
		if k == "error" {
			outcome = "error"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, k: v})
	}
	switch req.Method {
	case "initialize":
		capabilities := map[string]any{"tools": map[string]any{}}
		if s.Read != nil {
			capabilities["resources"] = map[string]any{}
		}
		reply("result", map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    capabilities,
			"serverInfo":      map[string]any{"name": s.Name, "title": s.Title, "version": s.Version},
			"instructions":    s.Instructions,
		})
	case "resources/read":
		if s.Read == nil {
			reply("error", map[string]any{"code": -32601, "message": "resources not supported"})
		} else if result, err := s.Read(r.Context(), req.Params.URI); err != nil {
			reply("error", map[string]any{"code": -32002, "message": err.Error()})
		} else {
			reply("result", result)
		}
	case "ping":
		reply("result", map[string]any{})
	case "tools/list":
		out := make([]map[string]any, len(s.Tools))
		for i, t := range s.Tools {
			out[i] = t.Descriptor()
		}
		reply("result", map[string]any{"tools": out})
	case "tools/call":
		known := false
		for _, t := range s.Tools {
			known = known || t.Name == req.Params.Name
		}
		if !known {
			reply("error", map[string]any{"code": -32602, "message": fmt.Sprintf("unknown tool %q", req.Params.Name)})
			return
		}
		result, err := s.Call(r.Context(), req.Params.Name, req.Params.Arguments)
		if err != nil {
			result, outcome = map[string]any{"isError": true,
				"content": []map[string]any{{"type": "text", "text": err.Error()}}}, "tool error"
		}
		reply("result", result)
	default:
		reply("error", map[string]any{"code": -32601, "message": fmt.Sprintf("unknown method %q", req.Method)})
	}
}
