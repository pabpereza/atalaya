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

// Package session holds the rules of an AgentSession's lifecycle:
// how the state of its A2A task, the state of its sandbox and what the
// platform knows (pending approvals, a requested cancellation, the time
// limit) become the session's phase. The operator applies them; nothing else
// writes the phase.
package session

import (
	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/a2a"
)

// Observation is everything the phase of a session depends on.
type Observation struct {
	// Current is the phase the session is in.
	Current atalayav1.SessionPhase
	// SandboxReady tells whether the session's sandbox is running.
	SandboxReady bool
	// TaskState is the A2A state of the session's task as the BFF last
	// reported it (one of the atalayav1.TaskState values), or "" if the
	// session has no task yet.
	TaskState string
	// PendingApprovals is the number of tool calls of the session that wait
	// for a person.
	PendingApprovals int
	// CancelRequested: somebody asked to end the session (spec.cancelRequested).
	CancelRequested bool
	// DeadlineReached: the session has lasted its maximum duration.
	DeadlineReached bool
	// SingleTurn: nobody will answer the agent, as in the sessions an
	// AgentSchedule starts. A task that waits for its client ends
	// the session instead of leaving it AwaitingInput.
	SingleTurn bool
}

// Reasons for the Ready condition of a session, by phase.
const (
	ReasonSandboxReady    = "SandboxReady"
	ReasonSandboxNotReady = "SandboxNotReady"
	ReasonAwaitingInput   = "AwaitingInput"
	ReasonAwaitingApprove = "AwaitingApproval"
	ReasonTaskCompleted   = "TaskCompleted"
	ReasonTaskFailed      = "TaskFailed"
	ReasonTaskRejected    = "TaskRejected"
	ReasonTaskCanceled    = "TaskCanceled"
	ReasonCancelRequested = "CancelRequested"
	ReasonMaxDuration     = "MaxDurationReached"
	ReasonEnded           = "SessionEnded"
	ReasonPaused          = "Paused"
	// ReasonSingleTurnDone ends a single-turn session (a scheduled run) once
	// its agent has answered and waits for a reply nobody will send.
	ReasonSingleTurnDone = "ScheduledRunCompleted"
)

// Terminal tells whether a session in this phase is over. A session that is
// over never changes phase again.
func Terminal(p atalayav1.SessionPhase) bool {
	return p == atalayav1.SessionCompleted || p == atalayav1.SessionFailed || p == atalayav1.SessionCancelled
}

// TakesInput tells whether a session in this phase accepts a message of the
// user: it must have a sandbox, and its agent must not be in the middle of
// something.
func TakesInput(p atalayav1.SessionPhase, taskState string) bool {
	switch p {
	case atalayav1.SessionAwaitingInput:
		return true
	case atalayav1.SessionWorking:
		// Working with no task yet: the first message starts it.
		return taskState == ""
	}
	return false
}

// Next is the phase a session moves to (or stays in), and the reason. The
// order of the rules is the precedence between what the session's task says
// (A2A) and what the platform decides:
//
//  1. a session that is over stays as it is;
//  2. a cancellation asked through the API wins over anything still going on;
//  3. a task that is over ends the session: completed, failed or rejected,
//     or canceled;
//  4. the time limit ends it;
//  5. without a sandbox the session is Pending (submitted, in A2A terms);
//  6. a paused session stays paused: only the platform resumes it;
//  7. a task that waits for its client (input-required, and auth-required in
//     the MVP) is AwaitingInput; in a single-turn session nobody will answer,
//     so it is Completed instead, unless a call of it waits for approval;
//  8. a call held for approval is AwaitingApproval, while the task itself
//     remains working: this phase is the platform's, laid over A2A's;
//  9. otherwise the session is Working.
func Next(o Observation) (atalayav1.SessionPhase, string) {
	if Terminal(o.Current) {
		return o.Current, ReasonEnded
	}
	if o.CancelRequested {
		return atalayav1.SessionCancelled, ReasonCancelRequested
	}
	switch o.TaskState {
	case atalayav1.TaskStateCompleted:
		return atalayav1.SessionCompleted, ReasonTaskCompleted
	case atalayav1.TaskStateFailed:
		return atalayav1.SessionFailed, ReasonTaskFailed
	case atalayav1.TaskStateRejected:
		return atalayav1.SessionFailed, ReasonTaskRejected
	case atalayav1.TaskStateCanceled:
		return atalayav1.SessionCancelled, ReasonTaskCanceled
	}
	if o.DeadlineReached {
		return atalayav1.SessionCompleted, ReasonMaxDuration
	}
	if !o.SandboxReady {
		return atalayav1.SessionPending, ReasonSandboxNotReady
	}
	if o.Current == atalayav1.SessionPaused {
		return atalayav1.SessionPaused, ReasonPaused
	}
	switch o.TaskState {
	case atalayav1.TaskStateInputRequired, atalayav1.TaskStateAuthRequired:
		if !o.SingleTurn {
			return atalayav1.SessionAwaitingInput, ReasonAwaitingInput
		}
		if o.PendingApprovals == 0 {
			return atalayav1.SessionCompleted, ReasonSingleTurnDone
		}
		// A call held for approval waits for its person, with its expiry,
		// as in any other session.
	}
	if o.PendingApprovals > 0 {
		return atalayav1.SessionAwaitingApproval, ReasonAwaitingApprove
	}
	return atalayav1.SessionWorking, ReasonSandboxReady
}

// TaskState turns an A2A task state into the value the BFF reports on the
// session. Unknown states report nothing.
func TaskState(s a2a.TaskState) string {
	switch s {
	case a2a.StateSubmitted:
		return atalayav1.TaskStateSubmitted
	case a2a.StateWorking:
		return atalayav1.TaskStateWorking
	case a2a.StateInputRequired:
		return atalayav1.TaskStateInputRequired
	case a2a.StateAuthRequired:
		return atalayav1.TaskStateAuthRequired
	case a2a.StateCompleted:
		return atalayav1.TaskStateCompleted
	case a2a.StateFailed:
		return atalayav1.TaskStateFailed
	case a2a.StateRejected:
		return atalayav1.TaskStateRejected
	case a2a.StateCanceled:
		return atalayav1.TaskStateCanceled
	}
	return ""
}

// ValidTaskState tells whether a reported value is one the operator understands.
func ValidTaskState(s string) bool {
	switch s {
	case "", atalayav1.TaskStateSubmitted, atalayav1.TaskStateWorking, atalayav1.TaskStateInputRequired, atalayav1.TaskStateAuthRequired,
		atalayav1.TaskStateCompleted, atalayav1.TaskStateFailed, atalayav1.TaskStateRejected, atalayav1.TaskStateCanceled:
		return true
	}
	return false
}
