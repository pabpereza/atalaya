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

// Package policy decides tool calls. The ConnectorGrant
// objects are compiled to plain data and a fixed Rego policy, evaluated by an
// embedded OPA, reads them together with the AgentPolicies and their
// PolicyBindings: deny by default, rules by tool and by arguments,
// any matching deny rule wins, and approval when any matching rule asks.
//
// The operator uses the same engine to tell which agents a grant selects, so
// that what the status shows and what the decision service enforces cannot
// drift apart.
package policy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/httpconn"
)

// DefaultApprovalTimeout applies to grants that do not set one.
const DefaultApprovalTimeout = 5 * time.Minute

// Problem is a rule that could not be compiled. Such a rule is left out, so
// it never matches: a mistake in a grant can only take permissions away.
type Problem struct {
	Grant, Rule, Message string
}

func (p Problem) String() string { return fmt.Sprintf("%s/%s: %s", p.Grant, p.Rule, p.Message) }

// Sources are the objects the tool policy is compiled from.
type Sources struct {
	Grants   []atalayav1.ConnectorGrant
	Policies []atalayav1.AgentPolicy
	Bindings []atalayav1.PolicyBinding
}

// Compile turns grants into the data document the Rego policy reads.
func Compile(grants []atalayav1.ConnectorGrant) (map[string]any, []Problem) {
	return CompileAll(Sources{Grants: grants})
}

// CompileAll turns grants, AgentPolicies and PolicyBindings into the data
// document the Rego policy reads. Problems name the grant, or the policy as
// "AgentPolicy/<namespace>/<name>".
func CompileAll(src Sources) (map[string]any, []Problem) {
	grants := src.Grants
	out := map[string]any{}
	var problems []Problem
	for i := range grants {
		g := &grants[i]
		if g.DeletionTimestamp != nil {
			continue // a grant being deleted is already revoked
		}
		timeout := DefaultApprovalTimeout
		if g.Spec.ApprovalTimeout != nil && g.Spec.ApprovalTimeout.Duration > 0 {
			timeout = g.Spec.ApprovalTimeout.Duration
		}
		subjects := []any{}
		for _, s := range g.Spec.Subjects {
			subject := map[string]any{}
			if s.NamespaceSelector != nil {
				subject["namespaceSelector"] = selector(s.NamespaceSelector)
			}
			if s.AgentSelector != nil {
				subject["agentSelector"] = selector(s.AgentSelector)
			}
			if len(subject) == 0 {
				continue // the API refuses a subject without selectors; never "everyone"
			}
			subjects = append(subjects, subject)
		}
		rules := []any{}
		for _, r := range g.Spec.Tools {
			rule, err := compileRule(g.Name, r)
			if err != nil {
				problems = append(problems, Problem{Grant: g.Name, Rule: r.Name, Message: err.Error()})
				continue
			}
			rules = append(rules, rule)
		}
		httpRules := []any{}
		for _, r := range g.Spec.HTTP {
			rule, err := compileHTTPRule(g.Name, r)
			if err != nil {
				problems = append(problems, Problem{Grant: g.Name, Rule: r.Name, Message: err.Error()})
				continue
			}
			httpRules = append(httpRules, rule)
		}
		denyRules := []any{}
		for _, r := range g.Spec.Deny {
			r.Connector = g.Spec.Connector
			rule, err := compileMatch(g.Name, r)
			if err != nil {
				// A deny rule that cannot be read would let through what it
				// was written to stop: the whole grant is left out instead.
				problems = append(problems, Problem{Grant: g.Name, Rule: r.Name, Message: err.Error() + "; the grant is left out until it is fixed"})
				denyRules = nil
				break
			}
			denyRules = append(denyRules, rule)
		}
		if denyRules == nil {
			continue
		}
		out[g.Name] = map[string]any{
			"connector":              g.Spec.Connector,
			"approvalTimeoutSeconds": seconds(timeout),
			"subjects":               subjects,
			"rules":                  rules,
			"httpRules":              httpRules,
			"denyRules":              denyRules,
		}
	}

	policies := map[string]any{}
	for i := range src.Policies {
		p := &src.Policies[i]
		if p.DeletionTimestamp != nil || p.Spec.Tools == nil {
			continue
		}
		id := atalayav1.AgentPolicyID(p.Namespace, p.Name)
		timeout := DefaultApprovalTimeout
		if p.Spec.Tools.ApprovalTimeout != nil && p.Spec.Tools.ApprovalTimeout.Duration > 0 {
			timeout = p.Spec.Tools.ApprovalTimeout.Duration
		}
		deny, approval := []any{}, []any{}
		broken := false
		for _, r := range p.Spec.Tools.Deny {
			rule, err := compileMatch(id, r)
			if err != nil {
				problems = append(problems, Problem{Grant: id, Rule: r.Name, Message: err.Error()})
				broken = true
				continue
			}
			deny = append(deny, rule)
		}
		for _, r := range p.Spec.Tools.RequireApproval {
			rule, err := compileMatch(id, r)
			if err != nil {
				problems = append(problems, Problem{Grant: id, Rule: r.Name, Message: err.Error()})
				broken = true
				continue
			}
			rule["timeoutSeconds"] = seconds(timeout)
			approval = append(approval, rule)
		}
		// A rule of a policy restricts. One that cannot be read must not
		// open what it was meant to close: the policy then denies every call
		// of the agents it is bound to.
		policies[id] = map[string]any{"deny": deny, "approval": approval, "broken": broken}
	}

	bindings := map[string]any{}
	for i := range src.Bindings {
		b := &src.Bindings[i]
		if b.DeletionTimestamp != nil {
			continue
		}
		ns, _ := bindings[b.Namespace].(map[string]any)
		if ns == nil {
			ns = map[string]any{}
			bindings[b.Namespace] = ns
		}
		agents, refs := []any{}, []any{}
		for _, a := range b.Spec.Agents {
			agents = append(agents, a)
		}
		for _, r := range b.Spec.Policies {
			refs = append(refs, r.Name)
		}
		entry := map[string]any{"agents": agents, "policies": refs}
		if b.Spec.AgentSelector != nil {
			if _, err := metav1.LabelSelectorAsSelector(b.Spec.AgentSelector); err == nil {
				entry["agentSelector"] = selector(b.Spec.AgentSelector)
			}
		}
		ns[b.Name] = entry
	}
	sort.Slice(problems, func(i, j int) bool { return problems[i].String() < problems[j].String() })
	return map[string]any{"grants": out, "policies": policies, "bindings": bindings}, problems
}

func seconds(d time.Duration) json.Number {
	return json.Number(fmt.Sprintf("%d", int64(d/time.Second)))
}

// compileMatch turns a deny or approval rule into data. owner is the grant
// name or the policy identifier; the rule is reported as "<owner>/<name>".
func compileMatch(owner string, r atalayav1.ToolMatch) (map[string]any, error) {
	out := map[string]any{"grant": owner, "name": r.Name, "connector": r.Connector}
	if r.Connector == "" {
		return nil, fmt.Errorf("names no connector")
	}
	if len(r.Tools) > 0 {
		rule, err := compileRule(owner, atalayav1.ToolRule{Name: r.Name, Tools: r.Tools, When: r.When})
		if err != nil {
			return nil, err
		}
		out["tools"], out["when"] = rule["tools"], rule["when"]
		return out, nil
	}
	rule, err := compileHTTPRule(owner, atalayav1.HTTPRule{Name: r.Name, Methods: r.Methods, Paths: r.Paths})
	if err != nil {
		return nil, err
	}
	out["methods"], out["patterns"] = rule["methods"], rule["patterns"]
	return out, nil
}

func selector(s *metav1.LabelSelector) map[string]any {
	labels := map[string]any{}
	for k, v := range s.MatchLabels {
		labels[k] = v
	}
	expressions := []any{}
	for _, e := range s.MatchExpressions {
		values := []any{}
		for _, v := range e.Values {
			values = append(values, v)
		}
		expressions = append(expressions, map[string]any{"key": e.Key, "operator": string(e.Operator), "values": values})
	}
	return map[string]any{"matchLabels": labels, "matchExpressions": expressions}
}

func compileRule(grant string, r atalayav1.ToolRule) (map[string]any, error) {
	tools := []any{}
	for _, t := range r.Tools {
		tools = append(tools, t)
	}
	when := []any{}
	for i, c := range r.When {
		condition, err := compileCondition(c)
		if err != nil {
			return nil, fmt.Errorf("when[%d] (%s %s): %w", i, c.Argument, c.Operator, err)
		}
		when = append(when, condition)
	}
	return map[string]any{
		"grant": grant, "name": r.Name, "tools": tools, "when": when, "requireApproval": r.RequireApproval,
	}, nil
}

// compileHTTPRule turns a rule by method and path into data: the path
// patterns become anchored regular expressions ("*" is one segment, a
// trailing "/**" everything below).
func compileHTTPRule(grant string, r atalayav1.HTTPRule) (map[string]any, error) {
	methods, paths, patterns := []any{}, []any{}, []any{}
	for _, m := range r.Methods {
		methods = append(methods, string(m))
	}
	for _, p := range r.Paths {
		expr, err := httpconn.PatternRegexp(p)
		if err != nil {
			return nil, fmt.Errorf("path %q: %w", p, err)
		}
		if _, err := regexp.Compile(expr); err != nil {
			return nil, fmt.Errorf("path %q: %v", p, err)
		}
		paths, patterns = append(paths, p), append(patterns, expr)
	}
	if len(methods) == 0 || len(patterns) == 0 {
		return nil, fmt.Errorf("needs at least one method and one path")
	}
	return map[string]any{
		"grant": grant, "name": r.Name, "methods": methods, "paths": paths, "patterns": patterns, "requireApproval": r.RequireApproval,
	}, nil
}

func compileCondition(c atalayav1.ArgumentCondition) (map[string]any, error) {
	path := []any{}
	for _, part := range strings.Split(c.Argument, ".") {
		if part == "" {
			return nil, fmt.Errorf("empty name in the argument path %q", c.Argument)
		}
		path = append(path, part)
	}
	values := []any{}
	for _, v := range c.Values {
		values = append(values, v)
	}
	out := map[string]any{"path": path, "operator": string(c.Operator), "values": values}
	switch c.Operator {
	case atalayav1.ArgumentIn, atalayav1.ArgumentNotIn, atalayav1.ArgumentHasPrefix:
		if len(c.Values) == 0 {
			return nil, fmt.Errorf("needs at least one value")
		}
	case atalayav1.ArgumentMatches, atalayav1.ArgumentNotMatches:
		if len(c.Values) == 0 {
			return nil, fmt.Errorf("needs at least one regular expression")
		}
		patterns := []any{}
		for _, v := range c.Values {
			// Full match: the expression is anchored here, not by whoever wrote it.
			anchored := `^(?:` + v + `)$`
			if _, err := regexp.Compile(anchored); err != nil {
				return nil, fmt.Errorf("invalid regular expression %q: %v", v, err)
			}
			patterns = append(patterns, anchored)
		}
		out["patterns"] = patterns
	case atalayav1.ArgumentLessOrEqual, atalayav1.ArgumentGreaterOrEqual:
		if len(c.Values) != 1 {
			return nil, fmt.Errorf("needs exactly one value")
		}
		n := json.Number(strings.TrimSpace(c.Values[0]))
		if _, err := n.Float64(); err != nil || !validNumber(string(n)) {
			return nil, fmt.Errorf("%q is not a number", c.Values[0])
		}
		out["number"] = n
	case atalayav1.ArgumentExists, atalayav1.ArgumentDoesNotExist:
		if len(c.Values) != 0 {
			return nil, fmt.Errorf("takes no values")
		}
	default:
		return nil, fmt.Errorf("unknown operator")
	}
	return out, nil
}

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// validNumber accepts only what JSON accepts as a number ("NaN", "0x10" and
// "1_000" parse as Go floats but are not).
func validNumber(s string) bool { return jsonNumber.MatchString(s) }
