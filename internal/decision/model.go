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
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/budget"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/policy"
	"github.com/pabpereza/atalaya/internal/secrets"
)

// Reasons of the decisions on model calls.
const (
	ReasonProviderUnknown     = "provider-unknown"      // no such ModelProvider
	ReasonProviderNotDeclared = "provider-not-declared" // the agent's spec.model names another provider, or none
	ReasonModelNotAllowed     = "model-not-allowed"     // the provider does not list the model
	ReasonBudgetExceeded      = "budget-exceeded"       // a budget of the agent is exhausted for this period
)

// Built-in rules behind the decisions on model calls.
const (
	PolicyModelAccess = "builtin/model-access"
	// A budget is identified as "budget/<namespace>/<name>".
	policyBudgetPrefix = "budget/"
)

// ActionModelCall is the audit action of a decision on a model call.
const ActionModelCall = "model.call"

// MethodModelCall stands in the audit trail where the JSON-RPC method of a
// tool call would be.
const MethodModelCall = "model/call"

// ModelCall is one request on its way to a model provider.
type ModelCall struct {
	// Provider is the ModelProvider of the route the gateway is serving.
	Provider string
	// Body of the request, which names the model.
	Body []byte
	// Token is the pod the gateway's verified token was issued to.
	Token identity.PodRef
}

// ModelUsage is what a finished model call used, as the gateway reports it.
type ModelUsage struct {
	Provider, Model           string
	Namespace, Pod, PodUID    string
	InputTokens, OutputTokens int64
}

// Budgets keeps the accounts of the Budget objects. *budget.Ledger implements it.
type Budgets interface {
	Check(ctx context.Context, namespace, agent string, agentLabels map[string]string) (*budget.Verdict, error)
	Add(ctx context.Context, namespace, agent string, agentLabels map[string]string, u budget.Usage) error
}

// ModelMetrics are the metrics of model calls: the Usage view of the consoles
// is built on the two counters.
type ModelMetrics struct {
	Decisions *prometheus.CounterVec
	Tokens    *prometheus.CounterVec
	Cost      *prometheus.CounterVec
}

// NewModelMetrics registers the metrics.
func NewModelMetrics(reg prometheus.Registerer) *ModelMetrics {
	m := &ModelMetrics{
		Decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_llm_decisions_total", Help: "Decisions on model calls, by agent, provider, verdict and reason.",
		}, []string{"namespace", "agent", "provider", "decision", "reason"}),
		Tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_llm_tokens_total", Help: "Tokens used by model calls, as the providers counted them, by agent, provider, model and direction (input, output).",
		}, []string{"namespace", "agent", "provider", "model", "direction"}),
		Cost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_llm_cost_eur_total", Help: "Cost in euros of the tokens used by model calls, at the prices of the ModelProviders.",
		}, []string{"namespace", "agent", "provider", "model"}),
	}
	reg.MustRegister(m.Decisions, m.Tokens, m.Cost)
	return m
}

// modelCallers remembers who made the model calls that were allowed, by pod:
// a usage report arrives when the call ends, and by then the session may
// have ended too. The tokens are still the agent's.
type modelCallers struct {
	mu      sync.Mutex
	callers map[string]rememberedCaller
}

type rememberedCaller struct {
	caller identity.Caller
	at     time.Time
}

const rememberCallers = 2 * time.Hour

func (m *modelCallers) remember(podUID string, c identity.Caller) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.callers == nil {
		m.callers = map[string]rememberedCaller{}
	}
	now := time.Now()
	if len(m.callers) > 4096 {
		for uid, r := range m.callers {
			if now.Sub(r.at) > rememberCallers {
				delete(m.callers, uid)
			}
		}
	}
	m.callers[podUID] = rememberedCaller{caller: c, at: now}
}

func (m *modelCallers) recall(podUID string) (identity.Caller, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.callers[podUID]
	return r.caller, ok && time.Since(r.at) <= rememberCallers
}

// modelOf reads the model a request asks for. The body is parsed strictly
// (no duplicate keys): the model that is judged must be the one the provider reads.
func modelOf(body []byte) (string, error) {
	fields, err := policy.ParseArguments(body)
	if err != nil {
		return "", err
	}
	model, ok := fields["model"].(string)
	if !ok || model == "" {
		return "", errors.New("the request names no model")
	}
	return model, nil
}

// DecideModel answers one model call: the session must be active, the agent
// must declare the provider, the model must be one the provider lists, and
// no budget of the agent may be exhausted. Like Decide, it never fails open
// and it records the decision before it returns it.
func (s *Service) DecideModel(ctx context.Context, in ModelCall) Verdict {
	c := &call{started: time.Now()}
	c.Token = in.Token
	c.event = audit.Event{Time: c.started, Method: MethodModelCall, Action: ActionModelCall, PolicyID: PolicyModelAccess,
		Attributes: map[string]any{"gen_ai.provider.name": in.Provider}}
	c.caller = identity.Caller{Namespace: in.Token.Namespace, Pod: in.Token.Name}
	deny := func(reason, format string, args ...any) Verdict {
		return s.finishModel(ctx, c, in.Provider, false, reason, fmt.Sprintf(format, args...))
	}

	if s.Ready == nil || !s.Ready() {
		return deny(ReasonNotReady, "the decision service is starting")
	}
	caller, err := s.Identify(ctx, in.Token)
	c.event.Identity = time.Since(c.started)
	c.caller = caller
	if err != nil {
		var ierr *identity.Error
		if errors.As(err, &ierr) {
			return deny(ierr.Reason, "%s", ierr.Detail)
		}
		return deny(identity.ReasonUnknownCaller, "%v", err)
	}
	if s.Provider == nil || s.Budgets == nil || s.AgentModel == nil {
		return deny(ReasonPolicyUnavailable, "model calls are not configured in the decision service")
	}
	provider, err := s.Provider(ctx, in.Provider)
	if in.Provider == "" || err != nil || provider.DeletionTimestamp != nil {
		return deny(ReasonProviderUnknown, "model provider %s does not exist", in.Provider)
	}
	// The gateway only routes the agents that declare the provider; checked
	// again here, against the Agent as it is now.
	declared, err := s.AgentModel(ctx, caller.Namespace, caller.Agent)
	if err != nil {
		return deny(identity.ReasonAgentNotFound, "agent %s/%s: %v", caller.Namespace, caller.Agent, err)
	}
	if declared == nil || declared.Provider != in.Provider {
		return deny(ReasonProviderNotDeclared, "agent %s does not declare model provider %s", caller.Agent, in.Provider)
	}

	model, err := modelOf(in.Body)
	if err != nil {
		return deny(ReasonBadRequest, "request refused: %v", err)
	}
	c.event.Attributes["gen_ai.request.model"] = model
	listed := false
	for _, m := range provider.Spec.Models {
		listed = listed || m.Name == model
	}
	if !listed {
		return deny(ReasonModelNotAllowed, "model %q is not one of the models of provider %s", clipText(model), in.Provider)
	}

	stopped, err := s.Budgets.Check(ctx, caller.Namespace, caller.Agent, caller.AgentLabels)
	if err != nil {
		return deny(ReasonPolicyUnavailable, "the budgets could not be read")
	}
	if stopped != nil {
		c.event.PolicyID = policyBudgetPrefix + caller.Namespace + "/" + stopped.Budget
		return deny(ReasonBudgetExceeded, "budget %s is exhausted (%s limit reached: %d tokens, %s EUR used); it starts again at %s",
			stopped.Budget, stopped.Limit, stopped.Usage.Tokens, budget.FormatEUR(stopped.Usage.CostNano), stopped.Until.Format(time.RFC3339))
	}

	if provider.Spec.Auth != nil {
		c.event.CredentialRef = secrets.Describe(provider.Spec.Auth.SecretRef)
	}
	s.modelCallers.remember(in.Token.UID, caller)
	return s.finishModel(ctx, c, in.Provider, true, policy.ReasonAllowed, "model "+model+" of provider "+in.Provider)
}

// finishModel records the decision on a model call and returns it.
func (s *Service) finishModel(ctx context.Context, c *call, provider string, allow bool, reason, message string) Verdict {
	e := c.event
	e.Kind, e.Reason, e.Message = audit.KindDecision, reason, message
	e.Decision = audit.Deny
	if allow {
		e.Decision = audit.Allow
	}
	e.Namespace, e.Pod, e.Agent, e.Session = c.caller.Namespace, c.caller.Pod, c.caller.Agent, c.caller.Session
	e.Duration = time.Since(c.started)
	if err := s.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
		if s.Log != nil {
			s.Log.Error("audit record failed: denying", "error", err.Error(), "decision", e.Decision, "reason", e.Reason)
		}
		allow, reason, message = false, ReasonAuditUnavailable, "the decision could not be recorded"
		e.Decision = audit.Deny
	}
	if s.ModelMetrics != nil {
		s.ModelMetrics.Decisions.WithLabelValues(e.Namespace, e.Agent, provider, e.Decision, reason).Inc()
	}
	return Verdict{Allow: allow, Reason: reason, Message: message, Caller: c.caller, PolicyID: e.PolicyID}
}

// RecordUsage charges what a finished model call used to the budgets of its
// agent, at the prices of the provider, and records it.
func (s *Service) RecordUsage(ctx context.Context, u ModelUsage) {
	if u.InputTokens <= 0 && u.OutputTokens <= 0 {
		return
	}
	caller, known := s.modelCallers.recall(u.PodUID)
	if !known {
		// Not a call this process allowed (it restarted meanwhile, or another
		// replica did): resolve the pod as far as it goes. A pod that is
		// gone leaves usage nobody can be charged for; it is still recorded.
		caller = identity.Caller{Namespace: u.Namespace, Pod: u.Pod}
		if s.AgentOfPod != nil {
			caller = s.AgentOfPod(ctx, u.Namespace, u.Pod, u.PodUID)
		}
	}
	var price *atalayav1.TokenPrice
	if s.Provider != nil {
		if provider, err := s.Provider(ctx, u.Provider); err == nil {
			for i := range provider.Spec.Models {
				if provider.Spec.Models[i].Name == u.Model {
					price = provider.Spec.Models[i].PriceEURPerMTokens
				}
			}
		}
	}
	cost := budget.Cost(price, u.InputTokens, u.OutputTokens)
	used := budget.Usage{Tokens: max(u.InputTokens, 0) + max(u.OutputTokens, 0), CostNano: cost}

	message := fmt.Sprintf("model %s of provider %s: %d input and %d output tokens, %s EUR", u.Model, u.Provider, u.InputTokens, u.OutputTokens, budget.FormatEUR(cost))
	if caller.Agent != "" && s.Budgets != nil {
		if err := s.Budgets.Add(ctx, caller.Namespace, caller.Agent, caller.AgentLabels, used); err != nil {
			message += "; NOT charged to the budgets: " + err.Error()
			if s.Log != nil {
				s.Log.Error("charging usage to the budgets", "error", err.Error(), "namespace", caller.Namespace, "agent", caller.Agent)
			}
		}
	} else if caller.Agent == "" {
		message += "; the agent could not be identified, so no budget was charged"
	}
	if s.ModelMetrics != nil {
		s.ModelMetrics.Tokens.WithLabelValues(caller.Namespace, caller.Agent, u.Provider, u.Model, "input").Add(float64(max(u.InputTokens, 0)))
		s.ModelMetrics.Tokens.WithLabelValues(caller.Namespace, caller.Agent, u.Provider, u.Model, "output").Add(float64(max(u.OutputTokens, 0)))
		s.ModelMetrics.Cost.WithLabelValues(caller.Namespace, caller.Agent, u.Provider, u.Model).Add(float64(cost) / 1e9)
	}
	namespace, pod := caller.Namespace, caller.Pod
	if namespace == "" {
		namespace, pod = u.Namespace, u.Pod
	}
	err := s.Audit.Record(context.WithoutCancel(ctx), audit.Event{
		Time: time.Now(), Kind: audit.KindUsage, Method: MethodModelCall, PolicyID: PolicyModelAccess,
		Namespace: namespace, Pod: pod, Agent: caller.Agent, Session: caller.Session, Message: message,
		Attributes: map[string]any{
			"gen_ai.provider.name": u.Provider, "gen_ai.request.model": u.Model,
			"gen_ai.usage.input_tokens": u.InputTokens, "gen_ai.usage.output_tokens": u.OutputTokens,
			"cost.eur": budget.FormatEUR(cost),
		},
	})
	if err != nil && s.Log != nil {
		s.Log.Error("audit record of model usage failed", "error", err.Error())
	}
}

func clipText(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}
