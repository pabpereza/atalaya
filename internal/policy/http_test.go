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

package policy

import (
	"context"
	"sort"
	"strings"
	"testing"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func httpGrant(name string, tools []atalayav1.ToolRule, rules ...atalayav1.HTTPRule) atalayav1.ConnectorGrant {
	g := grant(name, "api", byAgentLabel("role", "responder"), tools...)
	g.Spec.HTTP = rules
	return g
}

func decideHTTP(t *testing.T, e *Engine, tool, method, path string) Decision {
	t.Helper()
	d, err := e.Evaluate(context.Background(), Input{
		Subject:   Subject{Namespace: "team", AgentLabels: map[string]string{"role": "responder"}},
		Connector: "api", Tool: tool, Arguments: map[string]any{}, HTTP: &HTTPCall{Method: method, Path: path},
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRulesByMethodAndPath(t *testing.T) {
	e := load(t, httpGrant("sre-api", []atalayav1.ToolRule{{Name: "reports", Tools: []string{"get_report"}}},
		atalayav1.HTTPRule{Name: "read-org", Methods: []atalayav1.HTTPMethod{"GET", "HEAD"}, Paths: []string{"/repos/my-org/**", "/user"}},
		atalayav1.HTTPRule{Name: "comment", Methods: []atalayav1.HTTPMethod{"POST"}, Paths: []string{"/repos/my-org/*/issues/*/comments"}, RequireApproval: true},
	))
	for _, tc := range []struct {
		name, tool, method, path string
		action                   Action
		reason, policy           string
	}{
		{"path below the pattern", "http_request", "GET", "/repos/my-org/atalaya", Allow, ReasonAllowed, "sre-api/read-org"},
		{"deeper below the pattern", "get_issue", "GET", "/repos/my-org/atalaya/issues/7", Allow, ReasonAllowed, "sre-api/read-org"},
		{"second method of the rule", "http_request", "HEAD", "/user", Allow, ReasonAllowed, "sre-api/read-org"},
		{"the rule asks for approval", "create_comment", "POST", "/repos/my-org/atalaya/issues/7/comments", Approve, ReasonApprovalRequired, "sre-api/comment"},
		{"another organisation", "http_request", "GET", "/repos/other-org/x", Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"the pattern's own directory", "http_request", "GET", "/repos/my-org", Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"a prefix that only looks alike", "http_request", "GET", "/repos/my-organization/x", Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"a path that only ends alike", "http_request", "GET", "/admin/user", Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"allowed path, method of another rule", "http_request", "POST", "/repos/my-org/atalaya", Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"one segment too many for *", "http_request", "POST", "/repos/my-org/a/b/issues/7/comments", Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"method no rule lists", "http_request", "DELETE", "/repos/my-org/atalaya", Deny, ReasonToolNotAllowed, DefaultDenyPolicyID},
		{"method in another case", "http_request", "get", "/user", Deny, ReasonToolNotAllowed, DefaultDenyPolicyID},
		// An operation granted by name is allowed whatever its path: the rule is about the tool.
		{"operation granted by name", "get_report", "GET", "/reports/weekly", Allow, ReasonAllowed, "sre-api/reports"},
	} {
		d := decideHTTP(t, e, tc.tool, tc.method, tc.path)
		if d.Action != tc.action || d.Reason != tc.reason || d.PolicyID() != tc.policy {
			t.Errorf("%s: %s %s (%s) -> %s/%s by %s, want %s/%s by %s", tc.name, tc.method, tc.path, tc.tool, d.Action, d.Reason, d.PolicyID(), tc.action, tc.reason, tc.policy)
		}
	}

	// Rules by method and path say nothing about calls that are not HTTP requests.
	d := decide(t, e, Subject{Namespace: "team", AgentLabels: map[string]string{"role": "responder"}}, "api", "http_request", `{}`)
	if d.Action != Deny {
		t.Errorf("a call without a request was allowed by a rule by method and path: %+v", d)
	}
	// Nor about agents the grant does not select.
	other, _ := e.Evaluate(context.Background(), Input{Subject: Subject{Namespace: "team", AgentLabels: map[string]string{"role": "other"}},
		Connector: "api", Tool: "http_request", HTTP: &HTTPCall{Method: "GET", Path: "/user"}})
	if other.Action != Deny || other.Reason != ReasonNoGrant {
		t.Errorf("an agent without the grant: %+v", other)
	}
}

func TestApprovalAcrossRulesByPathAndByName(t *testing.T) {
	// A call needs approval if any rule that matches it asks for it, whatever
	// the kind of the rules.
	e := load(t,
		httpGrant("careful", nil, atalayav1.HTTPRule{Name: "delete", Methods: []atalayav1.HTTPMethod{"DELETE"}, Paths: []string{"/items/*"}, RequireApproval: true}),
		httpGrant("trusted", []atalayav1.ToolRule{{Name: "cleanup", Tools: []string{"delete_item"}}}),
	)
	if d := decideHTTP(t, e, "delete_item", "DELETE", "/items/7"); d.Action != Approve || d.PolicyID() != "careful/delete" {
		t.Errorf("the rule that asks for approval must win over one that does not: %+v", d)
	}
	if d := decideHTTP(t, e, "http_request", "DELETE", "/items/7"); d.Action != Approve || d.PolicyID() != "careful/delete" {
		t.Errorf("only the careful rule covers the generic tool: %+v", d)
	}
}

func TestHTTPRuleThatDoesNotCompileIsLeftOut(t *testing.T) {
	e := &Engine{}
	problems, err := e.Load(context.Background(), []atalayav1.ConnectorGrant{httpGrant("g", nil,
		atalayav1.HTTPRule{Name: "bad", Methods: []atalayav1.HTTPMethod{"GET"}, Paths: []string{"/items/a*"}},
		atalayav1.HTTPRule{Name: "good", Methods: []atalayav1.HTTPMethod{"GET"}, Paths: []string{"/items/*"}},
	)})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Rule != "bad" || !strings.Contains(problems[0].Message, `"*" stands for a whole segment`) {
		t.Fatalf("problems: %v", problems)
	}
	// The bad rule never matches; the rest of the grant still applies.
	if d := decideHTTP(t, e, "http_request", "GET", "/items/abc"); d.Action != Allow || d.PolicyID() != "g/good" {
		t.Errorf("the good rule: %+v", d)
	}
}

func TestVisibility(t *testing.T) {
	e := load(t,
		httpGrant("api-grant", []atalayav1.ToolRule{{Name: "reports", Tools: []string{"get_report", "list_reports"}}},
			atalayav1.HTTPRule{Name: "read", Methods: []atalayav1.HTTPMethod{"GET"}, Paths: []string{"/items/*"}}),
		grant("ops-grant", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}}),
		grant("for-others", "api", byAgentLabel("role", "other"), atalayav1.ToolRule{Name: "admin", Tools: []string{"drop_database"}}),
	)
	responder := Subject{Namespace: "team", AgentLabels: map[string]string{"role": "responder"}}
	v, err := e.Visible(context.Background(), responder, "api")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range v.Tools {
		names = append(names, name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "get_report,list_reports" {
		t.Errorf("tools the agent's grants cover on the connector: %v", names)
	}
	if len(v.HTTP) != 1 || strings.Join(v.HTTP[0].Methods, ",") != "GET" || strings.Join(v.HTTP[0].Paths, ",") != "/items/*" {
		t.Errorf("rules by method and path: %+v", v.HTTP)
	}
	if v, _ := e.Visible(context.Background(), responder, "ops"); !v.Tools["*"] {
		t.Errorf("a rule for every tool: %+v", v)
	}
	if v, _ := e.Visible(context.Background(), Subject{Namespace: "team"}, "api"); len(v.Tools) != 0 || len(v.HTTP) != 0 {
		t.Errorf("an agent without grants sees something: %+v", v)
	}
	if _, err := (&Engine{}).Visible(context.Background(), responder, "api"); err == nil {
		t.Error("no policy loaded: want an error")
	}
}
