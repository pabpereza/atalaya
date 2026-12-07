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

// Package budget keeps the accounts of the Budget objects: how many tokens
// the agents of a namespace have used in the current period and what they
// cost, and whether a limit has been reached.
//
// The account of record is Budget.status: the decision service adds to it
// what each model call used, and reads it (through its cache) to refuse the
// next call once a limit is reached. Writes carry the resourceVersion they
// were computed from, so two replicas, or a replica and a stale cache, can
// never count the same usage twice or lose each other's.
//
// Money is counted in nano-euros (1e-9 EUR) as integers: a price of 2.75 EUR
// per million tokens is exactly 2750 nano-euros per token.
package budget

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Usage is an amount of tokens and what they cost.
type Usage struct {
	Tokens   int64
	CostNano int64
}

// Add returns the sum, saturating instead of overflowing.
func (u Usage) Add(v Usage) Usage {
	return Usage{Tokens: addSat(u.Tokens, v.Tokens), CostNano: addSat(u.CostNano, v.CostNano)}
}

func addSat(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// IsZero tells whether nothing was used.
func (u Usage) IsZero() bool { return u.Tokens == 0 && u.CostNano == 0 }

// SharedKey is the account of a Shared budget: one for all its agents.
const SharedKey = ""

// PeriodStart is when the period that contains now began, in UTC: midnight,
// Monday or the first of the month.
func PeriodStart(period atalayav1.BudgetPeriod, now time.Time) time.Time {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case atalayav1.BudgetDaily:
		return day
	case atalayav1.BudgetWeekly:
		return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7)) // back to Monday
	default: // Monthly, the API's default
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
}

// PeriodEnd is when the period that contains now ends and the next begins.
func PeriodEnd(period atalayav1.BudgetPeriod, now time.Time) time.Time {
	start := PeriodStart(period, now)
	switch period {
	case atalayav1.BudgetDaily:
		return start.AddDate(0, 0, 1)
	case atalayav1.BudgetWeekly:
		return start.AddDate(0, 0, 7)
	default:
		return start.AddDate(0, 1, 0)
	}
}

// nanoPerToken turns a price in EUR per million tokens into nano-euros per
// token, rounding up: a price is never counted as less than it is.
func nanoPerToken(price resource.Quantity) int64 {
	if price.Sign() <= 0 {
		return 0
	}
	// EUR/1e6 tokens = 1e9 nano/1e6 tokens = 1e3 nano per token: the value in thousandths.
	return price.ScaledValue(resource.Milli)
}

// Cost of a call in nano-euros. A model without a price is free.
func Cost(price *atalayav1.TokenPrice, inputTokens, outputTokens int64) int64 {
	if price == nil {
		return 0
	}
	return addSat(mulSat(max(inputTokens, 0), nanoPerToken(price.Input)), mulSat(max(outputTokens, 0), nanoPerToken(price.Output)))
}

func mulSat(a, b int64) int64 {
	if a != 0 && b > math.MaxInt64/a {
		return math.MaxInt64
	}
	return a * b
}

// NanoEUR reads an amount of euros written as a quantity ("5", "0.25").
func NanoEUR(q *resource.Quantity) int64 {
	if q == nil {
		return 0
	}
	return q.ScaledValue(resource.Nano)
}

// FormatEUR writes nano-euros as a plain decimal number of euros ("0.02",
// "5", "0.000275"), which is also a valid quantity.
func FormatEUR(nano int64) string {
	sign := ""
	if nano < 0 {
		sign, nano = "-", -nano
	}
	s := fmt.Sprintf("%d.%09d", nano/1e9, nano%1e9)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return sign + s
}

// Exceeded tells whether the usage has reached a limit, and which one
// ("tokens" or "costEUR").
func Exceeded(limits atalayav1.BudgetLimits, u Usage) (bool, string) {
	if limits.Tokens != nil && u.Tokens >= *limits.Tokens {
		return true, "tokens"
	}
	if limits.CostEUR != nil && u.CostNano >= NanoEUR(limits.CostEUR) {
		return true, "costEUR"
	}
	return false, ""
}

// Selects tells whether the budget applies to an agent with these labels.
func Selects(b *atalayav1.Budget, agentLabels map[string]string) bool {
	if b.Spec.AgentSelector == nil {
		return true
	}
	selector, err := metav1.LabelSelectorAsSelector(b.Spec.AgentSelector)
	if err != nil {
		return false // a selector that cannot be read selects nobody
	}
	return selector.Matches(labels.Set(agentLabels))
}

// Key is the account of an agent in a budget: its own, or the shared one.
func Key(b *atalayav1.Budget, agent string) string {
	if b.Spec.Scope == atalayav1.BudgetShared {
		return SharedKey
	}
	return agent
}

// Accounts reads the usage recorded in the status of a budget, if it is of
// the period that contains now; a status of an earlier period counts as empty.
func Accounts(b *atalayav1.Budget, now time.Time) map[string]Usage {
	out := map[string]Usage{}
	if b.Status.PeriodStart == nil || !b.Status.PeriodStart.Time.Equal(PeriodStart(b.Spec.Period, now)) {
		return out
	}
	for _, u := range b.Status.Usage {
		out[u.Agent] = Usage{Tokens: u.Tokens, CostNano: NanoEUR(u.CostEUR)}
	}
	return out
}

// Entry is one line of the status of a budget.
type Entry struct {
	Agent string
	Usage
	Exceeded bool
}

// State is what the status of a budget should say.
type State struct {
	PeriodStart time.Time
	Entries     []Entry
}

// Apply adds usage to the accounts of a budget and returns its new state:
// the recorded usage of the current period (nothing, if the status is of an
// earlier one) plus the given amounts, with each account marked if it has
// reached a limit. Accounts are sorted by agent.
func Apply(b *atalayav1.Budget, add map[string]Usage, now time.Time) State {
	accounts := Accounts(b, now)
	for key, u := range add {
		accounts[key] = accounts[key].Add(u)
	}
	state := State{PeriodStart: PeriodStart(b.Spec.Period, now)}
	for key, u := range accounts {
		exceeded, _ := Exceeded(b.Spec.Limits, u)
		state.Entries = append(state.Entries, Entry{Agent: key, Usage: u, Exceeded: exceeded})
	}
	sort.Slice(state.Entries, func(i, j int) bool { return state.Entries[i].Agent < state.Entries[j].Agent })
	return state
}

// Paused tells whether the sessions of an agent must be paused: a budget
// with onExceeded Pause selects it and its account has reached a limit in
// the current period. It also returns when that period ends.
func Paused(budgets []atalayav1.Budget, agent string, agentLabels map[string]string, now time.Time) (bool, string, time.Time) {
	for i := range budgets {
		b := &budgets[i]
		if b.DeletionTimestamp != nil || b.Spec.OnExceeded != atalayav1.BudgetPause || !Selects(b, agentLabels) {
			continue
		}
		if exceeded, _ := Exceeded(b.Spec.Limits, Accounts(b, now)[Key(b, agent)]); exceeded {
			return true, b.Name, PeriodEnd(b.Spec.Period, now)
		}
	}
	return false, "", time.Time{}
}
