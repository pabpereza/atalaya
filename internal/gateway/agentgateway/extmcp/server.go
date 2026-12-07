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

// Package extmcp speaks agentgateway's ExtMcp protocol (its "remote
// guardrail" for MCP): the gateway sends every MCP call to a gRPC service
// with the method, the parameters and metadata computed from the request,
// and obeys its answer. This adapter turns those messages into calls to the
// decision service, which knows nothing about the gateway.
//
// ext_mcp.proto is copied from agentgateway v1.7.0 and the *.pb.go files are
// generated from it.
package extmcp

import (
	"context"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/pabpereza/atalaya/internal/decision"
	"github.com/pabpereza/atalaya/internal/identity"
)

// Keys of the metadata the gateway is configured to send with each call: the
// connector the route belongs to, and the claims of the caller's verified
// token. The operator writes the CEL expressions that fill them.
const (
	MetadataConnector      = "connector"
	MetadataNamespace      = "namespace"
	MetadataPod            = "pod"
	MetadataPodUID         = "podUID"
	MetadataServiceAccount = "serviceAccount"
)

// Server implements the ExtMcp service.
type Server struct {
	UnimplementedExtMcpServer
	// Decide answers one call.
	Decide func(ctx context.Context, call decision.Call) decision.Verdict
	// FilterTools rewrites the result of "tools/list" on its way back to the
	// agent. Without it the list passes as the server sent it.
	FilterTools func(ctx context.Context, call decision.Call, result []byte) ([]byte, error)
}

// MethodToolsList is consulted both ways: on the way in like any other
// method, and on the way back to take out what the agent may not call.
const MethodToolsList = "tools/list"

// call turns a message of the gateway into a call for the decision service.
func call(method string, params []byte, claims *structpb.Struct) decision.Call {
	metadata := map[string]any{}
	if claims != nil {
		metadata = claims.AsMap()
	}
	text := func(key string) string {
		v, _ := metadata[key].(string)
		return v
	}
	return decision.Call{
		Connector: text(MetadataConnector),
		Method:    method,
		Params:    params,
		Token: identity.PodRef{
			Namespace:      text(MetadataNamespace),
			Name:           text(MetadataPod),
			UID:            text(MetadataPodUID),
			ServiceAccount: text(MetadataServiceAccount),
		},
	}
}

func denied(reason, message string) *AuthorizationError {
	// The reason reaches the agent as the text of a tool error, so that it
	// can tell why and stop retrying.
	return &AuthorizationError{
		Code:   AuthorizationError_PERMISSION_DENIED,
		Reason: "denied by Atalaya (" + reason + "): " + message,
	}
}

// identityHeaders tells the platform's own connectors who the call is from.
// The headers are set on every call that passes to them, with whatever is
// known, so that nothing the agent sent under these names survives. A remote
// MCP server is told nothing: there the headers are removed.
func identityHeaders(v decision.Verdict) *HeaderMutation {
	if !v.Internal {
		return &HeaderMutation{Remove: []string{
			identity.HeaderNamespace, identity.HeaderPod, identity.HeaderAgent, identity.HeaderSession, identity.HeaderPolicy,
		}}
	}
	set := func(key, value string) *McpHeader { return &McpHeader{Key: key, Value: []byte(value)} }
	return &HeaderMutation{Set: []*McpHeader{
		set(identity.HeaderNamespace, v.Caller.Namespace),
		set(identity.HeaderPod, v.Caller.Pod),
		set(identity.HeaderAgent, v.Caller.Agent),
		set(identity.HeaderSession, v.Caller.Session),
		set(identity.HeaderPolicy, v.PolicyID),
	}}
}

// CheckRequest is called by the gateway before it forwards a call.
func (s *Server) CheckRequest(ctx context.Context, req *McpRequest) (*McpRequestResult, error) {
	verdict := s.Decide(ctx, call(req.GetMethod(), req.GetMcpRequest(), req.GetMetadataContext()))
	if !verdict.Allow {
		return &McpRequestResult{Result: &McpRequestResult_Error{Error: denied(verdict.Reason, verdict.Message)}}, nil
	}
	return &McpRequestResult{Result: &McpRequestResult_Pass{Pass: &Pass{}}, HeaderMutation: identityHeaders(verdict)}, nil
}

// CheckResponse is called once the server has answered. For the tool list,
// already decided on the way in, it takes out the tools the agent has no
// grant for. The few methods the gateway can only consult here are decided
// like any other call (none of them is a tool call, so none carries
// parameters worth judging): a refusal withholds the answer.
func (s *Server) CheckResponse(ctx context.Context, res *McpResponse) (*McpResponseResult, error) {
	c := call(res.GetMethod(), nil, res.GetMetadataContext())
	if res.GetMethod() == MethodToolsList {
		if s.FilterTools == nil {
			return &McpResponseResult{Result: &McpResponseResult_Pass{Pass: &Pass{}}}, nil
		}
		filtered, err := s.FilterTools(ctx, c, res.GetMcpResponse())
		if err != nil {
			// A list that cannot be filtered is not shown at all.
			return &McpResponseResult{Result: &McpResponseResult_Error{Error: denied(decision.ReasonPolicyUnavailable, "the tool list could not be filtered")}}, nil
		}
		return &McpResponseResult{Result: &McpResponseResult_Mutated{Mutated: filtered}}, nil
	}
	if verdict := s.Decide(ctx, c); !verdict.Allow {
		return &McpResponseResult{Result: &McpResponseResult_Error{Error: denied(verdict.Reason, verdict.Message)}}, nil
	}
	return &McpResponseResult{Result: &McpResponseResult_Pass{Pass: &Pass{}}}, nil
}
