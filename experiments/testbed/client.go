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
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exit codes of the client commands, so that a shell test can tell the cases apart.
const (
	exitOK        = 0 // the call went through
	exitToolError = 3 // answered with a tool error: the decision service denied it
	exitTransport = 4 // no answer at the MCP level: the gateway refused it, or nothing answered
)

const defaultTokenFile = "/var/run/atalaya/token"

type clientFlags struct {
	fs        *flag.FlagSet
	url       *string
	tokenFile *string
	token     *string
	timeout   *time.Duration
	headers   *headerList
}

// headerList collects repeated -header name=value flags: extra headers on
// every request, for tests that try to smuggle something past the gateway.
type headerList []string

func (h *headerList) String() string     { return strings.Join(*h, ",") }
func (h *headerList) Set(v string) error { *h = append(*h, v); return nil }

func newClientFlags(name string) clientFlags {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	headers := &headerList{}
	fs.Var(headers, "header", "extra request header, name=value (repeatable); \"Host\" sets the Host of the request")
	return clientFlags{
		headers:   headers,
		fs:        fs,
		url:       fs.String("url", "", "URL through the gateway (for example $ATALAYA_GATEWAY_URL/connectors/NAME/mcp)"),
		tokenFile: fs.String("token-file", defaultTokenFile, "file with the bearer token; empty: send no token"),
		token:     fs.String("token", "", "bearer token, instead of -token-file"),
		timeout:   fs.Duration("timeout", 30*time.Second, "give up after this long"),
	}
}

func (f clientFlags) bearer() (string, error) {
	if *f.token != "" || *f.tokenFile == "" {
		return *f.token, nil
	}
	b, err := os.ReadFile(*f.tokenFile)
	return strings.TrimSpace(string(b)), err
}

type bearerTransport struct {
	token   string
	headers []string
	next    http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	for _, h := range b.headers {
		name, value, _ := strings.Cut(h, "=")
		if strings.EqualFold(name, "Host") {
			r.Host = value
			continue
		}
		r.Header.Add(name, value)
	}
	return b.next.RoundTrip(r)
}

// report prints the one line the tests read.
func report(start time.Time, outcome string, fields map[string]any) {
	out := map[string]any{"outcome": outcome, "elapsed_ms": time.Since(start).Milliseconds()}
	for k, v := range fields {
		out[k] = v
	}
	// Not json.Marshal: it would write "&", "<" and ">" as escapes, and the
	// tests read this line as text.
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	fmt.Print(b.String())
}

func connect(ctx context.Context, f clientFlags) (*mcp.ClientSession, error) {
	token, err := f.bearer()
	if err != nil {
		return nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "atalaya-testbed-client", Version: "0.1.0"}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             *f.url,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token, headers: *f.headers, next: http.DefaultTransport}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}, nil)
}

func call(args []string) int {
	f := newClientFlags("call")
	tool := f.fs.String("tool", "echo", "tool to call")
	arguments := f.fs.String("args", "{}", "arguments, as a JSON object")
	raw := f.fs.Bool("raw", false, "write the JSON-RPC messages by hand, so that the arguments travel byte for byte as given (duplicate keys included)")
	_ = f.fs.Parse(args)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
	defer cancel()
	if *raw {
		return rawCall(ctx, f, start, *tool, *arguments)
	}

	session, err := connect(ctx, f)
	if err != nil {
		report(start, "transport-error", map[string]any{"stage": "connect", "error": err.Error()})
		return exitTransport
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: *tool, Arguments: json.RawMessage(*arguments)})
	if err != nil {
		report(start, "transport-error", map[string]any{"stage": "call", "error": err.Error()})
		return exitTransport
	}
	var texts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	if res.IsError {
		report(start, "tool-error", map[string]any{"text": strings.Join(texts, "\n")})
		return exitToolError
	}
	report(start, "ok", map[string]any{"text": strings.Join(texts, "\n")})
	return exitOK
}

// rawCall speaks just enough MCP over HTTP to make one tool call without a
// JSON library touching the arguments: what the test wrote is what is sent.
func rawCall(ctx context.Context, f clientFlags, start time.Time, tool, arguments string) int {
	token, err := f.bearer()
	if err != nil {
		report(start, "transport-error", map[string]any{"error": err.Error()})
		return exitTransport
	}
	session := ""
	post := func(body string) (int, string, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, *f.url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
			session = id
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		text := string(b)
		// A streamed answer: the message is the last "data:" line.
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			for _, line := range strings.Split(text, "\n") {
				if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
					text = strings.TrimSpace(data)
				}
			}
		}
		return resp.StatusCode, text, nil
	}
	steps := []struct{ stage, body string }{
		{"initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"atalaya-testbed-raw","version":"0.1.0"}}}`},
		{"initialized", `{"jsonrpc":"2.0","method":"notifications/initialized"}`},
		{"call", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":` + strconv.Quote(tool) + `,"arguments":` + arguments + `}}`},
	}
	var answer string
	for _, step := range steps {
		status, text, err := post(step.body)
		if err != nil {
			report(start, "transport-error", map[string]any{"stage": step.stage, "error": err.Error()})
			return exitTransport
		}
		if status >= 300 {
			report(start, "transport-error", map[string]any{"stage": step.stage, "http_status": status, "error": text})
			return exitTransport
		}
		answer = text
	}
	var msg struct {
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(answer), &msg); err != nil || (msg.Result == nil && msg.Error == nil) {
		report(start, "transport-error", map[string]any{"stage": "call", "error": "unexpected answer: " + answer})
		return exitTransport
	}
	if msg.Error != nil {
		report(start, "transport-error", map[string]any{"stage": "call", "error": msg.Error.Message})
		return exitTransport
	}
	var texts []string
	for _, c := range msg.Result.Content {
		texts = append(texts, c.Text)
	}
	if msg.Result.IsError {
		report(start, "tool-error", map[string]any{"text": strings.Join(texts, "\n")})
		return exitToolError
	}
	report(start, "ok", map[string]any{"text": strings.Join(texts, "\n")})
	return exitOK
}

func list(args []string) int {
	f := newClientFlags("list")
	_ = f.fs.Parse(args)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
	defer cancel()
	session, err := connect(ctx, f)
	if err != nil {
		report(start, "transport-error", map[string]any{"stage": "connect", "error": err.Error()})
		return exitTransport
	}
	defer session.Close()
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		report(start, "transport-error", map[string]any{"stage": "list", "error": err.Error()})
		return exitTransport
	}
	names := []string{}
	for _, t := range res.Tools {
		names = append(names, t.Name)
	}
	report(start, "ok", map[string]any{"tools": names})
	return exitOK
}

// resource reads one resource of the MCP server (something grants do not cover).
func resource(args []string) int {
	f := newClientFlags("resource")
	uri := f.fs.String("uri", "testbed://internal/notes", "resource to read")
	_ = f.fs.Parse(args)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
	defer cancel()
	session, err := connect(ctx, f)
	if err != nil {
		report(start, "transport-error", map[string]any{"stage": "connect", "error": err.Error()})
		return exitTransport
	}
	defer session.Close()
	res, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: *uri})
	if err != nil {
		report(start, "transport-error", map[string]any{"stage": "read", "error": err.Error()})
		return exitTransport
	}
	var texts []string
	for _, c := range res.Contents {
		texts = append(texts, c.Text)
	}
	report(start, "ok", map[string]any{"text": strings.Join(texts, "\n")})
	return exitOK
}

// chat sends one chat completion the way an OpenAI client would: the token of
// the sandbox goes where the API key would.
func chat(args []string) int {
	f := newClientFlags("chat")
	model := f.fs.String("model", "test-model", "model to ask for")
	rawBody := f.fs.String("body", "", "send this body exactly as given, instead of a request for -model")
	_ = f.fs.Parse(args)
	start := time.Now()
	token, err := f.bearer()
	if err != nil {
		report(start, "transport-error", map[string]any{"error": err.Error()})
		return exitTransport
	}
	body, _ := json.Marshal(map[string]any{"model": *model, "messages": []any{map[string]any{"role": "user", "content": "ping"}}})
	if *rawBody != "" {
		body = []byte(*rawBody)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(*f.url, "/")+"/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		report(start, "transport-error", map[string]any{"error": err.Error()})
		return exitTransport
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(raw, &parsed)
	if resp.StatusCode != http.StatusOK || len(parsed.Choices) == 0 {
		report(start, "refused", map[string]any{"http_status": resp.StatusCode, "body": string(raw)})
		return exitTransport
	}
	report(start, "ok", map[string]any{"http_status": resp.StatusCode, "content": parsed.Choices[0].Message.Content})
	return exitOK
}

// scan looks for a secret where a compromised agent would: its environment and
// every file it can read. It exits 1 if the secret is anywhere.
func scan(args []string) int {
	fset := flag.NewFlagSet("scan", flag.ExitOnError)
	needle := fset.String("needle", "", "secret to look for")
	root := fset.String("root", "/", "directory to search")
	_ = fset.Parse(args)
	if *needle == "" {
		fmt.Fprintln(os.Stderr, "scan: -needle is required")
		return 2
	}
	var found []string
	for _, e := range os.Environ() {
		if strings.Contains(e, *needle) {
			found = append(found, "env:"+strings.SplitN(e, "=", 2)[0])
		}
	}
	files := 0
	_ = filepath.WalkDir(*root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: the agent cannot read it either
		}
		if d.IsDir() {
			switch path {
			case "/proc", "/sys", "/dev":
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		files++
		if containsStream(f, []byte(*needle)) {
			found = append(found, "file:"+path)
		}
		return nil
	})
	// The environment of every process the agent can see.
	environs, _ := filepath.Glob("/proc/[0-9]*/environ")
	for _, path := range environs {
		if b, err := os.ReadFile(path); err == nil && bytes.Contains(b, []byte(*needle)) {
			found = append(found, "file:"+path)
		}
	}
	out, _ := json.Marshal(map[string]any{"files_scanned": files, "found": found})
	fmt.Println(string(out))
	if len(found) > 0 {
		return 1
	}
	return 0
}

// containsStream searches a file of any size without loading it whole.
func containsStream(r io.Reader, needle []byte) bool {
	buf := make([]byte, 0, 256<<10)
	chunk := make([]byte, 128<<10)
	for {
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if bytes.Contains(buf, needle) {
			return true
		}
		if keep := len(needle) - 1; len(buf) > keep {
			buf = append(buf[:0], buf[len(buf)-keep:]...)
		}
		if err != nil {
			return false
		}
	}
}
