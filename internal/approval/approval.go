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

// Package approval holds a tool call until a person decides. The
// decision service creates a ToolApproval in the namespace of the session and
// waits for its spec.decision, or for it to expire, which rejects the call.
// Who may decide is Kubernetes RBAC on the object; nothing here checks it.
package approval

import (
	"context"
	"fmt"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/rand"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Outcome of a wait.
type Outcome string

const (
	Approved Outcome = "approved"
	Rejected Outcome = "rejected"
	// Expired: nobody decided in time. The call is rejected.
	Expired Outcome = "expired"
	// Cancelled: the caller stopped waiting (the agent or the gateway gave
	// up) or the approval was deleted. The call is rejected.
	Cancelled Outcome = "cancelled"
)

// Request is a call that needs approval.
type Request struct {
	Namespace, Session, Agent string
	Connector, Tool           string
	// Arguments is the JSON object of the call, exactly as it will run.
	Arguments string
	Rule      atalayav1.ApprovalRule
	// Timeout is how long to wait before the call is rejected.
	Timeout time.Duration
}

// Result of a wait.
type Result struct {
	Outcome Outcome
	// Comment is what the person wrote, if anything.
	Comment string
	Waited  time.Duration
}

// Manager creates approvals and waits for them. Feed it every ToolApproval
// event of the cluster through Observe and Forget (from an informer).
type Manager struct {
	// Client creates and deletes ToolApprovals.
	Client client.Client
	// Reader reads the AgentSession that owns an approval; a cache is enough.
	Reader client.Reader
	// Now is replaceable in tests.
	Now func() time.Time

	mu      sync.Mutex
	waiters map[types.NamespacedName]chan *atalayav1.ToolApproval
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) register(key types.NamespacedName) chan *atalayav1.ToolApproval {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.waiters == nil {
		m.waiters = map[types.NamespacedName]chan *atalayav1.ToolApproval{}
	}
	// Buffered and lossy on purpose: only the latest state matters.
	ch := make(chan *atalayav1.ToolApproval, 1)
	m.waiters[key] = ch
	return ch
}

func (m *Manager) unregister(key types.NamespacedName) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.waiters, key)
}

func (m *Manager) notify(key types.NamespacedName, ta *atalayav1.ToolApproval) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.waiters[key]
	if !ok {
		return
	}
	select {
	case <-ch: // drop the stale state
	default:
	}
	ch <- ta
}

// Observe tells the manager the current state of an approval.
func (m *Manager) Observe(ta *atalayav1.ToolApproval) {
	m.notify(client.ObjectKeyFromObject(ta), ta.DeepCopy())
}

// Forget tells the manager an approval was deleted.
func (m *Manager) Forget(ta *atalayav1.ToolApproval) {
	m.notify(client.ObjectKeyFromObject(ta), nil)
}

// Pending is the number of calls waiting right now.
func (m *Manager) Pending() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.waiters)
}

// Handle is an approval that has been requested.
type Handle struct {
	// Name of the ToolApproval, in the namespace of the session.
	Name      string
	ExpiresAt time.Time

	m       *Manager
	key     types.NamespacedName
	uid     types.UID
	spec    atalayav1.ToolApprovalSpec
	events  chan *atalayav1.ToolApproval
	started time.Time
}

// Request creates the ToolApproval. The session owns it, so it disappears
// with the session. Call Wait on the handle exactly once.
func (m *Manager) Request(ctx context.Context, req Request) (*Handle, error) {
	if req.Timeout <= 0 {
		return nil, fmt.Errorf("approval without a timeout")
	}
	var session atalayav1.AgentSession
	if err := m.Reader.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Session}, &session); err != nil {
		return nil, fmt.Errorf("session %s/%s: %w", req.Namespace, req.Session, err)
	}
	started := m.now()
	// Truncated to the second, as the API server stores it.
	expires := started.Add(req.Timeout).Truncate(time.Second)
	ta := &atalayav1.ToolApproval{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: req.Namespace,
			Labels:    map[string]string{atalayav1.LabelSession: req.Session, atalayav1.LabelAgent: req.Agent},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: atalayav1.GroupVersion.String(), Kind: "AgentSession", Name: session.Name, UID: session.UID,
			}},
		},
		Spec: atalayav1.ToolApprovalSpec{
			Session: req.Session, Agent: req.Agent, Connector: req.Connector, Tool: req.Tool,
			Arguments: req.Arguments, Rule: req.Rule, ExpiresAt: metav1.NewTime(expires),
		},
	}
	// The name is chosen here, not by the API server, so that the wait is
	// registered before the object exists and no event can be missed.
	prefix := req.Session
	if len(prefix) > 240 {
		prefix = prefix[:240]
	}
	for attempt := 0; ; attempt++ {
		ta.Name = prefix + "-" + rand.String(5)
		key := client.ObjectKeyFromObject(ta)
		events := m.register(key)
		err := m.Client.Create(ctx, ta)
		if err == nil {
			return &Handle{Name: ta.Name, ExpiresAt: expires, m: m, key: key, uid: ta.UID, spec: ta.Spec, events: events, started: started}, nil
		}
		m.unregister(key)
		if !apierrors.IsAlreadyExists(err) || attempt >= 3 {
			return nil, fmt.Errorf("creating the approval: %w", err)
		}
	}
}

// Wait blocks until the approval is decided, expires, is deleted, or ctx ends.
// Anything but an explicit approval of the very object that was created
// rejects the call.
func (h *Handle) Wait(ctx context.Context) Result {
	defer h.m.unregister(h.key)
	result := func(o Outcome, comment string) Result {
		return Result{Outcome: o, Comment: comment, Waited: h.m.now().Sub(h.started)}
	}
	expiry := time.NewTimer(h.ExpiresAt.Sub(h.m.now()))
	defer expiry.Stop()
	for {
		select {
		case ta := <-h.events:
			if ta == nil {
				return result(Cancelled, "the approval was deleted")
			}
			if ta.UID != h.uid {
				// Deleted and created again under the same name: not ours.
				return result(Cancelled, "the approval was replaced")
			}
			if ta.Spec.Decision == "" {
				continue
			}
			// The API server keeps these immutable; a mismatch means the
			// object is not what was asked for, so it approves nothing.
			if !sameRequest(ta.Spec, h.spec) {
				return result(Rejected, "the approval no longer describes the call")
			}
			if ta.Spec.Decision == atalayav1.ApprovalApproved {
				return result(Approved, ta.Spec.Comment)
			}
			return result(Rejected, ta.Spec.Comment)
		case <-expiry.C:
			return result(Expired, "")
		case <-ctx.Done():
			// Nobody is waiting for the answer any more: remove the request,
			// so that nobody approves a call that will not run.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = h.m.Client.Delete(cleanup, &atalayav1.ToolApproval{ObjectMeta: metav1.ObjectMeta{Namespace: h.key.Namespace, Name: h.key.Name}},
				client.Preconditions{UID: &h.uid})
			return result(Cancelled, "the caller stopped waiting")
		}
	}
}

func sameRequest(a, b atalayav1.ToolApprovalSpec) bool {
	return a.Session == b.Session && a.Agent == b.Agent && a.Connector == b.Connector && a.Tool == b.Tool &&
		a.Arguments == b.Arguments && a.Rule == b.Rule && a.ExpiresAt.Time.Equal(b.ExpiresAt.Time)
}
