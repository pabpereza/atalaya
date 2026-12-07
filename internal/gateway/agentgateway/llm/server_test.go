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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pabpereza/atalaya/internal/decision"
)

func TestAuthorizer(t *testing.T) {
	var got decision.ModelCall
	verdict := decision.Verdict{Allow: true}
	a := &Authorizer{MaxBody: 64, Decide: func(_ context.Context, call decision.ModelCall) decision.Verdict {
		got = call
		return verdict
	}}
	ask := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, AuthorizePath, strings.NewReader(body))
		r.Header.Set(HeaderProvider, "anthropic")
		r.Header.Set(HeaderNamespace, "team")
		r.Header.Set(HeaderPod, "sbx-1")
		r.Header.Set(HeaderPodUID, "uid-1")
		r.Header.Set(HeaderServiceAccount, "agent")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}

	if w := ask(`{"model":"m"}`); w.Code != http.StatusOK {
		t.Errorf("allowed call: status %d", w.Code)
	}
	if got.Provider != "anthropic" || string(got.Body) != `{"model":"m"}` || got.Token.Namespace != "team" || got.Token.Name != "sbx-1" || got.Token.UID != "uid-1" || got.Token.ServiceAccount != "agent" {
		t.Errorf("call handed to the decision service: %+v", got)
	}

	verdict = decision.Verdict{Reason: decision.ReasonModelNotAllowed, Message: "model x is not listed"}
	w := ask(`{"model":"x"}`)
	if w.Code != http.StatusForbidden || w.Header().Get("X-Atalaya-Reason") != decision.ReasonModelNotAllowed ||
		!strings.Contains(w.Body.String(), "denied by Atalaya (model-not-allowed): model x is not listed") {
		t.Errorf("refused call: %d %s", w.Code, w.Body)
	}
	verdict = decision.Verdict{Reason: decision.ReasonBudgetExceeded, Message: "spent"}
	if w := ask(`{"model":"m"}`); w.Code != http.StatusTooManyRequests {
		t.Errorf("budget exhausted: status %d, want 429", w.Code)
	}

	// A body larger than the limit is not judged by its beginning.
	ask(`{"model":"m","padding":"` + strings.Repeat("x", 100) + `"}`)
	if got.Body != nil {
		t.Errorf("an oversized body was handed over cut short: %q", got.Body)
	}
}

func descriptor(tokens uint64, entries ...string) *RateLimitDescriptor {
	d := &RateLimitDescriptor{HitsAddend: &UInt64Value{Value: tokens}}
	for i := 0; i+1 < len(entries); i += 2 {
		d.Entries = append(d.Entries, &RateLimitDescriptor_Entry{Key: entries[i], Value: entries[i+1]})
	}
	return d
}

func TestUsageServer(t *testing.T) {
	var recorded []decision.ModelUsage
	s := &UsageServer{Record: func(_ context.Context, u decision.ModelUsage) { recorded = append(recorded, u) }}
	who := []string{EntryProvider, "anthropic", EntryNamespace, "team", EntryPod, "sbx-1", EntryPodUID, "uid-1", EntryModel, "claude"}
	report := func(req *RateLimitRequest) *RateLimitResponse {
		res, err := s.ShouldRateLimit(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		// It counts, it never limits.
		if res.OverallCode != RateLimitResponse_OK {
			t.Errorf("answer %v, want OK", res.OverallCode)
		}
		return res
	}

	report(&RateLimitRequest{Domain: Domain, Descriptors: []*RateLimitDescriptor{
		descriptor(1200, append([]string{EntryDirection, DirectionInput}, who...)...),
		descriptor(350, append([]string{EntryDirection, DirectionOutput}, who...)...),
	}})
	want := decision.ModelUsage{Provider: "anthropic", Model: "claude", Namespace: "team", Pod: "sbx-1", PodUID: "uid-1", InputTokens: 1200, OutputTokens: 350}
	if len(recorded) != 1 || recorded[0] != want {
		t.Fatalf("recorded %+v, want %+v", recorded, want)
	}

	// The cost may come on the request instead of on each descriptor.
	report(&RateLimitRequest{Domain: Domain, HitsAddend: 7, Descriptors: []*RateLimitDescriptor{
		{Entries: descriptor(0, append([]string{EntryDirection, DirectionOutput}, who...)...).Entries},
	}})
	if len(recorded) != 2 || recorded[1].OutputTokens != 7 || recorded[1].InputTokens != 0 {
		t.Errorf("cost on the request: %+v", recorded)
	}

	// Nothing to record: no tokens, another domain, a direction it does not know.
	report(&RateLimitRequest{Domain: Domain, Descriptors: []*RateLimitDescriptor{descriptor(0, append([]string{EntryDirection, DirectionInput}, who...)...)}})
	report(&RateLimitRequest{Domain: "somebody-else", Descriptors: []*RateLimitDescriptor{descriptor(50, append([]string{EntryDirection, DirectionInput}, who...)...)}})
	report(&RateLimitRequest{Domain: Domain, Descriptors: []*RateLimitDescriptor{descriptor(50, append([]string{EntryDirection, "sideways"}, who...)...)}})
	if len(recorded) != 2 {
		t.Errorf("recorded what it should not have: %+v", recorded[2:])
	}
}
