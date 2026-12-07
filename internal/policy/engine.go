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
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/storage/inmem"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

//go:embed tools.rego
var toolsRego string

// Action is what to do with a call.
type Action string

const (
	Allow   Action = "allow"
	Deny    Action = "deny"
	Approve Action = "approve" // hold the call until a person decides
)

// Reasons of a policy decision. They are stable: audit events, metrics and
// tests use them.
const (
	ReasonAllowed             = "allowed"
	ReasonNoGrant             = "no-grant"              // no grant gives the agent this connector
	ReasonToolNotAllowed      = "tool-not-allowed"      // the agent has the connector, but no rule names the tool
	ReasonArgumentsNotAllowed = "arguments-not-allowed" // rules name the tool, none accepts these arguments
	ReasonApprovalRequired    = "approval-required"
	ReasonDeniedByRule        = "denied-by-rule" // a deny rule of a grant or of an AgentPolicy matched
	ReasonPolicyInvalid       = "policy-invalid" // a bound AgentPolicy has a rule that cannot be read: everything is denied
)

// DefaultDenyPolicyID identifies the built-in rule behind every denial that
// no grant rule explains.
const DefaultDenyPolicyID = "builtin/default-deny"

// Subject is the agent a decision is about.
type Subject struct {
	Namespace       string
	AgentLabels     map[string]string
	NamespaceLabels map[string]string
}

// Input is one tool call.
type Input struct {
	Subject
	Connector string
	Tool      string
	// Arguments is the JSON object of the call, decoded with json.Number so
	// that numbers keep their exact value.
	Arguments map[string]any
	// HTTP is the request the call stands for, for connectors of type http.
	HTTP *HTTPCall
}

// HTTPCall is a request to an http connector: its method and its canonical
// path under the connector's base URL.
type HTTPCall struct {
	Method, Path string
}

// Visibility is what the grants of an agent say about a connector, whatever
// the call: enough to tell which tools it could ever call.
type Visibility struct {
	// Tools are the names the tool rules cover; "*" means every tool.
	Tools map[string]bool
	// Hidden are the names a deny rule without conditions always refuses;
	// "*" means every tool.
	Hidden map[string]bool
	// HTTP are the rules by method and path.
	HTTP []HTTPVisibility
}

// HTTPVisibility is one rule by method and path.
type HTTPVisibility struct {
	Methods, Paths []string
}

// Decision is the outcome of evaluating one call.
type Decision struct {
	Action Action
	Reason string
	// Grant and Rule name the rule that allowed, denied or holds the call;
	// empty on a default denial. Grant is a ConnectorGrant name or
	// "AgentPolicy/<namespace>/<name>".
	Grant, Rule string
	// ApprovalTimeout is how long to wait for a person (Action == Approve).
	ApprovalTimeout time.Duration
	// Considered lists the rules that name the tool when none accepted the arguments.
	Considered []string
}

// PolicyID is the identifier of the rule behind the decision, as audit events carry it.
func (d Decision) PolicyID() string {
	if d.Grant == "" {
		return DefaultDenyPolicyID
	}
	return d.Grant + "/" + d.Rule
}

// ErrNotLoaded is returned until the first set of grants has been loaded:
// with no policy, nothing is allowed.
var ErrNotLoaded = errors.New("policy not loaded")

type compiled struct {
	decision, access, grants, visibility rego.PreparedEvalQuery
}

// Engine evaluates calls against the last loaded set of grants. It is safe
// for concurrent use; Load swaps the whole policy at once.
type Engine struct {
	current atomic.Pointer[compiled]
}

// Load compiles the grants and replaces the policy in use. Rules that do not
// compile are left out and reported.
func (e *Engine) Load(ctx context.Context, grants []atalayav1.ConnectorGrant) ([]Problem, error) {
	return e.LoadAll(ctx, Sources{Grants: grants})
}

// LoadAll compiles the grants, the AgentPolicies and the PolicyBindings and
// replaces the policy in use.
func (e *Engine) LoadAll(ctx context.Context, src Sources) ([]Problem, error) {
	data, problems := CompileAll(src)
	store := inmem.NewFromObject(data)
	prepare := func(query string) (rego.PreparedEvalQuery, error) {
		return rego.New(rego.Query(query), rego.Module("tools.rego", toolsRego), rego.Store(store)).PrepareForEval(ctx)
	}
	var c compiled
	var err error
	if c.decision, err = prepare("data.atalaya.tools.decision"); err != nil {
		return problems, fmt.Errorf("preparing policy: %w", err)
	}
	if c.access, err = prepare("data.atalaya.tools.connector_access"); err != nil {
		return problems, fmt.Errorf("preparing policy: %w", err)
	}
	if c.grants, err = prepare("data.atalaya.tools.agent_grants"); err != nil {
		return problems, fmt.Errorf("preparing policy: %w", err)
	}
	if c.visibility, err = prepare("data.atalaya.tools.visibility"); err != nil {
		return problems, fmt.Errorf("preparing policy: %w", err)
	}
	e.current.Store(&c)
	return problems, nil
}

func labels(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (s Subject) input() map[string]any {
	return map[string]any{
		"agent":     map[string]any{"namespace": s.Namespace, "labels": labels(s.AgentLabels)},
		"namespace": map[string]any{"labels": labels(s.NamespaceLabels)},
	}
}

func eval(ctx context.Context, q rego.PreparedEvalQuery, input map[string]any) (any, bool, error) {
	rs, err := q.Eval(ctx, rego.EvalInput(input))
	if err != nil {
		return nil, false, err
	}
	if len(rs) == 0 || len(rs[0].Expressions) == 0 {
		return nil, false, nil // undefined
	}
	return rs[0].Expressions[0].Value, true, nil
}

// Evaluate decides one tool call. On error the caller must deny.
func (e *Engine) Evaluate(ctx context.Context, in Input) (Decision, error) {
	c := e.current.Load()
	if c == nil {
		return Decision{Action: Deny}, ErrNotLoaded
	}
	input := in.Subject.input()
	input["connector"] = in.Connector
	input["tool"] = in.Tool
	arguments := in.Arguments
	if arguments == nil {
		arguments = map[string]any{}
	}
	input["arguments"] = arguments
	if in.HTTP != nil {
		input["http"] = map[string]any{"method": in.HTTP.Method, "path": in.HTTP.Path}
	}

	value, defined, err := eval(ctx, c.decision, input)
	if err != nil {
		return Decision{Action: Deny}, err
	}
	out, ok := value.(map[string]any)
	if !defined || !ok {
		return Decision{Action: Deny}, fmt.Errorf("policy returned no decision")
	}
	d := Decision{Action: Action(str(out["action"])), Reason: str(out["reason"])}
	if rule, ok := out["rule"].(map[string]any); ok {
		d.Grant, d.Rule = str(rule["grant"]), str(rule["name"])
	}
	if list, ok := out["considered"].([]any); ok {
		for _, id := range list {
			d.Considered = append(d.Considered, str(id))
		}
	}
	switch d.Action {
	case Allow:
		if d.Grant == "" {
			return Decision{Action: Deny}, fmt.Errorf("policy allowed a call without naming a rule")
		}
	case Approve:
		seconds, _ := out["timeoutSeconds"].(json.Number)
		n, err := seconds.Int64()
		if err != nil || n <= 0 || d.Grant == "" {
			return Decision{Action: Deny}, fmt.Errorf("policy asked for approval without a rule or a timeout")
		}
		d.ApprovalTimeout = time.Duration(n) * time.Second
	case Deny:
	default:
		return Decision{Action: Deny}, fmt.Errorf("policy returned an unknown action %q", d.Action)
	}
	return d, nil
}

// HasAccess tells whether any grant gives the agent the connector, whatever
// the tool: enough to open a session with it and list its tools.
func (e *Engine) HasAccess(ctx context.Context, s Subject, connector string) (bool, error) {
	c := e.current.Load()
	if c == nil {
		return false, ErrNotLoaded
	}
	input := s.input()
	input["connector"] = connector
	value, defined, err := eval(ctx, c.access, input)
	if err != nil || !defined {
		return false, err
	}
	allowed, _ := value.(bool)
	return allowed, nil
}

// Visible tells what the agent's grants cover on a connector.
func (e *Engine) Visible(ctx context.Context, s Subject, connector string) (Visibility, error) {
	v := Visibility{Tools: map[string]bool{}, Hidden: map[string]bool{}}
	c := e.current.Load()
	if c == nil {
		return v, ErrNotLoaded
	}
	input := s.input()
	input["connector"] = connector
	value, defined, err := eval(ctx, c.visibility, input)
	if err != nil || !defined {
		return v, err
	}
	out, _ := value.(map[string]any)
	if tools, ok := out["tools"].([]any); ok {
		for _, t := range tools {
			v.Tools[str(t)] = true
		}
	}
	if tools, ok := out["hidden"].([]any); ok {
		for _, t := range tools {
			v.Hidden[str(t)] = true
		}
	}
	if rules, ok := out["http"].([]any); ok {
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			var h HTTPVisibility
			if list, ok := rule["methods"].([]any); ok {
				for _, m := range list {
					h.Methods = append(h.Methods, str(m))
				}
			}
			if list, ok := rule["paths"].([]any); ok {
				for _, p := range list {
					h.Paths = append(h.Paths, str(p))
				}
			}
			v.HTTP = append(v.HTTP, h)
		}
	}
	return v, nil
}

// GrantsOf lists the grants that select the agent, sorted by name.
func (e *Engine) GrantsOf(ctx context.Context, s Subject) ([]string, error) {
	c := e.current.Load()
	if c == nil {
		return nil, ErrNotLoaded
	}
	value, defined, err := eval(ctx, c.grants, s.input())
	if err != nil || !defined {
		return nil, err
	}
	list, _ := value.([]any)
	names := make([]string, 0, len(list))
	for _, v := range list {
		names = append(names, str(v))
	}
	sort.Strings(names)
	return names, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
