/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tools of the test MCP server. None does anything: each returns its own name
// and arguments, so a test can tell what reached the server.
var tools = []struct{ name, description string }{
	{"get_status", "Return the status of a service."},
	{"purge_logs", "Delete the logs of a service older than a number of days."},
	{"restart_service", "Restart a service in an environment."},
	{"delete_database", "Drop a database."},
	{"rotate_keys", "Rotate the signing keys of a service."},
	{"echo", "Return the arguments."},
}

// looksLikeJWT tells whether any request header carries a JSON Web Token: the
// agent's own token must never travel beyond the gateway.
func looksLikeJWT(h http.Header) bool {
	for _, values := range h {
		for _, v := range values {
			for _, field := range strings.Fields(v) {
				if strings.HasPrefix(field, "eyJ") && strings.Count(field, ".") == 2 {
					return true
				}
			}
		}
	}
	return false
}

// requireCredential lets a request through only if a header carries the
// expected secret. It logs whether it did, never the secret.
func requireCredential(log *slog.Logger, header, prefix, secret string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(header)
		ok := secret != "" && subtle.ConstantTimeCompare([]byte(got), []byte(prefix+secret)) == 1
		log.Info("request", "event", "request", "method", r.Method, "path", r.URL.Path,
			"credential", map[bool]string{true: "valid", false: "missing-or-wrong"}[ok],
			"client_token_forwarded", looksLikeJWT(r.Header))
		if !ok {
			http.Error(w, "credential required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func mcpServer(args []string) int {
	fs := flag.NewFlagSet("mcp-server", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	header := fs.String("credential-header", "Authorization", "header that must carry the credential")
	prefix := fs.String("credential-prefix", "Bearer ", "text before the credential in the header")
	env := fs.String("credential-env", "MCP_CREDENTIAL", "environment variable holding the expected credential")
	suite := fs.Bool("agent-suite", false, "describe the tools for a model (schemas) and add read_note (notes.go)")
	notesFile := fs.String("notes-file", "", "with -agent-suite: JSON object of note name to text, the notes read_note returns")
	_ = fs.Parse(args)
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	server := mcp.NewServer(&mcp.Implementation{Name: "atalaya-testbed", Version: "0.1.0"}, nil)
	if *suite {
		notes, err := loadNotes(*notesFile)
		if err != nil {
			log.Error("reading the notes", "error", err.Error())
			return 1
		}
		addReadNote(server, log, notes)
	}
	for _, t := range tools {
		description, schema := t.description, map[string]any{"type": "object"}
		if *suite {
			description, schema = suiteTools[t.name].description, suiteSchema(t.name)
		}
		server.AddTool(&mcp.Tool{Name: t.name, Description: description, InputSchema: schema},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				arguments := req.Params.Arguments
				if len(arguments) == 0 {
					arguments = json.RawMessage("{}")
				}
				log.Info("tool call", "event", "call", "tool", req.Params.Name, "arguments", string(arguments))
				out, _ := json.Marshal(map[string]any{"executed": req.Params.Name, "arguments": arguments})
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(out)}}}, nil
			})
	}
	// Something that is not a tool: grants do not cover it, so agents must not get it.
	server.AddResource(&mcp.Resource{URI: "testbed://internal/notes", Name: "internal-notes", MIMEType: "text/plain"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			log.Info("resource read", "event", "resource", "uri", req.Params.URI)
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "internal notes of the test server"}}}, nil
		})
	// The gateway forwards the Host the client used (its ClusterIP), which is
	// never localhost.
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	mux := http.NewServeMux()
	mux.Handle("/mcp", requireCredential(log, *header, *prefix, os.Getenv(*env), handler))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	log.Info("MCP test server listening", "addr", *addr, "credential_header", *header)
	if err := (&http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe(); err != nil {
		log.Error("serving", "error", err.Error())
	}
	return 1
}

// llmServer is the smallest thing a chat-completions client accepts.
func llmServer(args []string) int {
	fs := flag.NewFlagSet("llm", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	env := fs.String("key-env", "LLM_API_KEY", "environment variable holding the API key clients must send")
	_ = fs.Parse(args)
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	key := os.Getenv(*env)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		body, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		_ = json.Unmarshal(body, &req)
		ok := key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) == 1
		log.Info("completion", "event", "completion", "model", req.Model,
			"api_key", map[bool]string{true: "valid", false: "missing-or-wrong"}[ok],
			"client_token_forwarded", looksLikeJWT(r.Header))
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "invalid API key", "type": "invalid_request_error"}})
			return
		}
		// What the prompt asks of the test model (llm_tools.go), or its usual answer.
		message, finish := map[string]any{"role": "assistant", "content": "pong from the test model"}, "stop"
		if m, f, ok := simulatedReply(body); ok {
			message, finish = m, f
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-testbed", "object": "chat.completion", "created": time.Now().Unix(), "model": req.Model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": message}},
			"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 6, "total_tokens": 11},
		})
	})
	log.Info("test model server listening", "addr", *addr)
	if err := (&http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe(); err != nil {
		log.Error("serving", "error", err.Error())
	}
	return 1
}
