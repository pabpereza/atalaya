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
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func when(argument string, op atalayav1.ArgumentOperator, values ...string) atalayav1.ArgumentCondition {
	return atalayav1.ArgumentCondition{Argument: argument, Operator: op, Values: values}
}

func grant(name, connector string, subjects []atalayav1.GrantSubject, rules ...atalayav1.ToolRule) atalayav1.ConnectorGrant {
	return atalayav1.ConnectorGrant{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       atalayav1.ConnectorGrantSpec{Connector: connector, Subjects: subjects, Tools: rules},
	}
}

func byAgentLabel(k, v string) []atalayav1.GrantSubject {
	return []atalayav1.GrantSubject{{AgentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{k: v}}}}
}

var responder = Subject{
	Namespace:       "team-sre",
	AgentLabels:     map[string]string{"role": "responder"},
	NamespaceLabels: map[string]string{"team": "sre", "kubernetes.io/metadata.name": "team-sre"},
}

func load(t *testing.T, grants ...atalayav1.ConnectorGrant) *Engine {
	t.Helper()
	e := &Engine{}
	problems, err := e.Load(context.Background(), grants)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	return e
}

func decide(t *testing.T, e *Engine, s Subject, connector, tool, arguments string) Decision {
	t.Helper()
	args, err := ParseArguments([]byte(arguments))
	if err != nil {
		t.Fatalf("arguments %s: %v", arguments, err)
	}
	d, err := e.Evaluate(context.Background(), Input{Subject: s, Connector: connector, Tool: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestNothingIsAllowedBeforeGrantsAreLoaded(t *testing.T) {
	e := &Engine{}
	d, err := e.Evaluate(context.Background(), Input{Subject: responder, Connector: "ops", Tool: "get_status"})
	if err == nil || d.Action != Deny {
		t.Fatalf("got %+v, %v; want a denial and ErrNotLoaded", d, err)
	}
	if ok, err := e.HasAccess(context.Background(), responder, "ops"); ok || err == nil {
		t.Fatalf("HasAccess = %v, %v", ok, err)
	}
}

func TestDefaultDenyAndReasons(t *testing.T) {
	e := load(t,
		grant("sre-ops", "ops", byAgentLabel("role", "responder"),
			atalayav1.ToolRule{Name: "read", Tools: []string{"get_status"}},
			atalayav1.ToolRule{Name: "purge-old", Tools: []string{"purge_logs"}, When: []atalayav1.ArgumentCondition{when("days", atalayav1.ArgumentGreaterOrEqual, "7")}},
		),
		grant("others-db", "db", byAgentLabel("role", "dba"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}}),
	)
	for _, tc := range []struct {
		name, connector, tool, args string
		action                      Action
		reason, policyID            string
	}{
		{"no grants at all for the connector", "unknown", "get_status", `{}`, Deny, ReasonNoGrant, DefaultDenyPolicyID},
		{"a grant exists but selects other agents", "db", "query", `{}`, Deny, ReasonNoGrant, DefaultDenyPolicyID},
		{"allowed tool", "ops", "get_status", `{"service":"nginx"}`, Allow, ReasonAllowed, "sre-ops/read"},
		{"tool of the connector that no rule names", "ops", "restart_service", `{}`, Deny, ReasonToolNotAllowed, DefaultDenyPolicyID},
		{"tool names are exact", "ops", "get_status2", `{}`, Deny, ReasonToolNotAllowed, DefaultDenyPolicyID},
		{"tool names are case sensitive", "ops", "Get_Status", `{}`, Deny, ReasonToolNotAllowed, DefaultDenyPolicyID},
		{"argument within the rule", "ops", "purge_logs", `{"days":30}`, Allow, ReasonAllowed, "sre-ops/purge-old"},
		{"argument at the limit", "ops", "purge_logs", `{"days":7}`, Allow, ReasonAllowed, "sre-ops/purge-old"},
		{"argument outside the rule", "ops", "purge_logs", `{"days":1}`, Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"argument missing", "ops", "purge_logs", `{}`, Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"number sent as a string", "ops", "purge_logs", `{"days":"30"}`, Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"number sent as a list", "ops", "purge_logs", `{"days":[30]}`, Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"fractional number below the limit", "ops", "purge_logs", `{"days":6.999}`, Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
		{"huge exponent", "ops", "purge_logs", `{"days":1e400}`, Allow, ReasonAllowed, "sre-ops/purge-old"},
		{"negative number", "ops", "purge_logs", `{"days":-30}`, Deny, ReasonArgumentsNotAllowed, DefaultDenyPolicyID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decide(t, e, responder, tc.connector, tc.tool, tc.args)
			if d.Action != tc.action || d.Reason != tc.reason || d.PolicyID() != tc.policyID {
				t.Errorf("got %s/%s by %s, want %s/%s by %s", d.Action, d.Reason, d.PolicyID(), tc.action, tc.reason, tc.policyID)
			}
		})
	}
	d := decide(t, e, responder, "ops", "purge_logs", `{"days":1}`)
	if !reflect.DeepEqual(d.Considered, []string{"sre-ops/purge-old"}) {
		t.Errorf("considered = %v", d.Considered)
	}
}

func TestArgumentOperators(t *testing.T) {
	rule := func(c ...atalayav1.ArgumentCondition) *Engine {
		return load(t, grant("g", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "r", Tools: []string{"t"}, When: c}))
	}
	for _, tc := range []struct {
		name  string
		cond  []atalayav1.ArgumentCondition
		args  string
		allow bool
	}{
		{"In: listed", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging", "dev")}, `{"env":"dev"}`, true},
		{"In: not listed", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging", "dev")}, `{"env":"production"}`, false},
		{"In: missing", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging")}, `{}`, false},
		{"In: differs in case", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging")}, `{"env":"Staging"}`, false},
		{"In: trailing space", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging")}, `{"env":"staging "}`, false},
		{"In: a list holding an allowed value", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging")}, `{"env":["staging","production"]}`, false},
		{"In: null", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "null")}, `{"env":null}`, false},
		{"In: number by its text", []atalayav1.ArgumentCondition{when("replicas", atalayav1.ArgumentIn, "1", "2")}, `{"replicas":2}`, true},
		{"In: boolean by its text", []atalayav1.ArgumentCondition{when("dryRun", atalayav1.ArgumentIn, "true")}, `{"dryRun":true}`, true},
		{"In: boolean false is a value, not an absence", []atalayav1.ArgumentCondition{when("dryRun", atalayav1.ArgumentIn, "true")}, `{"dryRun":false}`, false},
		{"NotIn: listed", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentNotIn, "production")}, `{"env":"production"}`, false},
		{"NotIn: not listed", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentNotIn, "production")}, `{"env":"dev"}`, true},
		{"NotIn: missing holds", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentNotIn, "production")}, `{}`, true},
		{"Matches: full match", []atalayav1.ArgumentCondition{when("unit", atalayav1.ArgumentMatches, `[a-z0-9-]+\.service`)}, `{"unit":"nginx.service"}`, true},
		{"Matches: is anchored at the end", []atalayav1.ArgumentCondition{when("unit", atalayav1.ArgumentMatches, `[a-z0-9-]+\.service`)}, `{"unit":"nginx.service; rm -rf /"}`, false},
		{"Matches: is anchored at the start", []atalayav1.ArgumentCondition{when("unit", atalayav1.ArgumentMatches, `[a-z0-9-]+\.service`)}, `{"unit":"$(id) nginx.service"}`, false},
		{"Matches: alternation stays anchored", []atalayav1.ArgumentCondition{when("unit", atalayav1.ArgumentMatches, `a|b`)}, `{"unit":"ab"}`, false},
		{"Matches: newline does not end the match", []atalayav1.ArgumentCondition{when("unit", atalayav1.ArgumentMatches, `[a-z]+`)}, `{"unit":"nginx\nrm"}`, false},
		{"Matches: missing", []atalayav1.ArgumentCondition{when("unit", atalayav1.ArgumentMatches, `.*`)}, `{}`, false},
		{"NotMatches: matches", []atalayav1.ArgumentCondition{when("path", atalayav1.ArgumentNotMatches, `/etc/.*`)}, `{"path":"/etc/shadow"}`, false},
		{"NotMatches: does not match", []atalayav1.ArgumentCondition{when("path", atalayav1.ArgumentNotMatches, `/etc/.*`)}, `{"path":"/tmp/x"}`, true},
		{"HasPrefix: has it", []atalayav1.ArgumentCondition{when("path", atalayav1.ArgumentHasPrefix, "/srv/", "/tmp/")}, `{"path":"/tmp/x"}`, true},
		{"HasPrefix: has not", []atalayav1.ArgumentCondition{when("path", atalayav1.ArgumentHasPrefix, "/srv/")}, `{"path":"/etc/srv/"}`, false},
		{"HasPrefix: not a string", []atalayav1.ArgumentCondition{when("path", atalayav1.ArgumentHasPrefix, "1")}, `{"path":123}`, false},
		{"LessOrEqual: below", []atalayav1.ArgumentCondition{when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"minutes":30}`, true},
		{"LessOrEqual: above", []atalayav1.ArgumentCondition{when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"minutes":61}`, false},
		{"LessOrEqual: just above, as a decimal", []atalayav1.ArgumentCondition{when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"minutes":60.0001}`, false},
		{"LessOrEqual: above, in exponent form", []atalayav1.ArgumentCondition{when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"minutes":6e9}`, false},
		{"LessOrEqual: beyond 64 bits", []atalayav1.ArgumentCondition{when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"minutes":18446744073709551677}`, false},
		{"LessOrEqual: boolean", []atalayav1.ArgumentCondition{when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"minutes":false}`, false},
		{"Exists: present", []atalayav1.ArgumentCondition{when("reason", atalayav1.ArgumentExists)}, `{"reason":""}`, true},
		{"Exists: present but false", []atalayav1.ArgumentCondition{when("reason", atalayav1.ArgumentExists)}, `{"reason":false}`, true},
		{"Exists: present but null", []atalayav1.ArgumentCondition{when("reason", atalayav1.ArgumentExists)}, `{"reason":null}`, true},
		{"Exists: missing", []atalayav1.ArgumentCondition{when("reason", atalayav1.ArgumentExists)}, `{}`, false},
		{"DoesNotExist: missing", []atalayav1.ArgumentCondition{when("force", atalayav1.ArgumentDoesNotExist)}, `{}`, true},
		{"DoesNotExist: present", []atalayav1.ArgumentCondition{when("force", atalayav1.ArgumentDoesNotExist)}, `{"force":true}`, false},
		{"DoesNotExist: present but false", []atalayav1.ArgumentCondition{when("force", atalayav1.ArgumentDoesNotExist)}, `{"force":false}`, false},
		{"DoesNotExist: present but null", []atalayav1.ArgumentCondition{when("force", atalayav1.ArgumentDoesNotExist)}, `{"force":null}`, false},
		{"nested: reaches into objects", []atalayav1.ArgumentCondition{when("filter.owner", atalayav1.ArgumentIn, "sre")}, `{"filter":{"owner":"sre"}}`, true},
		{"nested: a flat key with a dot is another argument", []atalayav1.ArgumentCondition{when("filter.owner", atalayav1.ArgumentIn, "sre")}, `{"filter.owner":"sre","filter":{"owner":"root"}}`, false},
		{"nested: does not reach into lists", []atalayav1.ArgumentCondition{when("filter.owner", atalayav1.ArgumentIn, "sre")}, `{"filter":[{"owner":"sre"}]}`, false},
		{"all conditions must hold: one fails", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging"), when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"env":"staging","minutes":90}`, false},
		{"all conditions must hold: both hold", []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging"), when("minutes", atalayav1.ArgumentLessOrEqual, "60")}, `{"env":"staging","minutes":10}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decide(t, rule(tc.cond...), responder, "ops", "t", tc.args)
			if (d.Action == Allow) != tc.allow {
				t.Errorf("args %s: got %s (%s), want allow=%v", tc.args, d.Action, d.Reason, tc.allow)
			}
		})
	}
}

// The call needs approval if any rule that matches it requires approval.
func TestApprovalSemantics(t *testing.T) {
	staging := when("environment", atalayav1.ArgumentIn, "staging")
	e := load(t,
		grant("b-ops", "ops", byAgentLabel("role", "responder"),
			atalayav1.ToolRule{Name: "restart-any", Tools: []string{"restart_service"}, RequireApproval: true},
			atalayav1.ToolRule{Name: "restart-staging", Tools: []string{"restart_service"}, When: []atalayav1.ArgumentCondition{staging}},
			atalayav1.ToolRule{Name: "drop", Tools: []string{"delete_database"}, RequireApproval: true},
		),
		func() atalayav1.ConnectorGrant {
			g := grant("a-ops-extra", "ops", byAgentLabel("role", "responder"),
				atalayav1.ToolRule{Name: "drop-too", Tools: []string{"delete_database"}, RequireApproval: true})
			g.Spec.ApprovalTimeout = &metav1.Duration{Duration: 90 * time.Second}
			return g
		}(),
	)
	d := decide(t, e, responder, "ops", "restart_service", `{"environment":"staging"}`)
	if d.Action != Approve || d.PolicyID() != "b-ops/restart-any" {
		t.Errorf("staging: got %s by %s; a matching rule with approval must hold it even if another lets it through", d.Action, d.PolicyID())
	}
	d = decide(t, e, responder, "ops", "restart_service", `{"environment":"production"}`)
	if d.Action != Approve || d.PolicyID() != "b-ops/restart-any" || d.ApprovalTimeout != DefaultApprovalTimeout {
		t.Errorf("production: got %s by %s (timeout %s); want approval by b-ops/restart-any", d.Action, d.PolicyID(), d.ApprovalTimeout)
	}
	// Two rules of two grants, both requiring approval: the first by name asks, with its grant's timeout.
	d = decide(t, e, responder, "ops", "delete_database", `{}`)
	if d.Action != Approve || d.PolicyID() != "a-ops-extra/drop-too" || d.ApprovalTimeout != 90*time.Second {
		t.Errorf("delete: got %s by %s (timeout %s)", d.Action, d.PolicyID(), d.ApprovalTimeout)
	}
}

func TestSubjects(t *testing.T) {
	all := atalayav1.ToolRule{Name: "all", Tools: []string{"*"}}
	e := load(t,
		grant("by-namespace-and-agent", "c1", []atalayav1.GrantSubject{{
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "sre"}},
			AgentSelector:     &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}},
		}}, all),
		grant("any-of-two-subjects", "c2", []atalayav1.GrantSubject{
			{AgentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "nobody"}}},
			{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "sre"}}},
		}, all),
		grant("by-expressions", "c3", []atalayav1.GrantSubject{{AgentSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "role", Operator: metav1.LabelSelectorOpIn, Values: []string{"responder", "oncall"}},
			{Key: "quarantined", Operator: metav1.LabelSelectorOpDoesNotExist},
			{Key: "tier", Operator: metav1.LabelSelectorOpNotIn, Values: []string{"experimental"}},
		}}}}, all),
		grant("everyone-in-any-namespace", "c4", []atalayav1.GrantSubject{{NamespaceSelector: &metav1.LabelSelector{}}}, all),
		grant("needs-a-label-to-exist", "c5", []atalayav1.GrantSubject{{AgentSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "approved-by", Operator: metav1.LabelSelectorOpExists},
		}}}}, all),
	)
	other := Subject{Namespace: "team-web", AgentLabels: map[string]string{"role": "responder"}, NamespaceLabels: map[string]string{"team": "web"}}
	quarantined := Subject{Namespace: "team-sre", AgentLabels: map[string]string{"role": "responder", "quarantined": ""}, NamespaceLabels: responder.NamespaceLabels}
	unlabelled := Subject{Namespace: "team-web"}
	for _, tc := range []struct {
		name    string
		subject Subject
		want    []string
	}{
		{"responder of team-sre", responder, []string{"any-of-two-subjects", "by-expressions", "by-namespace-and-agent", "everyone-in-any-namespace"}},
		{"same labels, another namespace", other, []string{"by-expressions", "everyone-in-any-namespace"}},
		{"quarantined agent", quarantined, []string{"any-of-two-subjects", "by-namespace-and-agent", "everyone-in-any-namespace"}},
		{"agent and namespace without labels", unlabelled, []string{"everyone-in-any-namespace"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.GrantsOf(context.Background(), tc.subject)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	if ok, _ := e.HasAccess(context.Background(), other, "c1"); ok {
		t.Error("an agent of another namespace got access to c1")
	}
	if ok, _ := e.HasAccess(context.Background(), responder, "c1"); !ok {
		t.Error("the responder of team-sre has no access to c1")
	}
}

func TestCompile(t *testing.T) {
	deleted := grant("deleted", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}})
	now := metav1.Now()
	deleted.DeletionTimestamp = &now
	bad := grant("bad", "ops", byAgentLabel("role", "responder"),
		atalayav1.ToolRule{Name: "bad-regex", Tools: []string{"t"}, When: []atalayav1.ArgumentCondition{when("a", atalayav1.ArgumentMatches, "(")}},
		atalayav1.ToolRule{Name: "bad-number", Tools: []string{"t"}, When: []atalayav1.ArgumentCondition{when("a", atalayav1.ArgumentLessOrEqual, "ten")}},
		atalayav1.ToolRule{Name: "not-json-number", Tools: []string{"t"}, When: []atalayav1.ArgumentCondition{when("a", atalayav1.ArgumentLessOrEqual, "0x10")}},
		atalayav1.ToolRule{Name: "no-values", Tools: []string{"t"}, When: []atalayav1.ArgumentCondition{when("a", atalayav1.ArgumentIn)}},
		atalayav1.ToolRule{Name: "good", Tools: []string{"ok"}},
	)
	noSelectors := grant("no-selectors", "ops", []atalayav1.GrantSubject{{}}, atalayav1.ToolRule{Name: "all", Tools: []string{"*"}})

	e := &Engine{}
	problems, err := e.Load(context.Background(), []atalayav1.ConnectorGrant{deleted, bad, noSelectors})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range problems {
		names = append(names, p.Grant+"/"+p.Rule)
	}
	if want := []string{"bad/bad-number", "bad/bad-regex", "bad/no-values", "bad/not-json-number"}; !reflect.DeepEqual(names, want) {
		t.Errorf("problems = %v, want %v", names, want)
	}
	// A rule that does not compile never matches; the rest of the grant still works.
	if d := decide(t, e, responder, "ops", "t", `{"a":"x"}`); d.Action != Deny {
		t.Errorf("a broken rule allowed a call: %+v", d)
	}
	if d := decide(t, e, responder, "ops", "ok", `{}`); d.Action != Allow || d.PolicyID() != "bad/good" {
		t.Errorf("the valid rule of the grant stopped working: %+v", d)
	}
	grants, _ := e.GrantsOf(context.Background(), responder)
	if !reflect.DeepEqual(grants, []string{"bad"}) {
		t.Errorf("grants of the agent = %v; a grant being deleted or a subject without selectors must select nobody", grants)
	}
}

func TestParseArguments(t *testing.T) {
	for _, raw := range []string{``, `null`, `{}`, ` {"a":{"b":[1,{"c":null}]}} `} {
		if _, err := ParseArguments([]byte(raw)); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for raw, want := range map[string]string{
		`{"days":30,"days":1}`:                 "duplicate key",
		`{"a":{"x":1,"x":2}}`:                  "duplicate key",
		`{"a":[{"x":1,"x":2}]}`:                "duplicate key",
		`{"days":30,"da` + "\\" + `u0079s":1}`: "duplicate key",
		`[1,2]`:                                "must be a JSON object",
		`"text"`:                               "must be a JSON object",
		`{"a":1} {"a":2}`:                      "data after",
		`{"a":1`:                               "invalid JSON",
		`{"a":NaN}`:                            "invalid JSON",
		strings.Repeat(`{"a":`, 80) + `1` + strings.Repeat(`}`, 80): "nested too deeply",
	} {
		if _, err := ParseArguments([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.40q: got %v, want an error with %q", raw, err, want)
		}
	}
	args, _ := ParseArguments([]byte(`{"n":18446744073709551677}`))
	if got := args["n"].(interface{ String() string }).String(); got != "18446744073709551677" {
		t.Errorf("number lost precision: %s", got)
	}
}

func TestEffectivePermissions(t *testing.T) {
	got := EffectivePermissions([]atalayav1.ConnectorGrant{
		grant("sre-dynatrace", "dynatrace", nil,
			atalayav1.ToolRule{Name: "read", Tools: []string{"query_metrics", "get_problems"}},
			atalayav1.ToolRule{Name: "window", Tools: []string{"create_maintenance_window"}, RequireApproval: true},
			atalayav1.ToolRule{Name: "restart", Tools: []string{"restart"}, RequireApproval: true},
		),
		grant("sre-dynatrace-staging", "dynatrace", nil,
			atalayav1.ToolRule{Name: "restart-staging", Tools: []string{"restart"}, When: []atalayav1.ArgumentCondition{when("env", atalayav1.ArgumentIn, "staging")}},
		),
		{ObjectMeta: metav1.ObjectMeta{Name: "github-read"}, Spec: atalayav1.ConnectorGrantSpec{Connector: "github", HTTP: []atalayav1.HTTPRule{
			{Name: "read", Methods: []atalayav1.HTTPMethod{"GET"}, Paths: []string{"/repos/my-org/**"}},
		}}},
	})
	want := []atalayav1.EffectivePermission{
		{Connector: "dynatrace", Tools: []string{"create_maintenance_window", "get_problems", "query_metrics", "restart"},
			ApprovalRequired: []string{"create_maintenance_window", "restart"}, Grants: []string{"sre-dynatrace", "sre-dynatrace-staging"}},
		{Connector: "github", Tools: []string{"GET /repos/my-org/**"}, Grants: []string{"github-read"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}

	// With an AgentPolicy bound: its unconditional denials take tools out,
	// its approval rules add to ApprovalRequired, and it adds no connector.
	got = EffectivePermissions([]atalayav1.ConnectorGrant{
		grant("sre-dynatrace", "dynatrace", nil, atalayav1.ToolRule{Name: "read", Tools: []string{"query_metrics", "get_problems", "delete_dashboard"}}),
	}, atalayav1.AgentPolicy{Spec: atalayav1.AgentPolicySpec{Tools: &atalayav1.PolicyTools{
		Deny:            []atalayav1.ToolMatch{{Name: "d", Connector: "*", Tools: []string{"delete_dashboard"}}, {Name: "s", Connector: "slack", Tools: []string{"*"}}},
		RequireApproval: []atalayav1.ToolMatch{{Name: "a", Connector: "dynatrace", Tools: []string{"get_problems"}}},
	}}})
	want = []atalayav1.EffectivePermission{{Connector: "dynatrace", Tools: []string{"get_problems", "query_metrics"},
		ApprovalRequired: []string{"get_problems"}, Denied: []string{"delete_dashboard"}, Grants: []string{"sre-dynatrace"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("with a policy:\ngot  %+v\nwant %+v", got, want)
	}
}
