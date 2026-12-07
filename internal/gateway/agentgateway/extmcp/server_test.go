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

package extmcp

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/pabpereza/atalaya/internal/decision"
	"github.com/pabpereza/atalaya/internal/identity"
)

func claims(t *testing.T) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(map[string]any{
		MetadataConnector: "ops", MetadataNamespace: "team", MetadataPod: "sbx-1", MetadataPodUID: "uid-1", MetadataServiceAccount: "agent",
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCheckRequest(t *testing.T) {
	var got decision.Call
	verdict := decision.Verdict{Allow: true, Internal: true, PolicyID: "grant/rule", Caller: identity.Caller{Namespace: "team", Pod: "sbx-1", Agent: "agent", Session: "s1"}}
	s := &Server{Decide: func(_ context.Context, c decision.Call) decision.Verdict {
		got = c
		return verdict
	}}
	res, err := s.CheckRequest(context.Background(), &McpRequest{Method: "tools/call", McpRequest: []byte(`{"name":"x"}`), MetadataContext: claims(t)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Connector != "ops" || got.Method != "tools/call" || string(got.Params) != `{"name":"x"}` || got.Token != (identity.PodRef{Namespace: "team", Name: "sbx-1", UID: "uid-1", ServiceAccount: "agent"}) {
		t.Errorf("call handed to the decision service: %+v", got)
	}
	if res.GetPass() == nil {
		t.Fatalf("allowed call: %v", res)
	}
	// Who the call is from travels to the server behind the gateway, and
	// overwrites whatever the agent sent under those names.
	set := map[string]string{}
	for _, h := range res.GetHeaderMutation().GetSet() {
		set[h.GetKey()] = string(h.GetValue())
	}
	want := map[string]string{
		identity.HeaderNamespace: "team", identity.HeaderPod: "sbx-1", identity.HeaderAgent: "agent",
		identity.HeaderSession: "s1", identity.HeaderPolicy: "grant/rule",
	}
	for k, v := range want {
		if set[k] != v {
			t.Errorf("header %s = %q, want %q", k, set[k], v)
		}
	}

	// A remote MCP server is not told who the caller is, and what the agent
	// sent under those names is taken out.
	verdict.Internal = false
	res, _ = s.CheckRequest(context.Background(), &McpRequest{Method: "tools/call", MetadataContext: claims(t)})
	if m := res.GetHeaderMutation(); res.GetPass() == nil || len(m.GetSet()) != 0 || len(m.GetRemove()) != 5 {
		t.Errorf("call to a remote server: %v", res)
	}

	verdict = decision.Verdict{Reason: "tool-not-allowed", Message: "no"}
	res, _ = s.CheckRequest(context.Background(), &McpRequest{Method: "tools/call", MetadataContext: claims(t)})
	if e := res.GetError(); e == nil || e.GetCode() != AuthorizationError_PERMISSION_DENIED || e.GetReason() != "denied by Atalaya (tool-not-allowed): no" {
		t.Errorf("refused call: %v", res)
	}
	if res.GetHeaderMutation() != nil {
		t.Error("a refused call carries headers")
	}
}

func TestCheckResponse(t *testing.T) {
	decided := 0
	s := &Server{
		Decide: func(context.Context, decision.Call) decision.Verdict {
			decided++
			return decision.Verdict{Reason: "method-not-allowed", Message: "no"}
		},
		FilterTools: func(_ context.Context, c decision.Call, result []byte) ([]byte, error) {
			if c.Connector != "ops" || c.Token.Name != "sbx-1" {
				t.Errorf("filter called for %+v", c)
			}
			return []byte(`{"tools":[]}`), nil
		},
	}
	// The tool list was decided on the way in: on the way back it is only filtered.
	res, err := s.CheckResponse(context.Background(), &McpResponse{Method: MethodToolsList, McpResponse: []byte(`{"tools":[{"name":"x"}]}`), MetadataContext: claims(t)})
	if err != nil || string(res.GetMutated()) != `{"tools":[]}` || decided != 0 {
		t.Errorf("tool list: %v, %v (decided %d times)", res, err, decided)
	}
	// A list that cannot be filtered is withheld.
	s.FilterTools = func(context.Context, decision.Call, []byte) ([]byte, error) {
		return nil, errors.New("policy not loaded")
	}
	res, _ = s.CheckResponse(context.Background(), &McpResponse{Method: MethodToolsList, MetadataContext: claims(t)})
	if res.GetError() == nil {
		t.Errorf("a list that could not be filtered was passed on: %v", res)
	}
	// Methods the gateway can only consult on the way back are decided here.
	res, _ = s.CheckResponse(context.Background(), &McpResponse{Method: "resources/subscribe", MetadataContext: claims(t)})
	if res.GetError() == nil || decided != 1 {
		t.Errorf("resources/subscribe: %v (decided %d times)", res, decided)
	}
}
