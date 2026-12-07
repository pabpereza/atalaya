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

package decision

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/budget"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/policy"
)

// fakeBudgets stops the agent when told to, and remembers what was charged.
type fakeBudgets struct {
	stop    *budget.Verdict
	err     error
	charged map[string]budget.Usage
}

func (b *fakeBudgets) Check(context.Context, string, string, map[string]string) (*budget.Verdict, error) {
	return b.stop, b.err
}

func (b *fakeBudgets) Add(_ context.Context, namespace, agent string, _ map[string]string, u budget.Usage) error {
	if b.charged == nil {
		b.charged = map[string]budget.Usage{}
	}
	b.charged[namespace+"/"+agent] = b.charged[namespace+"/"+agent].Add(u)
	return nil
}

func modelFixture(t *testing.T) (*fixture, *fakeBudgets) {
	f := newFixture(t)
	budgets := &fakeBudgets{}
	f.Budgets = budgets
	f.ModelMetrics = NewModelMetrics(prometheus.NewRegistry())
	f.Provider = func(_ context.Context, name string) (*atalayav1.ModelProvider, error) {
		if name != "anthropic" {
			return nil, errors.New("not found")
		}
		return &atalayav1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: atalayav1.ModelProviderSpec{
			Auth: &atalayav1.ModelProviderAuth{SecretRef: atalayav1.SecretRef{Path: "platform/models/anthropic"}},
			Models: []atalayav1.Model{
				{Name: "claude-sonnet", PriceEURPerMTokens: &atalayav1.TokenPrice{Input: resource.MustParse("2.75"), Output: resource.MustParse("13.75")}},
				{Name: "local-free"},
			},
		}}, nil
	}
	f.AgentModel = func(context.Context, string, string) (*atalayav1.ModelRef, error) {
		return &atalayav1.ModelRef{Provider: "anthropic", Name: "claude-sonnet"}, nil
	}
	return f, budgets
}

func modelCall(body string) ModelCall {
	return ModelCall{Provider: "anthropic", Body: []byte(body), Token: token}
}

func TestModelCalls(t *testing.T) {
	ask := func(model string) string {
		return `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
	}
	for _, tc := range []struct {
		name   string
		call   ModelCall
		setup  func(*fixture, *fakeBudgets)
		allow  bool
		reason string
	}{
		{"a model the provider lists", modelCall(ask("claude-sonnet")), nil, true, policy.ReasonAllowed},
		{"another one", modelCall(ask("local-free")), nil, true, policy.ReasonAllowed},
		{"a model the provider does not list", modelCall(ask("gpt-4o")), nil, false, ReasonModelNotAllowed},
		{"a listed model in another case", modelCall(ask("Claude-Sonnet")), nil, false, ReasonModelNotAllowed},
		{"a listed model with a suffix", modelCall(ask("claude-sonnet\n")), nil, false, ReasonBadRequest},
		{"two models, the listed one first", modelCall(`{"model":"claude-sonnet","model":"gpt-4o"}`), nil, false, ReasonBadRequest},
		{"two models, the listed one last", modelCall(`{"model":"gpt-4o","model":"claude-sonnet"}`), nil, false, ReasonBadRequest},
		{"no model", modelCall(`{"messages":[]}`), nil, false, ReasonBadRequest},
		{"a model that is not a string", modelCall(`{"model":["claude-sonnet"]}`), nil, false, ReasonBadRequest},
		{"no body (too large for the gateway to show)", modelCall(``), nil, false, ReasonBadRequest},
		{"a body that is not JSON", modelCall(`model=claude-sonnet`), nil, false, ReasonBadRequest},
		{"a provider that does not exist", ModelCall{Provider: "openai", Body: []byte(ask("gpt-4o")), Token: token}, nil, false, ReasonProviderUnknown},
		{"no provider", ModelCall{Body: []byte(ask("claude-sonnet")), Token: token}, nil, false, ReasonProviderUnknown},
		{"pod nobody claimed", modelCall(ask("claude-sonnet")), func(f *fixture, _ *fakeBudgets) {
			f.identify = &identity.Error{Reason: identity.ReasonNotClaimed, Detail: "pod is not claimed"}
		}, false, identity.ReasonNotClaimed},
		{"session that is not active (paused, ended)", modelCall(ask("claude-sonnet")), func(f *fixture, _ *fakeBudgets) {
			f.identify = &identity.Error{Reason: identity.ReasonSessionNotActive, Detail: "session is Paused"}
		}, false, identity.ReasonSessionNotActive},
		{"agent that declares another provider", modelCall(ask("claude-sonnet")), func(f *fixture, _ *fakeBudgets) {
			f.AgentModel = func(context.Context, string, string) (*atalayav1.ModelRef, error) {
				return &atalayav1.ModelRef{Provider: "local"}, nil
			}
		}, false, ReasonProviderNotDeclared},
		{"agent that declares no model", modelCall(ask("claude-sonnet")), func(f *fixture, _ *fakeBudgets) {
			f.AgentModel = func(context.Context, string, string) (*atalayav1.ModelRef, error) { return nil, nil }
		}, false, ReasonProviderNotDeclared},
		{"budget exhausted", modelCall(ask("claude-sonnet")), func(_ *fixture, b *fakeBudgets) {
			b.stop = &budget.Verdict{Budget: "monthly", Limit: "costEUR", Action: atalayav1.BudgetDeny, Usage: budget.Usage{Tokens: 1000, CostNano: 5_000_000_000}}
		}, false, ReasonBudgetExceeded},
		{"budget exhausted, free model", modelCall(ask("local-free")), func(_ *fixture, b *fakeBudgets) {
			b.stop = &budget.Verdict{Budget: "monthly", Limit: "tokens"}
		}, false, ReasonBudgetExceeded},
		{"budgets cannot be read", modelCall(ask("claude-sonnet")), func(_ *fixture, b *fakeBudgets) { b.err = errors.New("cache down") }, false, ReasonPolicyUnavailable},
		{"not ready", modelCall(ask("claude-sonnet")), func(f *fixture, _ *fakeBudgets) { f.Ready = func() bool { return false } }, false, ReasonNotReady},
		{"model calls not configured", modelCall(ask("claude-sonnet")), func(f *fixture, _ *fakeBudgets) { f.Budgets = nil }, false, ReasonPolicyUnavailable},
		{"audit cannot be written", modelCall(ask("claude-sonnet")), func(f *fixture, _ *fakeBudgets) { f.audit.Err = errors.New("disk full") }, false, ReasonAuditUnavailable},
	} {
		f, budgets := modelFixture(t)
		if tc.setup != nil {
			tc.setup(f, budgets)
		}
		v := f.DecideModel(context.Background(), tc.call)
		if v.Allow != tc.allow || v.Reason != tc.reason {
			t.Errorf("%s: allow=%v reason=%s (%s), want allow=%v reason=%s", tc.name, v.Allow, v.Reason, v.Message, tc.allow, tc.reason)
		}
		if f.audit.Err != nil {
			continue
		}
		// Every decision is on record, with who asked and for what.
		e := f.last(t)
		wantDecision := audit.Deny
		if tc.allow {
			wantDecision = audit.Allow
		}
		if e.Kind != audit.KindDecision || e.Decision != wantDecision || e.Reason != tc.reason || e.Method != MethodModelCall || e.Action != ActionModelCall || e.Namespace != ns {
			t.Errorf("%s: audit event %+v", tc.name, e)
		}
		if tc.allow && (e.CredentialRef != "openbao:platform/models/anthropic" || e.Session != "s1" || e.Attributes["gen_ai.request.model"] == "") {
			t.Errorf("%s: the allowed call does not say which session used which key and model: %+v", tc.name, e)
		}
		if !tc.allow && e.CredentialRef != "" {
			t.Errorf("%s: a refused call names a credential it never used", tc.name)
		}
		if tc.reason == ReasonBudgetExceeded && e.PolicyID != "budget/"+ns+"/monthly" {
			t.Errorf("%s: policy id %q does not name the budget", tc.name, e.PolicyID)
		}
	}
}

func TestUsageIsChargedAtTheProvidersPrices(t *testing.T) {
	f, budgets := modelFixture(t)
	if v := f.DecideModel(context.Background(), modelCall(`{"model":"claude-sonnet"}`)); !v.Allow {
		t.Fatalf("call refused: %+v", v)
	}
	// The report arrives when the call ends, keyed by the pod of the token.
	f.RecordUsage(context.Background(), ModelUsage{Provider: "anthropic", Model: "claude-sonnet", Namespace: ns, Pod: "sbx-1", PodUID: "uid-1", InputTokens: 1200, OutputTokens: 350})
	got := budgets.charged[ns+"/sre-agent"]
	if got.Tokens != 1550 || budget.FormatEUR(got.CostNano) != "0.0081125" {
		t.Errorf("charged %d tokens, %s EUR; want 1550 tokens, 0.0081125 EUR", got.Tokens, budget.FormatEUR(got.CostNano))
	}
	e := f.last(t)
	if e.Kind != audit.KindUsage || e.Agent != "sre-agent" || e.Session != "s1" || e.Attributes["gen_ai.usage.input_tokens"] != int64(1200) ||
		e.Attributes["gen_ai.usage.output_tokens"] != int64(350) || e.Attributes["cost.eur"] != "0.0081125" {
		t.Errorf("usage event: %+v", e)
	}
	if n := testutil.ToFloat64(f.ModelMetrics.Tokens.WithLabelValues(ns, "sre-agent", "anthropic", "claude-sonnet", "output")); n != 350 {
		t.Errorf("output tokens metric = %v", n)
	}
	if c := testutil.ToFloat64(f.ModelMetrics.Cost.WithLabelValues(ns, "sre-agent", "anthropic", "claude-sonnet")); c < 0.00811 || c > 0.00812 {
		t.Errorf("cost metric = %v", c)
	}

	// A model without a price is free, but its tokens still count.
	f.RecordUsage(context.Background(), ModelUsage{Provider: "anthropic", Model: "local-free", Namespace: ns, Pod: "sbx-1", PodUID: "uid-1", InputTokens: 100, OutputTokens: 100})
	if got := budgets.charged[ns+"/sre-agent"]; got.Tokens != 1750 || budget.FormatEUR(got.CostNano) != "0.0081125" {
		t.Errorf("after a free model: %+v", got)
	}
	// A report without tokens is nothing.
	before := len(f.audit.Events())
	f.RecordUsage(context.Background(), ModelUsage{Provider: "anthropic", Model: "claude-sonnet", PodUID: "uid-1"})
	if len(f.audit.Events()) != before {
		t.Error("an empty report was recorded")
	}

	// A report for a pod this process never authorized (it restarted): the
	// pod is looked up, and the usage is charged to its agent all the same.
	f.AgentOfPod = func(_ context.Context, namespace, pod, uid string) identity.Caller {
		return identity.Caller{Namespace: namespace, Pod: pod, Agent: "other-agent"}
	}
	f.RecordUsage(context.Background(), ModelUsage{Provider: "anthropic", Model: "claude-sonnet", Namespace: ns, Pod: "sbx-9", PodUID: "uid-9", InputTokens: 10})
	if got := budgets.charged[ns+"/other-agent"]; got.Tokens != 10 {
		t.Errorf("usage of an unknown pod: %+v", budgets.charged)
	}
	// And if nobody can tell whose it is, it is recorded, saying so.
	f.AgentOfPod = func(_ context.Context, namespace, pod, _ string) identity.Caller {
		return identity.Caller{Namespace: namespace, Pod: pod}
	}
	f.RecordUsage(context.Background(), ModelUsage{Provider: "anthropic", Model: "claude-sonnet", Namespace: ns, Pod: "gone", PodUID: "uid-gone", InputTokens: 10})
	if e := f.last(t); e.Kind != audit.KindUsage || !strings.Contains(e.Message, "could not be identified") || e.Pod != "gone" {
		t.Errorf("usage nobody can be charged for: %+v", e)
	}
}

func TestToolListShowsOnlyWhatTheAgentMayCall(t *testing.T) {
	f := newFixture(t)
	list := `{"tools":[{"name":"get_status","description":"x","inputSchema":{"type":"object"}},{"name":"restart_service"},{"name":"delete_database"},{"description":"no name"}],"nextCursor":"abc","_meta":{"k":"v"}}`
	names := func(raw []byte) string {
		var out struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			NextCursor string         `json:"nextCursor"`
			Meta       map[string]any `json:"_meta"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("filtered list is not valid: %v (%s)", err, raw)
		}
		var n []string
		for _, tool := range out.Tools {
			n = append(n, tool.Name)
		}
		return strings.Join(n, ",") + "|" + out.NextCursor + "|" + out.Meta["k"].(string)
	}
	call := Call{Connector: "ops", Method: "tools/list", Token: token}
	filtered, err := f.FilterTools(context.Background(), call, []byte(list))
	if err != nil {
		t.Fatal(err)
	}
	// The tool that needs approval stays: the agent may call it. The rest of the answer is untouched.
	if got := names(filtered); got != "get_status,restart_service|abc|v" {
		t.Errorf("filtered list: %s", got)
	}
	if !strings.Contains(string(filtered), `"inputSchema":{"type":"object"}`) {
		t.Errorf("a tool that stays lost part of its description: %s", filtered)
	}
	if empty, err := f.FilterTools(context.Background(), call, []byte(`{}`)); err != nil || string(empty) != `{"tools":[]}` {
		t.Errorf("a list without tools: %s, %v", empty, err)
	}

	// What cannot be filtered safely is withheld.
	if _, err := f.FilterTools(context.Background(), call, []byte(`[1,2]`)); err == nil {
		t.Error("a result that is not an object was passed on")
	}
	f.identify = &identity.Error{Reason: identity.ReasonSessionNotActive, Detail: "ended meanwhile"}
	if _, err := f.FilterTools(context.Background(), call, []byte(list)); err == nil {
		t.Error("a list was shown to a caller that is no longer a session")
	}
	f.identify = nil
	f.Ready = func() bool { return false }
	if _, err := f.FilterTools(context.Background(), call, []byte(list)); err == nil {
		t.Error("a list was shown before the service was ready")
	}
}

func TestCallsToHTTPConnectorsAreJudgedByTheRequestTheyStandFor(t *testing.T) {
	f := newFixture(t)
	api := &atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: "api"}, Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorHTTP, HTTP: &atalayav1.HTTPConnector{
		BaseURL: "https://api.example.com",
		Auth:    &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Path: "platform/connectors/api"}},
		Operations: []atalayav1.HTTPOperation{
			{Name: "get_item", Method: "GET", Path: "/items/{id}"},
			{Name: "list_users", Method: "GET", Path: "/admin/users"},
		},
	}}}
	f.Connector = func(context.Context, string) (*atalayav1.Connector, error) { return api, nil }
	grant := atalayav1.ConnectorGrant{ObjectMeta: metav1.ObjectMeta{Name: "api-grant"}, Spec: atalayav1.ConnectorGrantSpec{
		Connector: "api", Subjects: []atalayav1.GrantSubject{{AgentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}}}},
		HTTP: []atalayav1.HTTPRule{{Name: "read-items", Methods: []atalayav1.HTTPMethod{"GET"}, Paths: []string{"/items/*"}}},
	}}
	if _, err := f.Policy.Load(context.Background(), []atalayav1.ConnectorGrant{grant}); err != nil {
		t.Fatal(err)
	}
	call := func(tool, arguments string) Call {
		return Call{Connector: "api", Method: MethodToolsCall, Token: token, Params: []byte(`{"name":"` + tool + `","arguments":` + arguments + `}`)}
	}
	for _, tc := range []struct {
		name, tool, arguments string
		allow                 bool
		reason                string
	}{
		{"operation inside the rule", "get_item", `{"path":{"id":"42"}}`, true, policy.ReasonAllowed},
		{"generic request inside the rule", "http_request", `{"method":"GET","path":"/items/42"}`, true, policy.ReasonAllowed},
		{"operation outside the rule", "list_users", `{}`, false, policy.ReasonArgumentsNotAllowed},
		{"method outside the rule", "http_request", `{"method":"DELETE","path":"/items/42"}`, false, policy.ReasonToolNotAllowed},
		{"traversal never reaches the rules", "http_request", `{"method":"GET","path":"/items/../admin/users"}`, false, ReasonBadRequest},
		{"encoded traversal", "http_request", `{"method":"GET","path":"/items/%2e%2e%2fadmin"}`, false, ReasonBadRequest},
		{"parameter that climbs", "get_item", `{"path":{"id":"../admin/users"}}`, false, ReasonBadRequest},
		{"a header of the agent's", "get_item", `{"path":{"id":"42"},"headers":{"Authorization":"Bearer mine"}}`, false, ReasonBadRequest},
		{"unknown operation", "drop_table", `{}`, false, ReasonBadRequest},
	} {
		v := f.Decide(context.Background(), call(tc.tool, tc.arguments))
		if v.Allow != tc.allow || v.Reason != tc.reason {
			t.Errorf("%s: allow=%v reason=%s (%s), want allow=%v reason=%s", tc.name, v.Allow, v.Reason, v.Message, tc.allow, tc.reason)
		}
		e := f.last(t)
		if tc.allow && (e.PolicyID != "api-grant/read-items" || e.CredentialRef != "openbao:platform/connectors/api" || e.Attributes["url.path"] != "/items/42") {
			t.Errorf("%s: audit event %+v", tc.name, e)
		}
		// The verdict tells the gateway who the call is from, for the connector.
		if tc.allow && (!v.Internal || v.Caller.Session != "s1" || v.Caller.Agent != "sre-agent" || v.PolicyID != "api-grant/read-items") {
			t.Errorf("%s: verdict without the caller: %+v", tc.name, v)
		}
	}

	// The tool list: operations a rule could reach, and the generic tool.
	list := `{"tools":[{"name":"get_item"},{"name":"list_users"},{"name":"http_request"}]}`
	filtered, err := f.FilterTools(context.Background(), Call{Connector: "api", Method: "tools/list", Token: token}, []byte(list))
	if err != nil || string(filtered) != `{"tools":[{"name":"get_item"},{"name":"http_request"}]}` {
		t.Errorf("filtered list of an http connector: %s, %v", filtered, err)
	}
}
