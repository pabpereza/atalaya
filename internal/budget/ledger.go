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

package budget

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Reason of the Ready condition of a Budget.
const ReasonEnforced = "Enforced"

// Verdict says a budget stops the agent.
type Verdict struct {
	// Budget that is exhausted, and which of its limits ("tokens", "costEUR").
	Budget, Limit string
	Action        atalayav1.BudgetAction
	Usage         Usage
	// Until is when the period ends and the account starts again.
	Until time.Time
}

// Ledger adds usage to the budgets and tells when one is exhausted.
type Ledger struct {
	// Reader lists Budgets from a cache; Writer patches their status.
	Reader client.Reader
	Writer client.Client
	// Now is replaceable in tests.
	Now func() time.Time
	Log *slog.Logger
	// Ratio, if set, is updated with usage/limit of every account written.
	Ratio *prometheus.GaugeVec

	mu sync.Mutex
	// pending is usage not yet written to the status of its budget.
	pending map[types.NamespacedName]map[string]Usage
	// written remembers the last status written for each budget until the
	// cache shows it, so that a check right after a write does not read the
	// status of before.
	written map[types.NamespacedName]writtenStatus
}

type writtenStatus struct {
	resourceVersion string
	accounts        map[string]Usage
	periodStart     time.Time
	at              time.Time
}

// cacheLag is how long a write may take to show up in the cache before the
// ledger stops waiting for it.
const cacheLag = 5 * time.Second

// shownBy tells whether the cached object already reflects the write: it is
// the version that was written, or a later one that carries the same
// accounts (somebody changed the spec meanwhile). After cacheLag the cache
// is believed whatever it says.
func (w writtenStatus) shownBy(b *atalayav1.Budget, now time.Time) bool {
	if w.resourceVersion == b.ResourceVersion || now.Sub(w.at) > cacheLag {
		return true
	}
	if b.Status.PeriodStart == nil || !b.Status.PeriodStart.Time.Equal(w.periodStart) {
		return false
	}
	cached := Accounts(b, w.periodStart)
	if len(cached) != len(w.accounts) {
		return false
	}
	for k, u := range w.accounts {
		if cached[k] != u {
			return false
		}
	}
	return true
}

// NewRatio registers the gauge of usage against limit.
func NewRatio(reg prometheus.Registerer) *prometheus.GaugeVec {
	g := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "atalaya_budget_usage_ratio", Help: "Usage of a budget in its current period as a fraction of its limit, by account (agent; empty for a shared budget) and limit.",
	}, []string{"namespace", "budget", "agent", "limit"})
	reg.MustRegister(g)
	return g
}

func (l *Ledger) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// accounts is the usage of a budget as far as this process knows: what the
// status says (or what was last written, if the cache is behind) plus what
// is still pending. Call with l.mu held.
func (l *Ledger) accounts(b *atalayav1.Budget, now time.Time) map[string]Usage {
	key := client.ObjectKeyFromObject(b)
	accounts := Accounts(b, now)
	if w, ok := l.written[key]; ok {
		switch {
		case w.shownBy(b, now):
			delete(l.written, key) // the cache caught up (or never will: stop second-guessing it)
		case w.periodStart.Equal(PeriodStart(b.Spec.Period, now)):
			accounts = map[string]Usage{}
			for k, u := range w.accounts {
				accounts[k] = u
			}
		}
	}
	for k, u := range l.pending[key] {
		accounts[k] = accounts[k].Add(u)
	}
	return accounts
}

func (l *Ledger) budgetsOf(ctx context.Context, namespace string, agentLabels map[string]string) ([]atalayav1.Budget, error) {
	var list atalayav1.BudgetList
	if err := l.Reader.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return nil, err
	}
	var out []atalayav1.Budget
	for i := range list.Items {
		if b := &list.Items[i]; b.DeletionTimestamp == nil && Selects(b, agentLabels) {
			out = append(out, *b)
		}
	}
	return out, nil
}

// Check tells whether a budget stops the agent: nil means it may spend. If
// several are exhausted, the first by name is reported.
func (l *Ledger) Check(ctx context.Context, namespace, agent string, agentLabels map[string]string) (*Verdict, error) {
	budgets, err := l.budgetsOf(ctx, namespace, agentLabels)
	if err != nil {
		return nil, err
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range budgets {
		b := &budgets[i]
		usage := l.accounts(b, now)[Key(b, agent)]
		if exceeded, limit := Exceeded(b.Spec.Limits, usage); exceeded {
			action := b.Spec.OnExceeded
			if action == "" {
				action = atalayav1.BudgetDeny
			}
			return &Verdict{Budget: b.Name, Limit: limit, Action: action, Usage: usage, Until: PeriodEnd(b.Spec.Period, now)}, nil
		}
	}
	return nil, nil
}

// Add charges usage of an agent to every budget that selects it. The status
// is written by Flush, shortly after.
func (l *Ledger) Add(ctx context.Context, namespace, agent string, agentLabels map[string]string, u Usage) error {
	if u.IsZero() {
		return nil
	}
	budgets, err := l.budgetsOf(ctx, namespace, agentLabels)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == nil {
		l.pending = map[types.NamespacedName]map[string]Usage{}
	}
	for i := range budgets {
		b := &budgets[i]
		key := client.ObjectKeyFromObject(b)
		if l.pending[key] == nil {
			l.pending[key] = map[string]Usage{}
		}
		account := Key(b, agent)
		l.pending[key][account] = l.pending[key][account].Add(u)
	}
	return nil
}

// Flush writes the status of every budget that needs it: pending usage, a
// period that has rolled over, or a status never written. A write that loses
// a race (somebody else changed the object) is retried at the next flush.
func (l *Ledger) Flush(ctx context.Context) error {
	var list atalayav1.BudgetList
	if err := l.Reader.List(ctx, &list); err != nil {
		return err
	}
	now := l.now()
	known := map[types.NamespacedName]bool{}
	var firstErr error
	for i := range list.Items {
		b := &list.Items[i]
		key := client.ObjectKeyFromObject(b)
		known[key] = true
		if b.DeletionTimestamp != nil {
			continue
		}
		l.mu.Lock()
		pending := l.pending[key]
		delete(l.pending, key)
		w, awaited := l.written[key]
		if awaited && w.shownBy(b, now) {
			delete(l.written, key) // the cache caught up
			awaited = false
		}
		l.mu.Unlock()
		if awaited && len(pending) == 0 {
			continue // the cache has not shown our last write yet: nothing new to say
		}
		stale := b.Status.PeriodStart == nil || !b.Status.PeriodStart.Time.Equal(PeriodStart(b.Spec.Period, now)) ||
			b.Status.ObservedGeneration != b.Generation
		if len(pending) == 0 && !stale {
			continue
		}
		if err := l.write(ctx, b, pending, now); err != nil {
			// Put the usage back: it is charged at the next flush.
			l.mu.Lock()
			if l.pending == nil {
				l.pending = map[types.NamespacedName]map[string]Usage{}
			}
			if l.pending[key] == nil {
				l.pending[key] = map[string]Usage{}
			}
			for k, u := range pending {
				l.pending[key][k] = l.pending[key][k].Add(u)
			}
			l.mu.Unlock()
			if !apierrors.IsConflict(err) && firstErr == nil {
				firstErr = fmt.Errorf("budget %s: %w", key, err)
			}
		}
	}
	// Usage charged to budgets that no longer exist has nowhere to go.
	l.mu.Lock()
	for key := range l.pending {
		if !known[key] {
			delete(l.pending, key)
		}
	}
	l.mu.Unlock()
	return firstErr
}

// write patches the status of one budget with the usage added.
func (l *Ledger) write(ctx context.Context, b *atalayav1.Budget, add map[string]Usage, now time.Time) error {
	before := Accounts(b, now)
	state := Apply(b, add, now)

	usage := make([]map[string]any, 0, len(state.Entries))
	accounts := map[string]Usage{}
	over := 0
	for _, e := range state.Entries {
		accounts[e.Agent] = e.Usage
		// The cost is written as a plain decimal ("0.02"), not in the
		// canonical form of a quantity ("20m"), for whoever reads it.
		entry := map[string]any{"tokens": e.Tokens, "costEUR": FormatEUR(e.CostNano), "exceeded": e.Exceeded}
		if e.Agent != SharedKey {
			entry["agent"] = e.Agent
		}
		usage = append(usage, entry)
		if e.Exceeded {
			over++
		}
		l.observe(b, e, before[e.Agent])
	}
	ready := metav1.Condition{
		Type: atalayav1.ConditionReady, Status: metav1.ConditionTrue, Reason: ReasonEnforced, ObservedGeneration: b.Generation,
		Message: fmt.Sprintf("enforced by the decision service; %d account(s) over a limit in the period that began %s", over, state.PeriodStart.Format("2006-01-02")),
	}
	conditions := append([]metav1.Condition(nil), b.Status.Conditions...)
	apimeta.SetStatusCondition(&conditions, ready)
	patch, err := json.Marshal(map[string]any{
		// The write only goes through if nobody changed the object since it was read.
		"metadata": map[string]any{"resourceVersion": b.ResourceVersion},
		"status": map[string]any{
			"observedGeneration": b.Generation,
			"periodStart":        state.PeriodStart.UTC().Format(time.RFC3339),
			"usage":              usage,
			"conditions":         conditions,
		},
	})
	if err != nil {
		return err
	}
	target := b.DeepCopy()
	if err := l.Writer.Status().Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return err
	}
	l.mu.Lock()
	if l.written == nil {
		l.written = map[types.NamespacedName]writtenStatus{}
	}
	l.written[client.ObjectKeyFromObject(b)] = writtenStatus{
		resourceVersion: target.ResourceVersion, accounts: accounts, periodStart: state.PeriodStart, at: now,
	}
	l.mu.Unlock()
	return nil
}

// observe updates the usage gauge of an account and logs the alert
// thresholds it has just crossed.
func (l *Ledger) observe(b *atalayav1.Budget, e Entry, before Usage) {
	ratio := func(u Usage, limit string) (float64, bool) {
		switch {
		case limit == "tokens" && b.Spec.Limits.Tokens != nil:
			return float64(u.Tokens) / float64(*b.Spec.Limits.Tokens), true
		case limit == "costEUR" && b.Spec.Limits.CostEUR != nil:
			if total := NanoEUR(b.Spec.Limits.CostEUR); total > 0 {
				return float64(u.CostNano) / float64(total), true
			}
			return 1, true // a limit of zero euros is reached from the start
		}
		return 0, false
	}
	for _, limit := range []string{"tokens", "costEUR"} {
		now, ok := ratio(e.Usage, limit)
		if !ok {
			continue
		}
		if l.Ratio != nil {
			l.Ratio.WithLabelValues(b.Namespace, b.Name, e.Agent, limit).Set(now)
		}
		was, _ := ratio(before, limit)
		for _, threshold := range b.Spec.AlertThresholds {
			if at := float64(threshold) / 100; was < at && now >= at && l.Log != nil {
				l.Log.Warn("budget threshold reached", "namespace", b.Namespace, "budget", b.Name, "agent", e.Agent,
					"limit", limit, "threshold_percent", threshold, "tokens", e.Tokens, "cost_eur", FormatEUR(e.CostNano))
			}
		}
	}
}

// Run flushes periodically until the context ends, and once more then.
func (l *Ledger) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := l.Flush(final); err != nil && l.Log != nil {
				l.Log.Error("writing budgets at shutdown", "error", err.Error())
			}
			cancel()
			return
		case <-ticker.C:
			if err := l.Flush(ctx); err != nil && l.Log != nil {
				l.Log.Error("writing budgets", "error", err.Error())
			}
		}
	}
}
