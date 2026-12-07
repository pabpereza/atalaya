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

package agentsandbox

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	sandboxv1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	extv1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
	"github.com/pabpereza/atalaya/internal/network"
	netfake "github.com/pabpereza/atalaya/internal/network/fake"
	"github.com/pabpereza/atalaya/internal/provider/conformance"
)

func agent(level atalayav1.IsolationLevel) *atalayav1.Agent {
	return &atalayav1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "sre-agent", Namespace: "team-sre"},
		Spec:       atalayav1.AgentSpec{Image: "example/agent:1", Requirements: atalayav1.AgentRequirements{Isolation: level}},
	}
}

// The sandbox must never get a token for the Kubernetes API, only the gateway one.
func TestTemplateHasNoKubernetesAPIToken(t *testing.T) {
	spec := TemplateSpec(agent(atalayav1.IsolationUserspaceKernel), "gvisor", network.SandboxNetwork{}).PodTemplate.Spec
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Fatal("automountServiceAccountToken must be false")
	}
	var found bool
	for _, v := range spec.Volumes {
		if v.Projected == nil {
			continue
		}
		for _, src := range v.Projected.Sources {
			if sat := src.ServiceAccountToken; sat != nil {
				found = true
				if sat.Audience != GatewayAudience {
					t.Errorf("token audience = %q, want %q", sat.Audience, GatewayAudience)
				}
				if sat.ExpirationSeconds == nil || *sat.ExpirationSeconds > 3600 {
					t.Errorf("token lifetime must be short, got %v", sat.ExpirationSeconds)
				}
			}
		}
	}
	if !found {
		t.Fatal("no projected gateway token in the pod")
	}
}

func TestIsolationMapsToRuntimeClass(t *testing.T) {
	rcs := DefaultRuntimeClasses()
	for level, want := range map[atalayav1.IsolationLevel]string{
		atalayav1.IsolationContainer:       "",
		atalayav1.IsolationUserspaceKernel: "gvisor",
		atalayav1.IsolationMicroVM:         "kata",
	} {
		spec := TemplateSpec(agent(level), rcs[level], network.SandboxNetwork{}).PodTemplate.Spec
		got := ""
		if spec.RuntimeClassName != nil {
			got = *spec.RuntimeClassName
		}
		if got != want {
			t.Errorf("%s: runtimeClassName = %q, want %q", level, got, want)
		}
	}
}

func testClient(objs ...client.Object) client.Client {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, atalayav1.AddToScheme, AddToScheme} {
		if err := add(scheme); err != nil {
			panic(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&extv1.SandboxClaim{}).WithObjects(objs...).Build()
}

// runningPod is the pod of a sandbox whose agent container started at the
// given time and does not pass its readiness probe.
func runningPod(namespace, name string, started time.Time) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			PodIP:      "10.0.0.7",
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "ContainersNotReady"}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: agentContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(started)}},
			}},
		},
	}
}

// setClaim plays agent-sandbox: it binds the session's claim to a sandbox
// and reports its Ready condition the way the claim controller forwards it.
func setClaim(t *testing.T, c client.Client, s *atalayav1.AgentSession, ready metav1.ConditionStatus, reason, message string) string {
	t.Helper()
	ctx := context.Background()
	var claim extv1.SandboxClaim
	if err := c.Get(ctx, client.ObjectKeyFromObject(s), &claim); err != nil {
		t.Fatal(err)
	}
	claim.Status.SandboxStatus.Name = "sandbox-of-" + s.Name
	apimeta.SetStatusCondition(&claim.Status.Conditions, metav1.Condition{Type: string(sandboxv1.SandboxConditionReady), Status: ready, Reason: reason, Message: message})
	if err := c.Status().Update(ctx, &claim); err != nil {
		t.Fatal(err)
	}
	return claim.Status.SandboxStatus.Name
}

func TestConformance(t *testing.T) {
	ctx := context.Background()
	conformance.Run(t, func(t *testing.T) conformance.Harness {
		c := testClient()
		now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
		return conformance.Harness{
			Provider: &Provider{Client: c, Scheme: c.Scheme(), RuntimeClasses: DefaultRuntimeClasses(), Reader: c, Now: func() time.Time { return now }},
			MarkReady: func(t *testing.T, s *atalayav1.AgentSession) {
				setClaim(t, c, s, metav1.ConditionTrue, sandboxv1.SandboxReasonDependenciesReady, "Pod is Ready")
			},
			MarkRunning: func(t *testing.T, s *atalayav1.AgentSession) {
				sandbox := setClaim(t, c, s, metav1.ConditionFalse, "DependenciesNotReady", "Pod is Running but not Ready")
				if err := c.Create(ctx, runningPod(s.Namespace, sandbox, now)); err != nil {
					t.Fatal(err)
				}
			},
			Advance: func(_ *testing.T, d time.Duration) { now = now.Add(d) },
			HasSandbox: func(t *testing.T, s *atalayav1.AgentSession) bool {
				err := c.Get(ctx, client.ObjectKeyFromObject(s), &extv1.SandboxClaim{})
				if err != nil && !apierrors.IsNotFound(err) {
					t.Fatal(err)
				}
				return err == nil
			},
		}
	})
}

// The pod is ready, and with it the sandbox, the claim and the session, only
// when the agent accepts connections on the port the gateway sends the
// session's messages to. Without the probe a cold sandbox was "ready" as
// soon as its container started, and the first message was refused.
func TestTemplateWaitsForTheAgentToListen(t *testing.T) {
	for _, level := range []atalayav1.IsolationLevel{atalayav1.IsolationContainer, atalayav1.IsolationUserspaceKernel} {
		spec := TemplateSpec(agent(level), DefaultRuntimeClasses()[level], network.SandboxNetwork{}).PodTemplate.Spec
		probe := spec.Containers[0].ReadinessProbe
		if probe == nil || probe.TCPSocket == nil {
			t.Fatalf("%s: the agent container has no TCP readiness probe: %+v", level, probe)
		}
		if got := probe.TCPSocket.Port.IntValue(); got != int(gateway.AgentPort) {
			t.Errorf("%s: the probe checks port %d, the gateway talks to %d", level, got, gateway.AgentPort)
		}
		if probe.PeriodSeconds != 1 || probe.InitialDelaySeconds != 0 {
			t.Errorf("%s: the probe delays the start of sessions (period %ds, initial delay %ds)", level, probe.PeriodSeconds, probe.InitialDelaySeconds)
		}
		// Probes that restart the container would kill an agent that never listens.
		if spec.Containers[0].LivenessProbe != nil || spec.Containers[0].StartupProbe != nil {
			t.Errorf("%s: a liveness or startup probe would restart agents that do not listen", level)
		}
	}
}

// What the provider does with a sandbox that agent-sandbox does not report
// ready, by the state of its pod.
func TestListenGrace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	a := agent(atalayav1.IsolationContainer)
	a.UID = "agent-uid"
	s := &atalayav1.AgentSession{ObjectMeta: metav1.ObjectMeta{Namespace: a.Namespace, Name: "s1", UID: "session-uid"}, Spec: atalayav1.AgentSessionSpec{Agent: a.Name}}

	waiting := func(pod *corev1.Pod) *corev1.Pod {
		pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
		return pod
	}
	pending := func(pod *corev1.Pod) *corev1.Pod {
		pod.Status.Phase, pod.Status.ContainerStatuses = corev1.PodPending, nil
		return pod
	}
	cases := map[string]struct {
		pod       *corev1.Pod
		noReader  bool
		wantReady bool
		wantRetry time.Duration
	}{
		"no pod yet":                               {},
		"pod still pending (image pull)":           {pod: pending(runningPod(a.Namespace, "sandbox-of-s1", now.Add(-time.Hour)))},
		"running for less than the grace period":   {pod: runningPod(a.Namespace, "sandbox-of-s1", now.Add(-10*time.Second)), wantRetry: DefaultListenGrace - 10*time.Second},
		"running for the whole grace period":       {pod: runningPod(a.Namespace, "sandbox-of-s1", now.Add(-DefaultListenGrace)), wantReady: true},
		"crash loop, however old":                  {pod: waiting(runningPod(a.Namespace, "sandbox-of-s1", now.Add(-time.Hour)))},
		"provider without a pod reader, old pod":   {pod: runningPod(a.Namespace, "sandbox-of-s1", now.Add(-time.Hour)), noReader: true},
		"a long image pull does not eat the grace": {pod: runningPod(a.Namespace, "sandbox-of-s1", now.Add(-time.Second)), wantRetry: DefaultListenGrace - time.Second},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := testClient()
			p := &Provider{Client: c, Scheme: c.Scheme(), RuntimeClasses: DefaultRuntimeClasses(), Reader: c, Now: func() time.Time { return now }}
			if tc.noReader {
				p.Reader = nil
			}
			if _, err := p.EnsureSession(ctx, s, a); err != nil {
				t.Fatal(err)
			}
			setClaim(t, c, s, metav1.ConditionFalse, "DependenciesNotReady", "Pod is Running but not Ready")
			if tc.pod != nil {
				if err := c.Create(ctx, tc.pod); err != nil {
					t.Fatal(err)
				}
			}
			st, err := p.EnsureSession(ctx, s, a)
			if err != nil {
				t.Fatal(err)
			}
			if st.Ready != tc.wantReady || st.RetryAfter != tc.wantRetry {
				t.Fatalf("ready %v, retry after %s; want %v, %s (%s)", st.Ready, st.RetryAfter, tc.wantReady, tc.wantRetry, st.Message)
			}
			if st.Message == "" {
				t.Error("no message")
			}
			if tc.wantReady {
				if st.Address != "10.0.0.7" {
					t.Errorf("address %q: the gateway needs the pod's", st.Address)
				}
				if !strings.Contains(st.Message, "does not accept connections") {
					t.Errorf("message does not warn that the agent is not listening: %q", st.Message)
				}
			}
		})
	}
}

// The template must carry the network it is given and never fall back to
// agent-sandbox's default policy, which allows the public internet.
func TestTemplateCarriesTheNetwork(t *testing.T) {
	net, err := (&netfake.Provider{}).SandboxNetwork(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]network.SandboxNetwork{"closed": net, "empty": {}} {
		spec := TemplateSpec(agent(atalayav1.IsolationContainer), "", n)
		if spec.NetworkPolicyManagement != extv1.NetworkPolicyManagementManaged {
			t.Errorf("%s: networkPolicyManagement = %q", name, spec.NetworkPolicyManagement)
		}
		if spec.NetworkPolicy == nil {
			t.Fatalf("%s: nil networkPolicy lets agent-sandbox apply its permissive default", name)
		}
		if !reflect.DeepEqual(spec.NetworkPolicy.Egress, n.Egress) || !reflect.DeepEqual(spec.NetworkPolicy.Ingress, n.Ingress) {
			t.Errorf("%s: the template's rules differ from the network's", name)
		}
		if spec.EnvVarsInjectionPolicy != extv1.EnvVarsInjectionPolicyDisallowed {
			t.Errorf("%s: claims could override the proxy variables (%q)", name, spec.EnvVarsInjectionPolicy)
		}
		if !reflect.DeepEqual(spec.PodTemplate.Spec.Containers[0].Env, n.Env) {
			t.Errorf("%s: the container's environment differs from the network's", name)
		}
	}
}

func TestSessionOfPod(t *testing.T) {
	ctx := context.Background()
	claim := &extv1.SandboxClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-sre", Name: "s1", UID: "claim-uid-1",
			Labels:          map[string]string{SessionLabel: "s1"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: atalayav1.GroupVersion.String(), Kind: "AgentSession", Name: "s1", UID: "u", Controller: ptr.To(true)}},
		},
		Status: extv1.SandboxClaimStatus{SandboxStatus: extv1.SandboxStatus{Name: "sbx-1"}},
	}
	handMade := claim.DeepCopy()
	handMade.Name, handMade.UID, handMade.OwnerReferences = "by-hand", "claim-uid-2", nil
	c := testClient(claim, handMade)

	pod := func(mutate func(*corev1.Pod)) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-sre", Name: "sbx-1",
			Annotations:     map[string]string{extv1.SandboxClaimNameAnnotation: "s1"},
			Labels:          map[string]string{extv1.SandboxIDLabel: "claim-uid-1"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Sandbox", Name: "sbx-1", Controller: ptr.To(true)}},
		}}
		if mutate != nil {
			mutate(p)
		}
		return p
	}

	if got, err := SessionOfPod(ctx, c, pod(nil)); err != nil || got != "s1" {
		t.Fatalf("claimed pod: session %q, err %v", got, err)
	}
	refused := map[string]func(*corev1.Pod){
		"warm pod without claim":        func(p *corev1.Pod) { delete(p.Annotations, extv1.SandboxClaimNameAnnotation) },
		"claim that does not exist":     func(p *corev1.Pod) { p.Annotations[extv1.SandboxClaimNameAnnotation] = "gone" },
		"claim UID of an earlier claim": func(p *corev1.Pod) { p.Labels[extv1.SandboxIDLabel] = "old-uid" },
		"pod of another sandbox":        func(p *corev1.Pod) { p.OwnerReferences[0].Name = "sbx-2" },
		"pod with no sandbox owner":     func(p *corev1.Pod) { p.OwnerReferences = nil },
		"claim not created by a session": func(p *corev1.Pod) {
			p.Annotations[extv1.SandboxClaimNameAnnotation] = "by-hand"
			p.Labels[extv1.SandboxIDLabel] = "claim-uid-2"
		},
	}
	for name, mutate := range refused {
		if got, err := SessionOfPod(ctx, c, pod(mutate)); err == nil {
			t.Errorf("%s: resolved to session %q, want an error", name, got)
		}
	}
}

// agent-sandbox labels the template itself. Dropping its labels on every
// reconcile makes the two controllers rewrite the object in a loop.
func TestEnsureAgentKeepsForeignLabelsAndSettles(t *testing.T) {
	ctx := context.Background()
	c := testClient()
	p := &Provider{Client: c, Scheme: c.Scheme(), RuntimeClasses: DefaultRuntimeClasses()}
	a := agent(atalayav1.IsolationContainer)
	a.UID = "agent-uid"
	if _, err := p.EnsureAgent(ctx, a, network.SandboxNetwork{}); err != nil {
		t.Fatal(err)
	}
	var tpl extv1.SandboxTemplate
	key := client.ObjectKey{Namespace: a.Namespace, Name: a.Name}
	if err := c.Get(ctx, key, &tpl); err != nil {
		t.Fatal(err)
	}
	tpl.Labels["agents.x-k8s.io/sandbox-template-ref-hash"] = "01ca4eb9"
	if err := c.Update(ctx, &tpl); err != nil {
		t.Fatal(err)
	}
	before := tpl.ResourceVersion
	if _, err := p.EnsureAgent(ctx, a, network.SandboxNetwork{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, key, &tpl); err != nil {
		t.Fatal(err)
	}
	if tpl.Labels["agents.x-k8s.io/sandbox-template-ref-hash"] == "" || tpl.Labels[AgentLabel] != a.Name {
		t.Fatalf("labels after reconcile: %v", tpl.Labels)
	}
	if tpl.ResourceVersion != before {
		t.Fatal("a reconcile with nothing to change rewrote the template")
	}
}

// With runc, a root image keeps the default capabilities of a container, and
// CAP_NET_RAW among them: raw sockets, with which a sandbox could forge
// packets under the network policy. The template takes that one away, for
// every isolation level, and nothing else (an agent may be root in its
// sandbox and install what it needs).
func TestTemplateDropsRawSockets(t *testing.T) {
	for _, level := range []atalayav1.IsolationLevel{atalayav1.IsolationContainer, atalayav1.IsolationUserspaceKernel, atalayav1.IsolationMicroVM} {
		sc := TemplateSpec(agent(level), DefaultRuntimeClasses()[level], network.SandboxNetwork{}).PodTemplate.Spec.Containers[0].SecurityContext
		if sc == nil || sc.Capabilities == nil || !reflect.DeepEqual(sc.Capabilities.Drop, []corev1.Capability{"NET_RAW"}) {
			t.Fatalf("%s: the agent container keeps CAP_NET_RAW: %+v", level, sc)
		}
		if len(sc.Capabilities.Add) != 0 || (sc.Privileged != nil && *sc.Privileged) {
			t.Errorf("%s: the template gives the agent privileges: %+v", level, sc)
		}
	}
}

// A change of the agent (its image, its network) must reach the sandboxes
// that wait in the warm pool, not only the ones created afterwards: the pool
// replaces its unclaimed sandboxes when the template changes. With
// agent-sandbox's default a warm sandbox kept the old template until a
// session claimed it (seen in the lab: a pod that still ran the command the
// agent had before).
func TestWarmPoolReplacesStaleSandboxes(t *testing.T) {
	ctx := context.Background()
	c := testClient()
	p := &Provider{Client: c, Scheme: c.Scheme(), RuntimeClasses: DefaultRuntimeClasses()}
	a := agent(atalayav1.IsolationContainer)
	a.UID = "agent-uid"
	a.Spec.WarmPool.Replicas = 2
	strategy := func() extv1.SandboxWarmPoolUpdateStrategyType {
		t.Helper()
		if _, err := p.EnsureAgent(ctx, a, network.SandboxNetwork{}); err != nil {
			t.Fatal(err)
		}
		var pool extv1.SandboxWarmPool
		if err := c.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: a.Name}, &pool); err != nil {
			t.Fatal(err)
		}
		if pool.Spec.UpdateStrategy == nil {
			return ""
		}
		return pool.Spec.UpdateStrategy.Type
	}
	if got := strategy(); got != extv1.RecreateSandboxWarmPoolUpdateStrategyType {
		t.Fatalf("update strategy of a new pool: %q, want Recreate", got)
	}
	// A pool written before, or changed by hand, is brought back.
	var pool extv1.SandboxWarmPool
	if err := c.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: a.Name}, &pool); err != nil {
		t.Fatal(err)
	}
	pool.Spec.UpdateStrategy = &extv1.SandboxWarmPoolUpdateStrategy{Type: extv1.OnReplenishSandboxWarmPoolUpdateStrategyType}
	if err := c.Update(ctx, &pool); err != nil {
		t.Fatal(err)
	}
	if got := strategy(); got != extv1.RecreateSandboxWarmPoolUpdateStrategyType {
		t.Fatalf("update strategy after a reconcile: %q, want Recreate", got)
	}
}
