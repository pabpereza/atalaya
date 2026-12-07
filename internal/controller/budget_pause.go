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

package controller

import (
	"context"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/budget"
)

// The operator reads the budgets to pause sessions; their status is written
// by the decision service, which keeps their accounts.
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=budgets,verbs=get;list;watch

// pausedByBudget tells whether a budget that pauses its agents when it is
// exhausted (onExceeded: Pause) has stopped the session's agent, which
// budget, and until when: the end of the period, when the account starts
// again. A paused session keeps its sandbox but cannot act: no tools, no
// models, no egress.
func (r *AgentSessionReconciler) pausedByBudget(ctx context.Context, agent *atalayav1.Agent, now time.Time) (bool, string, time.Time, error) {
	var budgets atalayav1.BudgetList
	if err := r.List(ctx, &budgets, client.InNamespace(agent.Namespace)); err != nil {
		return false, "", time.Time{}, err
	}
	paused, by, until := budget.Paused(budgets.Items, agent.Name, atalayav1.EffectiveAgentLabels(agent), now)
	return paused, by, until, nil
}

// sessionsOfBudget brings back the sessions of a budget's namespace when
// the budget changes: it may have filled up, been raised or started again.
func (r *AgentSessionReconciler) sessionsOfBudget() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		var list atalayav1.AgentSessionList
		if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace())); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			if !terminal(list.Items[i].Status.Phase) {
				out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
			}
		}
		return out
	})
}
