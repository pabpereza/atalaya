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
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func date(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestPeriods(t *testing.T) {
	for _, tc := range []struct {
		period          atalayav1.BudgetPeriod
		now, start, end string
	}{
		{atalayav1.BudgetDaily, "2026-11-11T10:30:00Z", "2026-11-11T00:00:00Z", "2026-11-12T00:00:00Z"},
		{atalayav1.BudgetDaily, "2026-11-11T00:00:00Z", "2026-11-11T00:00:00Z", "2026-11-12T00:00:00Z"},
		// Local time does not matter: periods are UTC.
		{atalayav1.BudgetDaily, "2026-11-11T00:30:00+02:00", "2026-11-10T00:00:00Z", "2026-11-11T00:00:00Z"},
		{atalayav1.BudgetWeekly, "2026-11-11T10:30:00Z", "2026-11-09T00:00:00Z", "2026-11-16T00:00:00Z"}, // a Wednesday
		{atalayav1.BudgetWeekly, "2026-11-09T00:00:00Z", "2026-11-09T00:00:00Z", "2026-11-16T00:00:00Z"}, // Monday itself
		{atalayav1.BudgetWeekly, "2026-11-15T23:59:59Z", "2026-11-09T00:00:00Z", "2026-11-16T00:00:00Z"}, // Sunday
		{atalayav1.BudgetWeekly, "2027-01-01T12:00:00Z", "2026-12-28T00:00:00Z", "2027-01-04T00:00:00Z"}, // across the year
		{atalayav1.BudgetMonthly, "2026-11-11T10:30:00Z", "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z"},
		{atalayav1.BudgetMonthly, "2026-12-31T23:59:59Z", "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		{atalayav1.BudgetMonthly, "2028-02-29T12:00:00Z", "2028-02-01T00:00:00Z", "2028-03-01T00:00:00Z"},
		{"", "2026-11-11T10:30:00Z", "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z"}, // the API's default
	} {
		if got := PeriodStart(tc.period, date(tc.now)); !got.Equal(date(tc.start)) {
			t.Errorf("PeriodStart(%s, %s) = %s, want %s", tc.period, tc.now, got.Format(time.RFC3339), tc.start)
		}
		if got := PeriodEnd(tc.period, date(tc.now)); !got.Equal(date(tc.end)) {
			t.Errorf("PeriodEnd(%s, %s) = %s, want %s", tc.period, tc.now, got.Format(time.RFC3339), tc.end)
		}
	}
}

func price(input, output string) *atalayav1.TokenPrice {
	return &atalayav1.TokenPrice{Input: resource.MustParse(input), Output: resource.MustParse(output)}
}

func TestCost(t *testing.T) {
	for _, tc := range []struct {
		price         *atalayav1.TokenPrice
		input, output int64
		want          string
	}{
		{price("2.75", "13.75"), 1_000_000, 1_000_000, "16.5"},
		{price("2.75", "13.75"), 1200, 350, "0.0081125"}, // 1200 x 2.75e-6 + 350 x 13.75e-6
		{price("2.75", "13.75"), 1, 0, "0.00000275"},
		{price("1000", "2000"), 5, 6, "0.017"},
		{price("0", "0"), 1000, 1000, "0"},
		{nil, 1000, 1000, "0"},                      // a model without a price is free
		{price("3", "15"), -5, 10, "0.00015"},       // a negative count is not a refund
		{price("0.0005", "0"), 1000, 0, "0.000001"}, // prices below a thousandth round up, never to zero
	} {
		if got := FormatEUR(Cost(tc.price, tc.input, tc.output)); got != tc.want {
			t.Errorf("Cost(%v, %d, %d) = %s EUR, want %s", tc.price, tc.input, tc.output, got, tc.want)
		}
	}
}

func TestFormatEUR(t *testing.T) {
	for nano, want := range map[int64]string{
		0: "0", 1: "0.000000001", 20_000_000: "0.02", 5_000_000_000: "5", 5_250_000_000: "5.25", 123_456_789_012: "123.456789012", -1_500_000_000: "-1.5",
	} {
		got := FormatEUR(nano)
		if got != want {
			t.Errorf("FormatEUR(%d) = %q, want %q", nano, got, want)
		}
		// What is written must read back as the same amount.
		if q, err := resource.ParseQuantity(got); err != nil || NanoEUR(&q) != nano {
			t.Errorf("FormatEUR(%d) = %q does not read back: %v", nano, got, err)
		}
	}
}

func budget(scope atalayav1.BudgetScope, period atalayav1.BudgetPeriod, tokens int64, cost string) *atalayav1.Budget {
	b := &atalayav1.Budget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "b", Generation: 1},
		Spec:       atalayav1.BudgetSpec{Scope: scope, Period: period},
	}
	if tokens > 0 {
		b.Spec.Limits.Tokens = ptr.To(tokens)
	}
	if cost != "" {
		b.Spec.Limits.CostEUR = ptr.To(resource.MustParse(cost))
	}
	return b
}

func TestExceeded(t *testing.T) {
	both := budget("", "", 1000, "0.05").Spec.Limits
	for _, tc := range []struct {
		usage Usage
		want  bool
		limit string
	}{
		{Usage{}, false, ""},
		{Usage{Tokens: 999, CostNano: 49_999_999}, false, ""},
		{Usage{Tokens: 1000}, true, "tokens"}, // reaching the limit is exceeding it
		{Usage{Tokens: 5000}, true, "tokens"},
		{Usage{Tokens: 10, CostNano: 50_000_000}, true, "costEUR"},
		{Usage{Tokens: 2000, CostNano: 60_000_000}, true, "tokens"},
	} {
		got, limit := Exceeded(both, tc.usage)
		if got != tc.want || limit != tc.limit {
			t.Errorf("Exceeded(%+v) = %v %q, want %v %q", tc.usage, got, limit, tc.want, tc.limit)
		}
	}
	if got, _ := Exceeded(budget("", "", 0, "0").Spec.Limits, Usage{}); !got {
		t.Error("a budget of zero euros allows nothing")
	}
}

func TestApplyAccumulatesPerAgentAndShared(t *testing.T) {
	now := date("2026-11-11T10:00:00Z")

	// PerAgent: each agent has its own account and its own limit.
	b := budget(atalayav1.BudgetPerAgent, atalayav1.BudgetDaily, 30, "")
	state := Apply(b, map[string]Usage{Key(b, "alice"): {Tokens: 11, CostNano: 17_000_000}}, now)
	if len(state.Entries) != 1 || state.Entries[0] != (Entry{Agent: "alice", Usage: Usage{Tokens: 11, CostNano: 17_000_000}}) {
		t.Fatalf("first call: %+v", state)
	}
	if !state.PeriodStart.Equal(date("2026-11-11T00:00:00Z")) {
		t.Errorf("period start: %s", state.PeriodStart)
	}
	store(b, state)
	state = Apply(b, map[string]Usage{"alice": {Tokens: 22}, "bob": {Tokens: 5}}, now.Add(time.Hour))
	if len(state.Entries) != 2 || state.Entries[0].Tokens != 33 || !state.Entries[0].Exceeded || state.Entries[0].CostNano != 17_000_000 ||
		state.Entries[1].Agent != "bob" || state.Entries[1].Tokens != 5 || state.Entries[1].Exceeded {
		t.Errorf("accounts per agent: %+v", state.Entries)
	}

	// Shared: one account, whoever spends.
	s := budget(atalayav1.BudgetShared, atalayav1.BudgetDaily, 40, "")
	if Key(s, "alice") != SharedKey || Key(s, "bob") != SharedKey {
		t.Fatal("a shared budget has one account")
	}
	store(s, Apply(s, map[string]Usage{Key(s, "alice"): {Tokens: 22}}, now))
	state = Apply(s, map[string]Usage{Key(s, "bob"): {Tokens: 22}}, now)
	if len(state.Entries) != 1 || state.Entries[0].Agent != "" || state.Entries[0].Tokens != 44 || !state.Entries[0].Exceeded {
		t.Errorf("shared account: %+v", state.Entries)
	}
}

// store writes a state into the status of a budget, as the ledger does.
func store(b *atalayav1.Budget, s State) {
	b.Status.PeriodStart = &metav1.Time{Time: s.PeriodStart}
	b.Status.Usage = nil
	for _, e := range s.Entries {
		cost := resource.MustParse(FormatEUR(e.CostNano))
		b.Status.Usage = append(b.Status.Usage, atalayav1.BudgetUsage{Agent: e.Agent, Tokens: e.Tokens, CostEUR: &cost, Exceeded: e.Exceeded})
	}
}

func TestApplyStartsAgainEachPeriod(t *testing.T) {
	b := budget(atalayav1.BudgetPerAgent, atalayav1.BudgetDaily, 30, "")
	store(b, Apply(b, map[string]Usage{"alice": {Tokens: 33}}, date("2026-11-11T23:59:00Z")))
	if got := Accounts(b, date("2026-11-11T23:59:59Z"))["alice"].Tokens; got != 33 {
		t.Fatalf("same day: %d tokens", got)
	}
	// After midnight the recorded usage belongs to yesterday.
	next := date("2026-11-12T00:00:01Z")
	if got := Accounts(b, next); len(got) != 0 {
		t.Errorf("next day: accounts %v, want none", got)
	}
	state := Apply(b, map[string]Usage{"alice": {Tokens: 11}}, next)
	if len(state.Entries) != 1 || state.Entries[0].Tokens != 11 || state.Entries[0].Exceeded || !state.PeriodStart.Equal(date("2026-11-12T00:00:00Z")) {
		t.Errorf("first call of the new period: %+v", state)
	}
	// With nothing to add, the new period starts empty.
	if state := Apply(b, nil, next); len(state.Entries) != 0 {
		t.Errorf("roll-over without usage: %+v", state)
	}
	// Raising the limit clears the mark on the same usage.
	store(b, Apply(b, map[string]Usage{"alice": {Tokens: 33}}, next))
	b.Spec.Limits.Tokens = ptr.To(int64(100))
	if state := Apply(b, nil, next); state.Entries[0].Tokens != 33 || state.Entries[0].Exceeded {
		t.Errorf("after raising the limit: %+v", state.Entries)
	}
}

func TestSelectsAndPaused(t *testing.T) {
	now := date("2026-11-11T10:00:00Z")
	b := budget(atalayav1.BudgetPerAgent, atalayav1.BudgetWeekly, 0, "0.03")
	b.Spec.AgentSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "batch"}}
	b.Spec.OnExceeded = atalayav1.BudgetPause
	batch, other := map[string]string{"tier": "batch"}, map[string]string{"tier": "interactive"}
	if !Selects(b, batch) || Selects(b, other) || Selects(b, nil) {
		t.Error("the selector must select by the agent's labels")
	}
	everyone := budget("", "", 10, "")
	if !Selects(everyone, nil) {
		t.Error("a budget without a selector applies to every agent")
	}

	store(b, Apply(b, map[string]Usage{"alice": {Tokens: 22, CostNano: 34_000_000}}, now))
	budgets := []atalayav1.Budget{*b}
	if paused, by, until := Paused(budgets, "alice", batch, now); !paused || by != "b" || !until.Equal(date("2026-11-16T00:00:00Z")) {
		t.Errorf("the agent over its budget: paused=%v by %q until %s", paused, by, until)
	}
	if paused, _, _ := Paused(budgets, "bob", batch, now); paused {
		t.Error("another agent of the same budget is not paused: accounts are per agent")
	}
	if paused, _, _ := Paused(budgets, "alice", other, now); paused {
		t.Error("an agent the budget does not select is not paused")
	}
	if paused, _, _ := Paused(budgets, "alice", batch, date("2026-11-16T00:00:01Z")); paused {
		t.Error("the pause ends with the period")
	}
	budgets[0].Spec.OnExceeded = atalayav1.BudgetDeny
	if paused, _, _ := Paused(budgets, "alice", batch, now); paused {
		t.Error("a budget that only denies does not pause sessions")
	}
}

func newLedger(t *testing.T, now *time.Time, objs ...client.Object) (*Ledger, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := atalayav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(&atalayav1.Budget{}).Build()
	return &Ledger{Reader: c, Writer: c, Now: func() time.Time { return *now }}, c
}

func TestLedgerChargesChecksAndWrites(t *testing.T) {
	ctx := context.Background()
	now := date("2026-11-11T10:00:00Z")
	capped := budget(atalayav1.BudgetPerAgent, atalayav1.BudgetDaily, 30, "")
	capped.Name = "capped"
	capped.Spec.AgentSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"llm": "capped"}}
	everyone := budget("", atalayav1.BudgetMonthly, 1_000_000, "100")
	everyone.Name = "everyone"
	elsewhere := budget("", atalayav1.BudgetDaily, 1, "")
	elsewhere.Namespace, elsewhere.Name = "other-team", "tiny"
	ledger, c := newLedger(t, &now, capped, everyone, elsewhere)
	labels := map[string]string{"llm": "capped"}

	if v, err := ledger.Check(ctx, "team", "alice", labels); err != nil || v != nil {
		t.Fatalf("before any usage: %+v, %v", v, err)
	}
	call := Usage{Tokens: 11, CostNano: 17_000_000}
	for i := 0; i < 2; i++ {
		if err := ledger.Add(ctx, "team", "alice", labels, call); err != nil {
			t.Fatal(err)
		}
	}
	// Usage counts at once, before it is written anywhere.
	if v, _ := ledger.Check(ctx, "team", "alice", labels); v != nil {
		t.Fatalf("22 of 30 tokens: stopped by %+v", v)
	}
	_ = ledger.Add(ctx, "team", "alice", labels, call)
	v, err := ledger.Check(ctx, "team", "alice", labels)
	if err != nil || v == nil || v.Budget != "capped" || v.Limit != "tokens" || v.Usage.Tokens != 33 || v.Action != atalayav1.BudgetDeny || !v.Until.Equal(date("2026-11-12T00:00:00Z")) {
		t.Fatalf("33 of 30 tokens: %+v, %v", v, err)
	}
	// Another agent with the same labels has its own account; one the budget does not select is free.
	if v, _ := ledger.Check(ctx, "team", "bob", labels); v != nil {
		t.Errorf("bob is stopped by alice's usage: %+v", v)
	}

	if err := ledger.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	var got atalayav1.Budget
	if err := c.Get(ctx, client.ObjectKey{Namespace: "team", Name: "capped"}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Usage) != 1 || got.Status.Usage[0].Agent != "alice" || got.Status.Usage[0].Tokens != 33 || !got.Status.Usage[0].Exceeded ||
		FormatEUR(NanoEUR(got.Status.Usage[0].CostEUR)) != "0.051" || !got.Status.PeriodStart.Time.Equal(date("2026-11-11T00:00:00Z")) || got.Status.ObservedGeneration != 1 {
		t.Errorf("status of the capped budget: %+v", got.Status)
	}
	if len(got.Status.Conditions) != 1 || got.Status.Conditions[0].Type != atalayav1.ConditionReady || got.Status.Conditions[0].Reason != ReasonEnforced {
		t.Errorf("conditions: %+v", got.Status.Conditions)
	}
	// The same usage is charged to every budget that selects the agent, and to no other.
	if err := c.Get(ctx, client.ObjectKey{Namespace: "team", Name: "everyone"}, &got); err != nil || len(got.Status.Usage) != 1 || got.Status.Usage[0].Tokens != 33 || got.Status.Usage[0].Exceeded {
		t.Errorf("status of the namespace-wide budget: %+v, %v", got.Status, err)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "other-team", Name: "tiny"}, &got); err != nil || len(got.Status.Usage) != 0 || got.Status.PeriodStart == nil {
		t.Errorf("a budget of another namespace was charged (or not initialised): %+v, %v", got.Status, err)
	}

	// Raising a limit changes the object behind the ledger's back: the mark
	// on the account is cleared at the next flush, without waiting.
	var raised atalayav1.Budget
	_ = c.Get(ctx, client.ObjectKey{Namespace: "team", Name: "capped"}, &raised)
	raised.Spec.Limits.Tokens = ptr.To(int64(50))
	raised.Generation = 2
	if err := c.Update(ctx, &raised); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, client.ObjectKey{Namespace: "team", Name: "capped"}, &got)
	if got.Status.Usage[0].Tokens != 33 || got.Status.Usage[0].Exceeded || got.Status.ObservedGeneration != got.Generation {
		t.Errorf("after raising the limit: %+v (generation %d)", got.Status, got.Generation)
	}
	if v, _ := ledger.Check(ctx, "team", "alice", labels); v != nil {
		t.Errorf("after raising the limit alice is still stopped: %+v", v)
	}
	raised = got
	raised.Spec.Limits.Tokens = ptr.To(int64(30))
	raised.Generation = 3
	if err := c.Update(ctx, &raised); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// Flushing again writes nothing twice.
	if err := ledger.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, client.ObjectKey{Namespace: "team", Name: "capped"}, &got)
	if got.Status.Usage[0].Tokens != 33 {
		t.Errorf("after a second flush: %d tokens, want 33", got.Status.Usage[0].Tokens)
	}
	// A new process reads the account back from the status.
	fresh := &Ledger{Reader: c, Writer: c, Now: func() time.Time { return now }}
	if v, _ := fresh.Check(ctx, "team", "alice", labels); v == nil || v.Usage.Tokens != 33 {
		t.Errorf("after a restart: %+v", v)
	}

	// The next day the account starts again, and the status follows.
	now = date("2026-11-12T00:05:00Z")
	if v, _ := ledger.Check(ctx, "team", "alice", labels); v != nil {
		t.Errorf("the day after: still stopped by %+v", v)
	}
	if err := ledger.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, client.ObjectKey{Namespace: "team", Name: "capped"}, &got)
	if len(got.Status.Usage) != 0 || !got.Status.PeriodStart.Time.Equal(date("2026-11-12T00:00:00Z")) {
		t.Errorf("status after the period rolled over: %+v", got.Status)
	}
	// The monthly budget keeps its usage across that midnight.
	_ = c.Get(ctx, client.ObjectKey{Namespace: "team", Name: "everyone"}, &got)
	if len(got.Status.Usage) != 1 || got.Status.Usage[0].Tokens != 33 {
		t.Errorf("monthly budget after midnight: %+v", got.Status.Usage)
	}
}

func TestLedgerNeverCountsTwiceWhenItLosesARace(t *testing.T) {
	ctx := context.Background()
	now := date("2026-11-11T10:00:00Z")
	b := budget(atalayav1.BudgetShared, atalayav1.BudgetDaily, 100, "")
	ledger, c := newLedger(t, &now, b)
	// A reader that is behind: it keeps answering with the object as it was.
	stale := &staleReader{Reader: c}
	ledger.Reader = stale

	_ = ledger.Add(ctx, "team", "alice", nil, Usage{Tokens: 10})
	if err := ledger.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	stale.freeze(ctx, t) // from now on the cache shows the status of before the next write
	_ = ledger.Add(ctx, "team", "bob", nil, Usage{Tokens: 20})
	if err := ledger.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	// A check through the stale cache still sees everything that was charged.
	if v, _ := ledger.Check(ctx, "team", "alice", nil); v != nil {
		t.Fatalf("30 of 100: %+v", v)
	}
	_ = ledger.Add(ctx, "team", "alice", nil, Usage{Tokens: 5})
	// This flush computes from the stale object: the API server must refuse
	// it (the resourceVersion is old), and the usage must stay pending.
	if err := ledger.Flush(ctx); err != nil {
		t.Fatalf("a lost race is not an error: %v", err)
	}
	var got atalayav1.Budget
	_ = c.Get(ctx, client.ObjectKeyFromObject(b), &got)
	if got.Status.Usage[0].Tokens != 30 {
		t.Fatalf("after the lost race the status says %d tokens, want 30 (nothing counted twice, nothing lost yet)", got.Status.Usage[0].Tokens)
	}
	stale.thaw()
	if err := ledger.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, client.ObjectKeyFromObject(b), &got)
	if got.Status.Usage[0].Tokens != 35 {
		t.Errorf("once the cache caught up: %d tokens, want 35", got.Status.Usage[0].Tokens)
	}
}

// staleReader can stop following the store, like a cache that is behind.
type staleReader struct {
	client.Reader
	frozen *atalayav1.BudgetList
}

func (s *staleReader) freeze(ctx context.Context, t *testing.T) {
	var list atalayav1.BudgetList
	if err := s.Reader.List(ctx, &list); err != nil {
		t.Fatal(err)
	}
	s.frozen = &list
}

func (s *staleReader) thaw() { s.frozen = nil }

func (s *staleReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if s.frozen != nil {
		s.frozen.DeepCopyInto(list.(*atalayav1.BudgetList))
		return nil
	}
	return s.Reader.List(ctx, list, opts...)
}
