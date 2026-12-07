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

package session

import (
	"testing"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/a2a"
)

// The rules of Next, row by row, and the precedence between the rows.
func TestNextFollowsTheTableOfADR0006(t *testing.T) {
	ready := Observation{Current: atalayav1.SessionWorking, SandboxReady: true}
	with := func(change func(*Observation)) Observation {
		o := ready
		change(&o)
		return o
	}
	cases := []struct {
		name string
		in   Observation
		want atalayav1.SessionPhase
	}{
		{"no sandbox yet: submitted", Observation{}, atalayav1.SessionPending},
		{"sandbox lost while working", with(func(o *Observation) { o.SandboxReady = false; o.TaskState = atalayav1.TaskStateWorking }), atalayav1.SessionPending},
		{"sandbox ready, no task yet", ready, atalayav1.SessionWorking},
		{"task submitted", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateSubmitted }), atalayav1.SessionWorking},
		{"task working", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateWorking }), atalayav1.SessionWorking},
		{"task input-required", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateInputRequired }), atalayav1.SessionAwaitingInput},
		{"task auth-required counts as input in the MVP", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateAuthRequired }), atalayav1.SessionAwaitingInput},
		{"a held call: the task is still working", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateWorking; o.PendingApprovals = 1 }), atalayav1.SessionAwaitingApproval},
		{"a held call before any task is reported", with(func(o *Observation) { o.PendingApprovals = 2 }), atalayav1.SessionAwaitingApproval},
		{"the approval is decided: back to working", with(func(o *Observation) {
			o.Current = atalayav1.SessionAwaitingApproval
			o.TaskState = atalayav1.TaskStateWorking
		}), atalayav1.SessionWorking},
		{"the user answered: back to working", with(func(o *Observation) {
			o.Current = atalayav1.SessionAwaitingInput
			o.TaskState = atalayav1.TaskStateWorking
		}), atalayav1.SessionWorking},
		{"task completed", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateCompleted }), atalayav1.SessionCompleted},
		{"task failed", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateFailed }), atalayav1.SessionFailed},
		{"task rejected", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateRejected }), atalayav1.SessionFailed},
		{"task canceled by A2A", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateCanceled }), atalayav1.SessionCancelled},
		{"cancelled by the platform", with(func(o *Observation) { o.CancelRequested = true; o.TaskState = atalayav1.TaskStateWorking }), atalayav1.SessionCancelled},
		{"cancelled before the sandbox is ready", Observation{Current: atalayav1.SessionPending, CancelRequested: true}, atalayav1.SessionCancelled},
		{"cancellation wins over a task that completed at the same time", with(func(o *Observation) { o.CancelRequested = true; o.TaskState = atalayav1.TaskStateCompleted }), atalayav1.SessionCancelled},
		{"cancellation wins over a pending approval", with(func(o *Observation) { o.CancelRequested = true; o.PendingApprovals = 1 }), atalayav1.SessionCancelled},
		{"time limit", with(func(o *Observation) { o.DeadlineReached = true; o.TaskState = atalayav1.TaskStateWorking }), atalayav1.SessionCompleted},
		{"a task that failed is failed even past the time limit", with(func(o *Observation) { o.DeadlineReached = true; o.TaskState = atalayav1.TaskStateFailed }), atalayav1.SessionFailed},
		{"a task that ended outlives its sandbox", with(func(o *Observation) { o.SandboxReady = false; o.TaskState = atalayav1.TaskStateCompleted }), atalayav1.SessionCompleted},
		{"paused stays paused", with(func(o *Observation) { o.Current = atalayav1.SessionPaused; o.TaskState = atalayav1.TaskStateWorking }), atalayav1.SessionPaused},
		{"a paused session can be cancelled", with(func(o *Observation) { o.Current = atalayav1.SessionPaused; o.CancelRequested = true }), atalayav1.SessionCancelled},
		{"input wins over a held call", with(func(o *Observation) { o.TaskState = atalayav1.TaskStateInputRequired; o.PendingApprovals = 1 }), atalayav1.SessionAwaitingInput},
		{"an unknown report changes nothing", with(func(o *Observation) { o.TaskState = "exploded" }), atalayav1.SessionWorking},
	}
	for _, c := range cases {
		if got, reason := Next(c.in); got != c.want || reason == "" {
			t.Errorf("%s: got %s (%s), want %s", c.name, got, reason, c.want)
		}
	}
}

// A session that is over never leaves that phase, whatever is reported later.
func TestTerminalPhasesAreFinal(t *testing.T) {
	finals := []atalayav1.SessionPhase{atalayav1.SessionCompleted, atalayav1.SessionFailed, atalayav1.SessionCancelled}
	reports := []string{"", atalayav1.TaskStateWorking, atalayav1.TaskStateInputRequired, atalayav1.TaskStateCompleted, atalayav1.TaskStateFailed, atalayav1.TaskStateCanceled}
	for _, final := range finals {
		for _, report := range reports {
			for _, cancel := range []bool{false, true} {
				for _, ready := range []bool{false, true} {
					o := Observation{Current: final, TaskState: report, CancelRequested: cancel, SandboxReady: ready, PendingApprovals: 1, DeadlineReached: true}
					if got, _ := Next(o); got != final {
						t.Errorf("%s moved to %s with %+v", final, got, o)
					}
				}
			}
		}
	}
}

// Every phase Next can produce is one of the API's, and from every
// non-terminal phase every A2A state leads somewhere defined.
func TestNextIsTotal(t *testing.T) {
	phases := []atalayav1.SessionPhase{"", atalayav1.SessionPending, atalayav1.SessionWorking, atalayav1.SessionAwaitingInput, atalayav1.SessionAwaitingApproval, atalayav1.SessionPaused}
	known := map[atalayav1.SessionPhase]bool{
		atalayav1.SessionPending: true, atalayav1.SessionWorking: true, atalayav1.SessionAwaitingInput: true, atalayav1.SessionAwaitingApproval: true,
		atalayav1.SessionPaused: true, atalayav1.SessionCompleted: true, atalayav1.SessionFailed: true, atalayav1.SessionCancelled: true,
	}
	states := []a2a.TaskState{a2a.StateSubmitted, a2a.StateWorking, a2a.StateInputRequired, a2a.StateAuthRequired, a2a.StateCompleted, a2a.StateFailed, a2a.StateRejected, a2a.StateCanceled}
	for _, phase := range phases {
		for _, state := range states {
			report := TaskState(state)
			if report == "" || !ValidTaskState(report) {
				t.Fatalf("A2A state %s has no report", state)
			}
			got, _ := Next(Observation{Current: phase, SandboxReady: true, TaskState: report})
			if !known[got] {
				t.Errorf("from %q with %s: unknown phase %q", phase, state, got)
			}
			if state.Terminal() != Terminal(got) && phase != atalayav1.SessionPaused {
				t.Errorf("from %q with %s: got %s; a task is over exactly when its session is", phase, state, got)
			}
		}
	}
}

func TestTakesInput(t *testing.T) {
	cases := []struct {
		phase atalayav1.SessionPhase
		task  string
		want  bool
	}{
		{atalayav1.SessionAwaitingInput, atalayav1.TaskStateInputRequired, true},
		{atalayav1.SessionWorking, "", true},
		{atalayav1.SessionWorking, atalayav1.TaskStateWorking, false},
		{atalayav1.SessionAwaitingApproval, atalayav1.TaskStateWorking, false},
		{atalayav1.SessionPending, "", false},
		{atalayav1.SessionCompleted, atalayav1.TaskStateCompleted, false},
		{atalayav1.SessionFailed, "", false},
		{atalayav1.SessionCancelled, "", false},
	}
	for _, c := range cases {
		if got := TakesInput(c.phase, c.task); got != c.want {
			t.Errorf("TakesInput(%s, %q) = %v, want %v", c.phase, c.task, got, c.want)
		}
	}
}

// A single-turn session (a scheduled run) ends when its task waits
// for its client, unless a call of it waits for approval.
func TestSingleTurn(t *testing.T) {
	for _, state := range []string{atalayav1.TaskStateInputRequired, atalayav1.TaskStateAuthRequired} {
		if got, reason := Next(Observation{Current: atalayav1.SessionWorking, SandboxReady: true, TaskState: state, SingleTurn: true}); got != atalayav1.SessionCompleted || reason != ReasonSingleTurnDone {
			t.Errorf("single-turn, task %s: %s (%s)", state, got, reason)
		}
		if got, _ := Next(Observation{Current: atalayav1.SessionWorking, SandboxReady: true, TaskState: state, SingleTurn: true, PendingApprovals: 1}); got != atalayav1.SessionAwaitingApproval {
			t.Errorf("single-turn with a call held, task %s: %s", state, got)
		}
		if got, _ := Next(Observation{Current: atalayav1.SessionWorking, SandboxReady: true, TaskState: state}); got != atalayav1.SessionAwaitingInput {
			t.Errorf("a person's session, task %s: %s", state, got)
		}
	}
	// Before its sandbox is ready, and while it works, it is like any other.
	if got, _ := Next(Observation{TaskState: atalayav1.TaskStateInputRequired, SingleTurn: true}); got != atalayav1.SessionPending {
		t.Errorf("without a sandbox: %s", got)
	}
	if got, _ := Next(Observation{Current: atalayav1.SessionWorking, SandboxReady: true, TaskState: atalayav1.TaskStateWorking, SingleTurn: true}); got != atalayav1.SessionWorking {
		t.Errorf("working: %s", got)
	}
}
