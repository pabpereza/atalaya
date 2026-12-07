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

// Command pdp is a minimal policy decision point for proof of concept P1.
//
// It implements agentgateway's ExtMcp gRPC service (cleartext HTTP/2),
// evaluates every tools/call with an embedded OPA policy that can read the
// tool arguments, and can hold a call until it is approved. Approvals are
// simulated with a small HTTP endpoint; in the platform they become
// ToolApproval objects.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/open-policy-agent/opa/v1/rego"
	"google.golang.org/grpc"

	api "github.com/pabpereza/atalaya/experiments/poc/p1-extmcp/extmcp"
)

type callParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type pending struct {
	tool string
	args map[string]any
	done chan bool // true = approved, false = rejected
}

type server struct {
	api.UnimplementedExtMcpServer
	query       rego.PreparedEvalQuery
	autoApprove time.Duration
	maxWait     time.Duration

	mu      sync.Mutex
	pending map[string]*pending
	nextID  atomic.Int64
}

func (s *server) CheckRequest(ctx context.Context, req *api.McpRequest) (*api.McpRequestResult, error) {
	start := time.Now()
	var p callParams
	if len(req.McpRequest) > 0 {
		if err := json.Unmarshal(req.McpRequest, &p); err != nil {
			return deny(api.AuthorizationError_INVALID, "unparseable params"), nil
		}
	}
	headers := map[string]string{}
	for _, h := range req.Headers {
		headers[h.Key] = string(h.Value)
	}
	log.Printf("pdp: method=%s services=%v tool=%s args=%v headers=%v metadata=%v",
		req.Method, req.ServiceNames, p.Name, p.Arguments, redact(headers), req.MetadataContext.AsMap())

	if req.Method != "tools/call" {
		return pass(), nil
	}

	input := map[string]any{"tool": p.Name, "arguments": p.Arguments, "services": req.ServiceNames}
	rs, err := s.query.Eval(ctx, rego.EvalInput(input))
	if err != nil || len(rs) == 0 || len(rs[0].Expressions) == 0 {
		log.Printf("pdp: policy error: %v", err)
		return deny(api.AuthorizationError_UNKNOWN, "policy error"), nil
	}
	d, _ := rs[0].Expressions[0].Value.(map[string]any)
	action, rule := fmt.Sprint(d["action"]), fmt.Sprint(d["rule"])
	log.Printf("pdp: decision tool=%s action=%s rule=%s eval=%s", p.Name, action, rule, time.Since(start))

	switch action {
	case "allow":
		return pass(), nil
	case "approve":
		return s.waitForApproval(ctx, p, rule, start)
	default:
		return deny(api.AuthorizationError_PERMISSION_DENIED, "denied by rule "+rule), nil
	}
}

func (s *server) waitForApproval(ctx context.Context, p callParams, rule string, start time.Time) (*api.McpRequestResult, error) {
	id := fmt.Sprint(s.nextID.Add(1))
	pd := &pending{tool: p.Name, args: p.Arguments, done: make(chan bool, 1)}
	s.mu.Lock()
	s.pending[id] = pd
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.pending, id); s.mu.Unlock() }()
	log.Printf("pdp: approval %s pending for %s %v (rule %s); approve with: curl -XPOST localhost:9002/approve/%s", id, p.Name, p.Arguments, rule, id)

	if s.autoApprove > 0 {
		go func() { time.Sleep(s.autoApprove); pd.done <- true }()
	}
	select {
	case ok := <-pd.done:
		log.Printf("pdp: approval %s resolved approved=%v after %s", id, ok, time.Since(start).Round(time.Millisecond))
		if ok {
			return pass(), nil
		}
		return deny(api.AuthorizationError_PERMISSION_DENIED, "rejected by a person"), nil
	case <-time.After(s.maxWait):
		log.Printf("pdp: approval %s expired after %s", id, time.Since(start).Round(time.Millisecond))
		return deny(api.AuthorizationError_PERMISSION_DENIED, "approval expired"), nil
	case <-ctx.Done():
		// The gateway gave up on us: this is the signal that tells us the hold limit.
		log.Printf("pdp: approval %s ABANDONED by the gateway after %s: %v", id, time.Since(start).Round(time.Millisecond), ctx.Err())
		return nil, ctx.Err()
	}
}

func (s *server) approvals(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	pd, ok := s.pending[id]
	s.mu.Unlock()
	if !ok {
		http.Error(w, "no such pending approval", http.StatusNotFound)
		return
	}
	pd.done <- r.URL.Path[1:len("approve")+1] == "approve"
	fmt.Fprintf(w, "resolved %s\n", id)
}

func pass() *api.McpRequestResult {
	return &api.McpRequestResult{Result: &api.McpRequestResult_Pass{Pass: &api.Pass{}}}
}

func deny(code api.AuthorizationError_Code, reason string) *api.McpRequestResult {
	return &api.McpRequestResult{Result: &api.McpRequestResult_Error{Error: &api.AuthorizationError{Code: code, Reason: reason}}}
}

// redact hides credentials so the log never shows a token.
func redact(h map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		if k == "authorization" && len(v) > 12 {
			v = v[:12] + "…"
		}
		out[k] = v
	}
	return out
}

func main() {
	grpcAddr := flag.String("grpc", "127.0.0.1:9001", "ExtMcp gRPC (h2c) listen address")
	httpAddr := flag.String("http", "127.0.0.1:9002", "approval endpoint listen address")
	policy := flag.String("policy", "policy/policy.rego", "Rego policy file")
	autoApprove := flag.Duration("auto-approve-after", 0, "approve pending calls automatically after this delay (0 = manual)")
	maxWait := flag.Duration("max-wait", 15*time.Minute, "reject pending calls after this delay")
	flag.Parse()

	src, err := os.ReadFile(*policy)
	if err != nil {
		log.Fatal(err)
	}
	q, err := rego.New(rego.Query("data.atalaya.tools.decision"), rego.Module(*policy, string(src))).PrepareForEval(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	s := &server{query: q, autoApprove: *autoApprove, maxWait: *maxWait, pending: map[string]*pending{}}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /approve/{id}", s.approvals)
	mux.HandleFunc("POST /reject/{id}", s.approvals)
	go func() { log.Fatal(http.ListenAndServe(*httpAddr, mux)) }()

	lis, err := net.Listen("tcp", *grpcAddr)
	if err != nil {
		log.Fatal(err)
	}
	g := grpc.NewServer()
	api.RegisterExtMcpServer(g, s)
	log.Printf("pdp: ExtMcp on %s, approvals on http://%s (auto-approve-after=%s)", *grpcAddr, *httpAddr, *autoApprove)
	log.Fatal(g.Serve(lis))
}
