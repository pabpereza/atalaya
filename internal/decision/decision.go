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

// Package decision is the policy decision point for tool calls.
// For every call a gateway forwards it identifies the session behind the
// token, evaluates the grants, holds the call if a person must approve it
// and records the outcome before answering.
//
// It fails closed: an unknown caller, a policy that is not loaded, an audit
// record that cannot be written, or any error at all, denies the call.
//
// The package knows nothing about the gateway in front of it; an adapter
// (internal/gateway/agentgateway/extmcp) turns the gateway's protocol into a Call.
package decision

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/approval"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/httpconn"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/policy"
	"github.com/pabpereza/atalaya/internal/secrets"
)

// MethodToolsCall is the JSON-RPC method that runs a tool. Every other
// method (opening a session, listing tools) only needs access to the connector.
const MethodToolsCall = "tools/call"

// Reasons the service adds to those of the identity and policy packages.
const (
	ReasonNotReady          = "pdp-not-ready"      // the caches are not in sync yet
	ReasonPolicyUnavailable = "policy-unavailable" // the policy could not be evaluated
	ReasonAuditUnavailable  = "audit-unavailable"  // the decision could not be recorded
	ReasonBadRequest        = "bad-request"        // the call cannot be parsed safely
	ReasonConnectorUnknown  = "connector-unknown"  // no such Connector
	// ReasonMethodNotAllowed: grants cover tools; the connector's resources
	// and prompts are not offered to agents.
	ReasonMethodNotAllowed  = "method-not-allowed"
	ReasonApproved          = "approved"
	ReasonApprovalRejected  = "approval-rejected"
	ReasonApprovalExpired   = "approval-expired"
	ReasonApprovalCancelled = "approval-cancelled"
	// ReasonApprovalUnavailable: the approval could not be requested.
	ReasonApprovalUnavailable = "approval-unavailable"
)

// PolicyConnectorAccess is the built-in rule behind calls that are not tool
// calls: any grant on the connector lets the agent open a session with it.
const PolicyConnectorAccess = "builtin/connector-access"

// Call is one request on its way to a connector.
type Call struct {
	// Connector the gateway is routing the call to.
	Connector string
	// Method is the JSON-RPC method; Params its raw parameters.
	Method string
	Params []byte
	// Token is the pod the gateway's verified token was issued to.
	Token identity.PodRef
}

// Verdict is the answer for the gateway.
type Verdict struct {
	Allow bool
	// Reason is a stable code; Message is written for the agent to read.
	Reason, Message string
	// Caller is who the call is from, as far as it could be resolved, and
	// PolicyID the rule behind the verdict. On an allowed call the gateway
	// hands both to the platform's own connectors.
	Caller   identity.Caller
	PolicyID string
	// Internal tells whether the connector is served by one of the platform's
	// own components (ssh, http). Only those are told who the caller is: a
	// remote MCP server has no business knowing sessions and namespaces.
	Internal bool
}

// Approver holds calls that need a person. *approval.Manager implements it.
type Approver interface {
	Request(ctx context.Context, req approval.Request) (*approval.Handle, error)
}

// Service decides calls. Every field but Metrics and Log is required.
type Service struct {
	// Ready reports whether the caches behind the other fields are in sync.
	Ready func() bool
	// Identify resolves the session behind a verified token.
	Identify func(ctx context.Context, ref identity.PodRef) (identity.Caller, error)
	// Connector returns a Connector by name, and NamespaceLabels the labels
	// of a namespace; both read from a cache.
	Connector       func(ctx context.Context, name string) (*atalayav1.Connector, error)
	NamespaceLabels func(ctx context.Context, namespace string) (map[string]string, error)
	// Provider returns a ModelProvider by name, from a cache. Only model
	// calls need it, and Budgets, which keeps their accounts.
	Provider func(ctx context.Context, name string) (*atalayav1.ModelProvider, error)
	Budgets  Budgets
	// AgentModel returns the model an Agent declares (nil: none), and
	// AgentOfPod what is known of a pod that may no longer be a session's;
	// both read from a cache and serve model calls only.
	AgentModel   func(ctx context.Context, namespace, agent string) (*atalayav1.ModelRef, error)
	AgentOfPod   func(ctx context.Context, namespace, pod, uid string) identity.Caller
	ModelMetrics *ModelMetrics
	modelCallers modelCallers
	Policy       *policy.Engine
	Approvals    Approver
	Audit        audit.Sink
	// MaxApprovalWait caps the timeout of the grants: the gateway gives up on
	// a held call at some point, and an approval nobody waits for is misleading.
	MaxApprovalWait time.Duration
	// AuditArguments writes the arguments of each call to the audit trail,
	// not only their hash.
	AuditArguments bool
	Metrics        *Metrics
	Log            *slog.Logger
}

// Metrics of the decision service.
type Metrics struct {
	Decisions    *prometheus.CounterVec
	Duration     *prometheus.HistogramVec
	Evaluation   prometheus.Histogram
	Identity     prometheus.Histogram
	ApprovalWait *prometheus.HistogramVec
}

// NewMetrics registers the metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	fast := []float64{.00005, .0001, .00025, .0005, .001, .0025, .005, .01, .05, .1, .5, 1}
	m := &Metrics{
		Decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_pdp_decisions_total", Help: "Decisions on calls to connectors, by agent, connector, verdict and reason.",
		}, []string{"namespace", "agent", "connector", "decision", "reason"}),
		Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "atalaya_pdp_decision_duration_seconds", Help: "Time to decide on a call, without the wait for a person.",
			Buckets: fast,
		}, []string{"decision"}),
		Evaluation: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "atalaya_pdp_evaluation_duration_seconds", Help: "Time to evaluate the policy for one call.",
			Buckets: fast,
		}),
		Identity: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "atalaya_pdp_identity_duration_seconds", Help: "Time to resolve the session behind a token.",
			Buckets: fast,
		}),
		ApprovalWait: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "atalaya_pdp_approval_wait_seconds", Help: "How long held calls waited, by outcome.",
			Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800},
		}, []string{"outcome"}),
	}
	reg.MustRegister(m.Decisions, m.Duration, m.Evaluation, m.Identity, m.ApprovalWait)
	return m
}

// call is one Call on its way through the checks.
type call struct {
	Call
	started time.Time
	// waited is the time spent waiting for a person, which is not decision time.
	waited time.Duration
	caller identity.Caller
	event  audit.Event
	// internal: the connector is one of the platform's own (ssh, http).
	internal bool
}

func (s *Service) deny(ctx context.Context, c *call, reason, format string, args ...any) Verdict {
	return s.finish(ctx, c, false, reason, fmt.Sprintf(format, args...))
}

// finish records the decision and only then returns it. If it cannot be
// recorded, the call is denied whatever the decision was.
func (s *Service) finish(ctx context.Context, c *call, allow bool, reason, message string) Verdict {
	e := c.event
	e.Kind, e.Reason, e.Message = audit.KindDecision, reason, message
	e.Decision = audit.Deny
	if allow {
		e.Decision = audit.Allow
	}
	if e.PolicyID == "" {
		e.PolicyID = policy.DefaultDenyPolicyID
	}
	e.Namespace, e.Pod, e.Agent, e.Session = c.caller.Namespace, c.caller.Pod, c.caller.Agent, c.caller.Session
	e.ApprovalWait = c.waited
	e.Duration = time.Since(c.started) - c.waited
	// The record must be written even if the caller is gone.
	if err := s.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
		if s.Log != nil {
			s.Log.Error("audit record failed: denying", "error", err.Error(), "decision", e.Decision, "reason", e.Reason)
		}
		allow, reason, message = false, ReasonAuditUnavailable, "the decision could not be recorded"
		e.Decision = audit.Deny
	}
	if s.Metrics != nil {
		s.Metrics.Decisions.WithLabelValues(e.Namespace, e.Agent, e.Connector, e.Decision, reason).Inc()
		s.Metrics.Duration.WithLabelValues(e.Decision).Observe(e.Duration.Seconds())
	}
	return Verdict{Allow: allow, Reason: reason, Message: message, Caller: c.caller, PolicyID: e.PolicyID, Internal: c.internal}
}

// Decide answers one call. It never returns an error: every failure is a denial.
func (s *Service) Decide(ctx context.Context, in Call) Verdict {
	c := &call{Call: in, started: time.Now()}
	c.event = audit.Event{Time: c.started, Connector: in.Connector, Method: in.Method}
	c.caller = identity.Caller{Namespace: in.Token.Namespace, Pod: in.Token.Name}

	if s.Ready == nil || !s.Ready() {
		return s.deny(ctx, c, ReasonNotReady, "the decision service is starting")
	}

	// Who is calling.
	caller, err := s.Identify(ctx, in.Token)
	c.event.Identity = time.Since(c.started)
	if s.Metrics != nil {
		s.Metrics.Identity.Observe(c.event.Identity.Seconds())
	}
	c.caller = caller
	if err != nil {
		var ierr *identity.Error
		if errors.As(err, &ierr) {
			return s.deny(ctx, c, ierr.Reason, "%s", ierr.Detail)
		}
		return s.deny(ctx, c, identity.ReasonUnknownCaller, "%v", err)
	}

	// What it is calling.
	if in.Connector == "" {
		return s.deny(ctx, c, ReasonConnectorUnknown, "the call names no connector")
	}
	connector, err := s.Connector(ctx, in.Connector)
	if err != nil || connector.DeletionTimestamp != nil {
		return s.deny(ctx, c, ReasonConnectorUnknown, "connector %s does not exist", in.Connector)
	}
	c.internal = connector.Spec.Type == atalayav1.ConnectorSSH || connector.Spec.Type == atalayav1.ConnectorHTTP
	namespaceLabels, err := s.NamespaceLabels(ctx, caller.Namespace)
	if err != nil {
		return s.deny(ctx, c, ReasonPolicyUnavailable, "namespace %s: %v", caller.Namespace, err)
	}
	subject := policy.Subject{Namespace: caller.Namespace, AgentLabels: caller.AgentLabels, NamespaceLabels: namespaceLabels}

	if in.Method != MethodToolsCall {
		return s.decideAccess(ctx, c, subject)
	}

	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(in.Params, &params); err != nil || params.Name == "" {
		return s.deny(ctx, c, ReasonBadRequest, "the call does not name a tool")
	}
	c.event.Tool = params.Name
	arguments, err := policy.ParseArguments(params.Arguments)
	if err != nil {
		return s.deny(ctx, c, ReasonBadRequest, "arguments refused: %v", err)
	}
	canonical := canonicalArguments(params.Arguments)
	sum := sha256.Sum256([]byte(canonical))
	c.event.ArgumentsSHA256 = hex.EncodeToString(sum[:])
	if s.AuditArguments {
		c.event.Arguments = canonical
	}

	// A call to an http connector stands for a request: the grants judge its
	// method and its path, worked out here exactly as the connector will.
	input := policy.Input{Subject: subject, Connector: in.Connector, Tool: params.Name, Arguments: arguments}
	if connector.Spec.Type == atalayav1.ConnectorHTTP && connector.Spec.HTTP != nil {
		request, err := httpconn.Resolve(connector.Spec.HTTP, params.Name, arguments)
		if err != nil {
			var refusal *httpconn.Refusal
			if errors.As(err, &refusal) {
				return s.deny(ctx, c, ReasonBadRequest, "%s: %s", refusal.Reason, refusal.Message)
			}
			return s.deny(ctx, c, ReasonBadRequest, "%v", err)
		}
		input.HTTP = &policy.HTTPCall{Method: request.Method, Path: request.Path}
		c.event.Attributes = map[string]any{"http.request.method": request.Method, "url.path": request.Path}
	}

	evalStart := time.Now()
	d, err := s.Policy.Evaluate(ctx, input)
	c.event.Evaluation = time.Since(evalStart)
	if s.Metrics != nil {
		s.Metrics.Evaluation.Observe(c.event.Evaluation.Seconds())
	}
	if err != nil {
		return s.deny(ctx, c, ReasonPolicyUnavailable, "the policy could not be evaluated")
	}
	c.event.PolicyID = d.PolicyID()

	switch d.Action {
	case policy.Allow:
		c.event.CredentialRef = credentialRef(connector)
		return s.finish(ctx, c, true, policy.ReasonAllowed, "allowed by rule "+d.PolicyID())
	case policy.Approve:
		return s.hold(ctx, c, d, connector, canonical)
	}
	switch d.Reason {
	case policy.ReasonNoGrant:
		return s.deny(ctx, c, d.Reason, "agent %s has no grant for connector %s", caller.Agent, in.Connector)
	case policy.ReasonToolNotAllowed:
		if input.HTTP != nil {
			return s.deny(ctx, c, d.Reason, "no grant of agent %s allows %s requests (tool %s) on connector %s", caller.Agent, input.HTTP.Method, params.Name, in.Connector)
		}
		return s.deny(ctx, c, d.Reason, "no grant of agent %s allows tool %s of connector %s", caller.Agent, params.Name, in.Connector)
	case policy.ReasonArgumentsNotAllowed:
		if input.HTTP != nil {
			return s.deny(ctx, c, d.Reason, "%s %s is not allowed (rules considered: %s)", input.HTTP.Method, input.HTTP.Path, strings.Join(d.Considered, ", "))
		}
		return s.deny(ctx, c, d.Reason, "tool %s is not allowed with these arguments (rules considered: %s)", params.Name, strings.Join(d.Considered, ", "))
	case policy.ReasonDeniedByRule:
		return s.deny(ctx, c, d.Reason, "denied by rule %s, whatever any grant allows", d.PolicyID())
	case policy.ReasonPolicyInvalid:
		return s.deny(ctx, c, d.Reason, "%s has a rule that cannot be read: every tool call of the agent is denied until it is fixed", d.Grant)
	}
	return s.deny(ctx, c, d.Reason, "denied by policy")
}

// sessionMethod tells whether a method is part of holding a session with a
// connector and finding out its tools. Grants say nothing about anything
// else an MCP server may offer (resources, prompts, completions), so nothing
// else is allowed: default deny.
func sessionMethod(method string) bool {
	switch method {
	case "initialize", "ping", "tools/list", "server/discover":
		return true
	}
	return strings.HasPrefix(method, "notifications/")
}

// decideAccess handles everything that is not a tool call.
func (s *Service) decideAccess(ctx context.Context, c *call, subject policy.Subject) Verdict {
	if !sessionMethod(c.Method) {
		return s.deny(ctx, c, ReasonMethodNotAllowed, "method %s is not offered to agents: grants only cover tools", c.Method)
	}
	evalStart := time.Now()
	ok, err := s.Policy.HasAccess(ctx, subject, c.Connector)
	c.event.Evaluation = time.Since(evalStart)
	if s.Metrics != nil {
		s.Metrics.Evaluation.Observe(c.event.Evaluation.Seconds())
	}
	if err != nil {
		return s.deny(ctx, c, ReasonPolicyUnavailable, "the policy could not be evaluated")
	}
	if !ok {
		return s.deny(ctx, c, policy.ReasonNoGrant, "agent %s has no grant for connector %s", c.caller.Agent, c.Connector)
	}
	c.event.PolicyID = PolicyConnectorAccess
	return s.finish(ctx, c, true, policy.ReasonAllowed, "the agent has a grant for the connector")
}

// hold waits for a person to decide on the call.
func (s *Service) hold(ctx context.Context, c *call, d policy.Decision, connector *atalayav1.Connector, arguments string) Verdict {
	timeout := d.ApprovalTimeout
	if s.MaxApprovalWait > 0 && timeout > s.MaxApprovalWait {
		timeout = s.MaxApprovalWait
	}
	handle, err := s.Approvals.Request(ctx, approval.Request{
		Namespace: c.caller.Namespace, Session: c.caller.Session, Agent: c.caller.Agent,
		Connector: c.Connector, Tool: c.event.Tool, Arguments: arguments,
		Rule: atalayav1.ApprovalRule{Grant: d.Grant, Name: d.Rule}, Timeout: timeout,
	})
	if err != nil {
		if s.Log != nil {
			s.Log.Error("requesting approval", "error", err.Error())
		}
		return s.deny(ctx, c, ReasonApprovalUnavailable, "rule %s requires approval, and it could not be requested", d.PolicyID())
	}
	c.event.Approval = handle.Name

	// The request is on record before the wait starts.
	requested := c.event
	requested.Kind, requested.Decision, requested.Reason = audit.KindApprovalRequested, audit.Pending, policy.ReasonApprovalRequired
	requested.Message = fmt.Sprintf("waiting for approval %s until %s", handle.Name, handle.ExpiresAt.UTC().Format(time.RFC3339))
	requested.Namespace, requested.Pod, requested.Agent, requested.Session = c.caller.Namespace, c.caller.Pod, c.caller.Agent, c.caller.Session
	requested.Duration = time.Since(c.started)
	recordErr := s.Audit.Record(context.WithoutCancel(ctx), requested)

	waitCtx := ctx
	if recordErr != nil {
		// Without a record nobody should be asked: stop the wait at once,
		// which also removes the request.
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		waitCtx = cancelled
	}
	result := handle.Wait(waitCtx)
	c.waited = result.Waited
	if s.Metrics != nil {
		s.Metrics.ApprovalWait.WithLabelValues(string(result.Outcome)).Observe(result.Waited.Seconds())
	}
	if recordErr != nil {
		return s.deny(ctx, c, ReasonAuditUnavailable, "the approval request could not be recorded")
	}

	switch result.Outcome {
	case approval.Approved:
		// Minutes may have passed: the session must still be there.
		caller, err := s.Identify(ctx, c.Token)
		if err != nil || caller.Session != c.caller.Session {
			return s.deny(ctx, c, identity.ReasonSessionNotActive, "approved, but the session is no longer active")
		}
		c.event.CredentialRef = credentialRef(connector)
		return s.finish(ctx, c, true, ReasonApproved, "approved by a person (approval "+handle.Name+")"+comment(result.Comment))
	case approval.Rejected:
		return s.deny(ctx, c, ReasonApprovalRejected, "rejected by a person (approval %s)%s", handle.Name, comment(result.Comment))
	case approval.Expired:
		return s.deny(ctx, c, ReasonApprovalExpired, "nobody approved the call in %s (approval %s)", timeout, handle.Name)
	}
	return s.deny(ctx, c, ReasonApprovalCancelled, "the approval was withdrawn (approval %s): %s", handle.Name, result.Comment)
}

func comment(text string) string {
	if text == "" {
		return ""
	}
	return ": " + text
}

// canonicalArguments is the arguments as one compact JSON object: what the
// approver reads and what the audit hash covers.
func canonicalArguments(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "{}"
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(trimmed)); err != nil {
		return trimmed
	}
	return buf.String()
}

// credentialRef names the credential an allowed call to the connector will
// use, for the audit trail: the one the gateway adds, or the one the
// platform's own connector reads (the SSH certificate authority, the
// credential of the HTTP API).
func credentialRef(c *atalayav1.Connector) string {
	switch {
	case c.Spec.MCP != nil && c.Spec.MCP.Auth != nil:
		return secrets.Describe(c.Spec.MCP.Auth.SecretRef)
	case c.Spec.HTTP != nil && c.Spec.HTTP.Auth != nil:
		return secrets.Describe(c.Spec.HTTP.Auth.SecretRef)
	case c.Spec.SSH != nil:
		return secrets.Describe(c.Spec.SSH.Auth.SecretRef)
	}
	return ""
}
