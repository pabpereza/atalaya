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

// Package agentsandbox implements provider.SandboxProvider on top of
// kubernetes-sigs/agent-sandbox v1.0.x. It is the only package allowed to
// import agent-sandbox types.
package agentsandbox

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	sandboxv1 "sigs.k8s.io/agent-sandbox/api/v1beta1"
	extv1 "sigs.k8s.io/agent-sandbox/extensions/api/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/provider"
)

const (
	// AgentLabel and SessionLabel tie runtime objects back to Atalaya objects.
	AgentLabel   = atalayav1.LabelAgent
	SessionLabel = atalayav1.LabelSession

	// GatewayAudience is the only audience of the token mounted in the sandbox:
	// the gateways accept it, the Kubernetes API does not.
	GatewayAudience = "atalaya-gateway"
	tokenMountPath  = "/var/run/atalaya"
	tokenTTLSeconds = 600

	// agentContainer is the name of the container the agent runs in.
	agentContainer = "agent"

	// DefaultListenGrace is how long a running sandbox may take to accept
	// connections on the agent port before its session is given for ready
	// anyway. It only delays agents that never listen (a container that runs
	// "sleep infinity", say); it is long enough for a slow agent to come up.
	DefaultListenGrace = 30 * time.Second
)

// Provider drives agent-sandbox.
type Provider struct {
	Client client.Client
	Scheme *runtime.Scheme
	// RuntimeClasses maps isolation levels to RuntimeClass names; an empty
	// name means the cluster default (runc).
	RuntimeClasses map[atalayav1.IsolationLevel]string
	// Reader reads the pod of a sandbox whose agent does not listen yet, to
	// know since when it runs. It may be an uncached reader: one Get by name.
	// Nil: a session is ready only when agent-sandbox says so.
	Reader client.Reader
	// ListenGrace overrides DefaultListenGrace when positive.
	ListenGrace time.Duration
	// Now is replaceable in tests; nil means time.Now.
	Now func() time.Time
}

var _ provider.SandboxProvider = (*Provider)(nil)

// AddToScheme registers the agent-sandbox types this provider uses.
func AddToScheme(s *runtime.Scheme) error {
	if err := sandboxv1.AddToScheme(s); err != nil {
		return err
	}
	return extv1.AddToScheme(s)
}

// DefaultRuntimeClasses is the default mapping of isolation levels to RuntimeClasses.
func DefaultRuntimeClasses() map[atalayav1.IsolationLevel]string {
	return map[atalayav1.IsolationLevel]string{
		atalayav1.IsolationContainer:       "",
		atalayav1.IsolationUserspaceKernel: "gvisor",
		atalayav1.IsolationMicroVM:         "kata",
	}
}

func (p *Provider) AgentObjects() []client.Object {
	return []client.Object{&corev1.ServiceAccount{}, &extv1.SandboxTemplate{}, &extv1.SandboxWarmPool{}}
}

func (p *Provider) SessionObjects() []client.Object { return []client.Object{&extv1.SandboxClaim{}} }

// withLabels sets the operator's labels and keeps the rest: agent-sandbox
// labels these objects too, and removing its labels makes both controllers
// rewrite the object for ever.
func withLabels(existing, ours map[string]string) map[string]string {
	if existing == nil {
		existing = map[string]string{}
	}
	for k, v := range ours {
		existing[k] = v
	}
	return existing
}

// EnsureAgent creates the agent's ServiceAccount, SandboxTemplate and SandboxWarmPool.
func (p *Provider) EnsureAgent(ctx context.Context, agent *atalayav1.Agent, net network.SandboxNetwork) (provider.AgentState, error) {
	rc, ok := p.RuntimeClasses[agent.Spec.Requirements.Isolation]
	if !ok {
		return provider.AgentState{}, fmt.Errorf("no RuntimeClass for isolation level %q", agent.Spec.Requirements.Isolation)
	}

	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, p.Client, sa, func() error {
		sa.Labels = withLabels(sa.Labels, map[string]string{AgentLabel: agent.Name})
		sa.AutomountServiceAccountToken = ptr.To(false)
		return controllerutil.SetControllerReference(agent, sa, p.Scheme)
	}); err != nil {
		return provider.AgentState{}, fmt.Errorf("service account: %w", err)
	}

	tpl := &extv1.SandboxTemplate{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, p.Client, tpl, func() error {
		tpl.Labels = withLabels(tpl.Labels, map[string]string{AgentLabel: agent.Name})
		tpl.Spec = TemplateSpec(agent, rc, net)
		return controllerutil.SetControllerReference(agent, tpl, p.Scheme)
	}); err != nil {
		return provider.AgentState{}, fmt.Errorf("sandbox template: %w", err)
	}

	pool := &extv1.SandboxWarmPool{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, p.Client, pool, func() error {
		pool.Labels = withLabels(pool.Labels, map[string]string{AgentLabel: agent.Name})
		pool.Spec.TemplateRef = extv1.SandboxTemplateRef{Name: tpl.Name}
		pool.Spec.Replicas = ptr.To(agent.Spec.WarmPool.Replicas)
		// A warm sandbox made from an earlier template must not wait for a
		// session: it would start with the image, the network environment or
		// the probes the agent had before. agent-sandbox's default
		// (OnReplenish) keeps such sandboxes until they are claimed; Recreate
		// replaces the unclaimed ones as soon as the template changes, and
		// never touches a sandbox a session holds.
		pool.Spec.UpdateStrategy = &extv1.SandboxWarmPoolUpdateStrategy{Type: extv1.RecreateSandboxWarmPoolUpdateStrategyType}
		return controllerutil.SetControllerReference(agent, pool, p.Scheme)
	}); err != nil {
		return provider.AgentState{}, fmt.Errorf("warm pool: %w", err)
	}
	return provider.AgentState{ReadySandboxes: pool.Status.ReadyReplicas}, nil
}

// TemplateSpec builds the sandbox template of an agent. The pod has no
// Kubernetes API token: only a short-lived projected token for the gateways.
// The pod is ready when the agent accepts connections on the agent port
// (listenProbe), and agent-sandbox takes the readiness of a sandbox, of a
// claim and of a warm pool replica from the pod's.
// agent-sandbox keeps one NetworkPolicy per template with exactly the rules
// of the given network, and claims cannot change the environment,
// so a session cannot point its sandbox away from the egress proxy.
func TemplateSpec(agent *atalayav1.Agent, runtimeClass string, net network.SandboxNetwork) extv1.SandboxTemplateSpec {
	podSpec := corev1.PodSpec{
		ServiceAccountName:           agent.Name,
		AutomountServiceAccountToken: ptr.To(false),
		// No service environment variables: the sandbox learns nothing about
		// the Services of its namespace.
		EnableServiceLinks: ptr.To(false),
		Containers: []corev1.Container{{
			Name:      "agent",
			Image:     agent.Spec.Image,
			Command:   agent.Spec.Command,
			Env:       net.Env,
			Resources: agent.Spec.Resources,
			// Every adapter the API knows ("a2a-native") serves on the agent port.
			ReadinessProbe: listenProbe(),
			// No raw sockets: with runc an image that runs as root would keep
			// CAP_NET_RAW, enough to forge ARP, neighbour discovery or source
			// addresses under the network policy. Nothing else is taken away:
			// what an agent may do inside its own sandbox (install packages
			// as root, say) is not this layer's business.
			SecurityContext: &corev1.SecurityContext{
				Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"NET_RAW"}},
			},
			VolumeMounts: []corev1.VolumeMount{{
				Name: "atalaya-token", MountPath: tokenMountPath, ReadOnly: true,
			}},
		}},
		Volumes: []corev1.Volume{{
			Name: "atalaya-token",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					Path: "token", Audience: GatewayAudience, ExpirationSeconds: ptr.To[int64](tokenTTLSeconds),
				}}},
			}},
		}},
	}
	if runtimeClass != "" {
		podSpec.RuntimeClassName = ptr.To(runtimeClass)
	}
	// Only set by network providers that give the sandbox a restricted DNS.
	podSpec.DNSConfig = net.DNSConfig
	return extv1.SandboxTemplateSpec{
		SandboxBlueprint: sandboxv1.SandboxBlueprint{
			PodTemplate: sandboxv1.PodTemplate{
				ObjectMeta: sandboxv1.PodMetadata{Labels: map[string]string{AgentLabel: agent.Name}},
				Spec:       podSpec,
			},
		},
		// The policy is never nil: with a nil policy agent-sandbox would apply
		// its own default, which allows the public internet.
		NetworkPolicyManagement: extv1.NetworkPolicyManagementManaged,
		NetworkPolicy:           &extv1.NetworkPolicySpec{Ingress: net.Ingress, Egress: net.Egress},
		EnvVarsInjectionPolicy:  extv1.EnvVarsInjectionPolicyDisallowed,
	}
}

// listenProbe makes the kubelet wait for the agent to accept TCP connections
// before the pod is ready. The container starts a moment before the agent
// listens; without the probe a session was "Working", and its first message
// sent, while the connection was still refused. The period is the shortest
// the kubelet has, so a sandbox is not held back for longer than a second
// after its agent is up; nothing is sent to the agent.
func listenProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler:     corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(gateway.AgentPort)}},
		PeriodSeconds:    1,
		TimeoutSeconds:   1,
		SuccessThreshold: 1,
		FailureThreshold: 3,
	}
}

// EnsureSession claims a sandbox from the agent's warm pool.
func (p *Provider) EnsureSession(ctx context.Context, session *atalayav1.AgentSession, agent *atalayav1.Agent) (provider.SessionState, error) {
	claim := &extv1.SandboxClaim{ObjectMeta: metav1.ObjectMeta{Name: session.Name, Namespace: session.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, p.Client, claim, func() error {
		claim.Labels = withLabels(claim.Labels, map[string]string{AgentLabel: agent.Name, SessionLabel: session.Name})
		claim.Spec.WarmPoolRef = extv1.SandboxWarmPoolRef{Name: agent.Name}
		return controllerutil.SetControllerReference(session, claim, p.Scheme)
	}); err != nil {
		return provider.SessionState{}, fmt.Errorf("sandbox claim: %w", err)
	}
	ready := apimeta.FindStatusCondition(claim.Status.Conditions, string(sandboxv1.SandboxConditionReady))
	st := provider.SessionState{Sandbox: claim.Status.SandboxStatus.Name}
	if ips := claim.Status.SandboxStatus.PodIPs; len(ips) > 0 {
		st.Address = ips[0]
	}
	switch {
	case ready == nil:
		st.Message = "waiting for the sandbox"
	case ready.Status == metav1.ConditionTrue:
		st.Ready = true
	default:
		st.Message = fmt.Sprintf("%s: %s", ready.Reason, ready.Message)
		if err := p.afterListenGrace(ctx, session.Namespace, &st); err != nil {
			return provider.SessionState{}, err
		}
	}
	return st, nil
}

// afterListenGrace decides about a sandbox that agent-sandbox does not report
// ready. If its agent container has been running for the grace period and
// still does not accept connections, the session is given for ready all the
// same: an agent that never listens can still be run, attached to and
// observed, it just cannot be talked to. Until then it asks to be called
// again when the grace period ends, because no event will tell.
func (p *Provider) afterListenGrace(ctx context.Context, namespace string, st *provider.SessionState) error {
	if p.Reader == nil || st.Sandbox == "" {
		return nil
	}
	// agent-sandbox names the pod after its sandbox.
	var pod corev1.Pod
	if err := p.Reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: st.Sandbox}, &pod); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("pod of sandbox %s: %w", st.Sandbox, err)
	}
	since, running := runningSince(&pod)
	if !running {
		return nil
	}
	grace, now := p.ListenGrace, time.Now
	if grace <= 0 {
		grace = DefaultListenGrace
	}
	if p.Now != nil {
		now = p.Now
	}
	if waited := now().Sub(since); waited < grace {
		st.Message = fmt.Sprintf("the sandbox is running; waiting for the agent to accept connections on port %d", gateway.AgentPort)
		st.RetryAfter = grace - waited
		return nil
	}
	st.Ready = true
	st.Message = fmt.Sprintf("the agent does not accept connections on port %d after %s: the session runs but cannot be talked to", gateway.AgentPort, grace)
	if st.Address == "" {
		st.Address = pod.Status.PodIP
	}
	return nil
}

// runningSince tells since when the agent container of a pod has been
// running without interruption. A pod that is going away, or whose container
// is waiting (a crash loop) or has ended, is not running.
func runningSince(pod *corev1.Pod) (time.Time, bool) {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return time.Time{}, false
	}
	for _, c := range pod.Status.ContainerStatuses {
		if c.Name == agentContainer && c.State.Running != nil {
			return c.State.Running.StartedAt.Time, true
		}
	}
	return time.Time{}, false
}

// ReleaseSession deletes the session's claim; agent-sandbox removes its sandbox.
func (p *Provider) ReleaseSession(ctx context.Context, session *atalayav1.AgentSession) error {
	claim := &extv1.SandboxClaim{ObjectMeta: metav1.ObjectMeta{Name: session.Name, Namespace: session.Namespace}}
	if err := p.Client.Delete(ctx, claim); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// SessionOfPod returns the session whose sandbox a pod is. It follows the
// chain pod -> SandboxClaim -> session label, and checks it in both
// directions: the pod must carry the claim's UID and the claim must name the
// pod's sandbox. Warm pods that nobody has claimed are refused.
func SessionOfPod(ctx context.Context, r client.Reader, pod *corev1.Pod) (string, error) {
	claimName := pod.Annotations[extv1.SandboxClaimNameAnnotation]
	if claimName == "" {
		return "", fmt.Errorf("pod %s/%s is not claimed", pod.Namespace, pod.Name)
	}
	var claim extv1.SandboxClaim
	if err := r.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: claimName}, &claim); err != nil {
		return "", fmt.Errorf("claim %s of pod %s/%s: %w", claimName, pod.Namespace, pod.Name, err)
	}
	if claim.DeletionTimestamp != nil {
		return "", fmt.Errorf("claim %s/%s is being deleted", claim.Namespace, claim.Name)
	}
	if uid := pod.Labels[extv1.SandboxIDLabel]; uid == "" || uid != string(claim.UID) {
		return "", fmt.Errorf("pod %s/%s does not belong to the current claim %s", pod.Namespace, pod.Name, claimName)
	}
	sandbox := ""
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "Sandbox" && ref.Controller != nil && *ref.Controller {
			sandbox = ref.Name
		}
	}
	if sandbox == "" || claim.Status.SandboxStatus.Name != sandbox {
		return "", fmt.Errorf("claim %s/%s is not bound to the sandbox of pod %s", claim.Namespace, claim.Name, pod.Name)
	}
	session := claim.Labels[SessionLabel]
	owner := metav1.GetControllerOf(&claim)
	if session == "" || owner == nil || owner.Kind != "AgentSession" || owner.Name != session {
		return "", fmt.Errorf("claim %s/%s was not created for a session", claim.Namespace, claim.Name)
	}
	return session, nil
}

// ClaimObjects lists the types SessionOfPod reads, for whoever builds the cache.
func ClaimObjects() []client.Object { return []client.Object{&extv1.SandboxClaim{}} }
