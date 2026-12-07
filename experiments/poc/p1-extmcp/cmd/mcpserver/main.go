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

// Command mcpserver is a tiny MCP server over streamable HTTP used as the
// upstream in proof of concept P1. Its tools do nothing real: they only echo
// their arguments so the test can tell whether a call reached the upstream.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type purgeLogsArgs struct {
	Service string `json:"service" jsonschema:"service whose logs are purged"`
	Days    int    `json:"days" jsonschema:"keep logs newer than this many days"`
}

type restartArgs struct {
	Service string `json:"service" jsonschema:"service to restart"`
}

type statusArgs struct {
	Service string `json:"service" jsonschema:"service to inspect"`
}

func text(format string, a ...any) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, a...)}}}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:3005", "listen address")
	anyHost := flag.Bool("allow-any-host", false, "accept any Host header (the gateway forwards the client's Host, e.g. host.docker.internal)")
	flag.Parse()

	server := mcp.NewServer(&mcp.Implementation{Name: "p1-upstream", Version: "0.1.0"}, nil)

	mcp.AddTool(server, &mcp.Tool{Name: "get_status", Description: "Return the status of a service."},
		func(ctx context.Context, req *mcp.CallToolRequest, in statusArgs) (*mcp.CallToolResult, any, error) {
			log.Printf("upstream: get_status service=%s", in.Service)
			return text("%s is running", in.Service), nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "purge_logs", Description: "Delete logs older than the given number of days."},
		func(ctx context.Context, req *mcp.CallToolRequest, in purgeLogsArgs) (*mcp.CallToolResult, any, error) {
			log.Printf("upstream: purge_logs service=%s days=%d", in.Service, in.Days)
			return text("purged logs of %s older than %d days", in.Service, in.Days), nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "restart_service", Description: "Restart a service."},
		func(ctx context.Context, req *mcp.CallToolRequest, in restartArgs) (*mcp.CallToolResult, any, error) {
			log.Printf("upstream: restart_service service=%s", in.Service)
			return text("restarted %s", in.Service), nil, nil
		})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: *anyHost})
	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)
	log.Printf("upstream MCP server listening on http://%s/mcp", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}
