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

package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/pabpereza/atalaya/internal/decision"
	"github.com/pabpereza/atalaya/internal/identity"
)

// Authorizer answers the gateway's authorization requests for model calls:
// 200 lets the call through, anything else stops it and is what the agent gets.
type Authorizer struct {
	Decide func(ctx context.Context, call decision.ModelCall) decision.Verdict
	// MaxBody is the largest request body read.
	MaxBody int64
}

func (a *Authorizer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	limit := a.MaxBody
	if limit <= 0 {
		limit = 4 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		body = nil // judged as a request without a model: refused
	}
	verdict := a.Decide(r.Context(), decision.ModelCall{
		Provider: r.Header.Get(HeaderProvider),
		Body:     body,
		Token: identity.PodRef{
			Namespace:      r.Header.Get(HeaderNamespace),
			Name:           r.Header.Get(HeaderPod),
			UID:            r.Header.Get(HeaderPodUID),
			ServiceAccount: r.Header.Get(HeaderServiceAccount),
		},
	})
	if verdict.Allow {
		w.WriteHeader(http.StatusOK)
		return
	}
	// The shape of the providers' own errors, so that clients show the reason.
	status := http.StatusForbidden
	if verdict.Reason == decision.ReasonBudgetExceeded {
		status = http.StatusTooManyRequests
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Atalaya-Reason", verdict.Reason)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"message": "denied by Atalaya (" + verdict.Reason + "): " + verdict.Message,
		"type":    "atalaya_denied", "code": verdict.Reason,
	}})
}

// UsageServer receives the gateway's token reports (see the package comment).
type UsageServer struct {
	UnimplementedRateLimitServiceServer
	Record func(ctx context.Context, usage decision.ModelUsage)
}

// ShouldRateLimit adds up the tokens of the descriptors of one call and
// records them. It always answers OK: this service counts, it does not limit.
func (s *UsageServer) ShouldRateLimit(ctx context.Context, req *RateLimitRequest) (*RateLimitResponse, error) {
	ok := &RateLimitResponse{OverallCode: RateLimitResponse_OK}
	if req.GetDomain() != Domain {
		return ok, nil
	}
	var usage decision.ModelUsage
	for _, d := range req.GetDescriptors() {
		entries := map[string]string{}
		for _, e := range d.GetEntries() {
			entries[e.GetKey()] = e.GetValue()
		}
		// The cost of the descriptor, or the one of the request for all of them.
		tokens := int64(req.GetHitsAddend())
		if d.GetHitsAddend() != nil {
			tokens = int64(d.GetHitsAddend().GetValue())
		}
		ok.Statuses = append(ok.Statuses, &RateLimitResponse_DescriptorStatus{Code: RateLimitResponse_OK})
		if tokens <= 0 {
			continue
		}
		switch entries[EntryDirection] {
		case DirectionInput:
			usage.InputTokens += tokens
		case DirectionOutput:
			usage.OutputTokens += tokens
		default:
			continue
		}
		usage.Provider, usage.Model = entries[EntryProvider], entries[EntryModel]
		usage.Namespace, usage.Pod, usage.PodUID = entries[EntryNamespace], entries[EntryPod], entries[EntryPodUID]
	}
	if s.Record != nil && (usage.InputTokens > 0 || usage.OutputTokens > 0) {
		s.Record(ctx, usage)
	}
	return ok, nil
}
