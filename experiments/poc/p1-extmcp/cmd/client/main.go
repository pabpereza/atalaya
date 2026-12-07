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

// Command client calls one MCP tool through agentgateway and reports what came
// back and how long it took. It stands in for the agent in proof of concept P1.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func main() {
	endpoint := flag.String("url", "http://127.0.0.1:3000/mcp", "MCP endpoint (the gateway)")
	tool := flag.String("tool", "get_status", "tool to call")
	args := flag.String("args", `{"service":"nginx"}`, "tool arguments as JSON")
	token := flag.String("token", "poc-session-token", "bearer token sent to the gateway")
	timeout := flag.Duration("timeout", 20*time.Minute, "client-side deadline for the whole call")
	flag.Parse()

	var a map[string]any
	if err := json.Unmarshal([]byte(*args), &a); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	httpClient := &http.Client{Transport: bearer{token: *token, next: http.DefaultTransport}}
	client := mcp.NewClient(&mcp.Implementation{Name: "p1-client", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: *endpoint, HTTPClient: httpClient}, nil)
	if err != nil {
		log.Fatalf("connect: %v", err)
	}
	defer session.Close()

	start := time.Now()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: *tool, Arguments: a})
	elapsed := time.Since(start).Round(time.Millisecond)
	if err != nil {
		fmt.Printf("RESULT tool=%s elapsed=%s error=%v\n", *tool, elapsed, err)
		return
	}
	var texts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	fmt.Printf("RESULT tool=%s elapsed=%s isError=%v content=%q\n", *tool, elapsed, res.IsError, texts)
}
