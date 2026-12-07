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

// Package agentgateway implements gateway.Gateway on agentgateway v1.7.x with
// its own controller: Gateway API objects plus agentgateway's
// AgentgatewayBackend, AgentgatewayPolicy and AgentgatewayParameters. It is
// the only package that knows those kinds (and, in the extmcp subpackage,
// agentgateway's ExtMcp protocol).
//
// The objects are written as unstructured data with server-side apply, so the
// operator does not import agentgateway's Go module and never fights the
// defaults the API server adds.
package agentgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
	"github.com/pabpereza/atalaya/internal/gateway/agentgateway/extmcp"
	"github.com/pabpereza/atalaya/internal/gateway/agentgateway/llm"
	"github.com/pabpereza/atalaya/internal/httpconn"
	"github.com/pabpereza/atalaya/internal/secrets"
	"github.com/pabpereza/atalaya/internal/sshexec"
)

// Name of the implementation.
const Name = "agentgateway"

// fieldOwner is the server-side apply manager of everything written here.
const fieldOwner = "atalaya-operator"

const (
	gatewayAPIGroup   = "gateway.networking.k8s.io"
	gatewayAPIVersion = gatewayAPIGroup + "/v1"
	agwGroup          = "agentgateway.dev"
	agwVersion        = agwGroup + "/v1alpha1"
	gatewayClass      = "agentgateway"
)

// The operator writes these kinds only in the platform namespace.
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,namespace=atalaya-system,resources=gateways;httproutes,verbs=get;create;patch;delete
// +kubebuilder:rbac:groups=agentgateway.dev,namespace=atalaya-system,resources=agentgatewaybackends;agentgatewaypolicies;agentgatewayparameters,verbs=get;create;patch;delete

// Config locates the gateway and the decision service.
type Config struct {
	// Namespace is the platform namespace: the gateway, its routes and the
	// Secrets with the credentials it adds all live there.
	Namespace string
	// GatewayName names the Gateway; agentgateway gives its Service the same name.
	GatewayName string
	// Port the sandboxes call, on the Service and on the gateway pods.
	Port int32
	// DecisionService and DecisionPort locate the decision service.
	DecisionService string
	DecisionPort    int32
	// HoldTimeout is how long the gateway waits for the decision service,
	// which holds calls that need approval. It must exceed the
	// longest approval the decision service accepts.
	HoldTimeout time.Duration
	// ModelTimeout is how long a model may take to start answering.
	ModelTimeout time.Duration
	// DecisionHTTPPort is where the decision service authorizes model calls
	// (session, model and budget) before they reach a provider.
	DecisionHTTPPort int32
	// MaxModelRequest is the largest body of a model call, in bytes: the
	// gateway buffers it to show it to the decision service.
	MaxModelRequest int64
	// SSHConnectorService and HTTPConnectorService are the platform's own MCP
	// servers behind the connectors of type ssh and http, on ConnectorPort.
	SSHConnectorService  string
	HTTPConnectorService string
	ConnectorPort        int32
	// ConnectorTimeout is how long the gateway waits for one of them to
	// answer a call: longer than the longest command or request they run.
	ConnectorTimeout time.Duration
}

// DefaultConfig is the layout of config/default.
func DefaultConfig(platformNamespace string) Config {
	return Config{
		Namespace:       platformNamespace,
		GatewayName:     "atalaya-gateway",
		Port:            8080,
		DecisionService: "atalaya-pdp",
		DecisionPort:    9001,
		HoldTimeout:     30 * time.Minute,
		ModelTimeout:    5 * time.Minute,

		DecisionHTTPPort:     9002,
		MaxModelRequest:      4 << 20,
		SSHConnectorService:  "atalaya-ssh-connector",
		HTTPConnectorService: "atalaya-http-connector",
		ConnectorPort:        8080,
		ConnectorTimeout:     2 * time.Minute,
	}
}

// Gateway writes the configuration of agentgateway.
type Gateway struct {
	Client client.Client
	Config Config
}

var _ gateway.Gateway = (*Gateway)(nil)

func (g *Gateway) Name() string { return Name }

// object builds an unstructured object in the platform namespace.
func (g *Gateway) object(apiVersion, kind, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata": map[string]any{
			"name":      name,
			"namespace": g.Config.Namespace,
			"labels":    map[string]any{"app.kubernetes.io/managed-by": fieldOwner},
		},
		"spec": spec,
	}}
	return u
}

// ownedBy makes the object disappear with its owner. A cluster-scoped owner
// may own namespaced objects.
func ownedBy(u *unstructured.Unstructured, owner client.Object, kind string) *unstructured.Unstructured {
	meta := u.Object["metadata"].(map[string]any)
	meta["ownerReferences"] = []any{map[string]any{
		"apiVersion": atalayav1.GroupVersion.String(), "kind": kind,
		"name": owner.GetName(), "uid": string(owner.GetUID()), "controller": true,
	}}
	return u
}

// apply writes the object with server-side apply: no change, no write.
func (g *Gateway) apply(ctx context.Context, u *unstructured.Unstructured) error {
	err := g.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(fieldOwner), client.ForceOwnership)
	if apimeta.IsNoMatchError(err) {
		return fmt.Errorf("the cluster does not serve %s %s: is agentgateway installed? (%w)", u.GetAPIVersion(), u.GetKind(), err)
	}
	if err != nil {
		return fmt.Errorf("%s %s/%s: %w", u.GetKind(), u.GetNamespace(), u.GetName(), err)
	}
	return nil
}

func (g *Gateway) remove(ctx context.Context, apiVersion, kind, name string) error {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace(g.Config.Namespace)
	u.SetName(name)
	if err := g.Client.Delete(ctx, u); err != nil && !apierrors.IsNotFound(err) && !apimeta.IsNoMatchError(err) {
		return err
	}
	return nil
}

func (g *Gateway) get(ctx context.Context, apiVersion, kind, name string) (*unstructured.Unstructured, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.FromAPIVersionAndKind(apiVersion, kind))
	err := g.Client.Get(ctx, client.ObjectKey{Namespace: g.Config.Namespace, Name: name}, u)
	return u, err
}

// --- the platform's own gateway -------------------------------------------------

const (
	tokenPolicyName = "atalaya-sandbox-token"
	holdPolicyName  = "atalaya-decision-hold"
)

// PlatformObjects renders the gateway itself: its pods and Service, the
// listener for the sandboxes, the verification of their tokens and the
// patience with the decision service.
func (g *Gateway) PlatformObjects(issuer gateway.TokenIssuer) []*unstructured.Unstructured {
	gatewayRef := map[string]any{"group": gatewayAPIGroup, "kind": "Gateway", "name": g.Config.GatewayName}
	return []*unstructured.Unstructured{
		// The gateway's pods must pass the "restricted" pod security level of
		// the platform namespace, and its Service stays inside the cluster.
		g.object(agwVersion, "AgentgatewayParameters", g.Config.GatewayName, map[string]any{
			"logging": map[string]any{"format": "json"},
			"deployment": map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
				"securityContext": map[string]any{"seccompProfile": map[string]any{"type": "RuntimeDefault"}},
			}}}},
			"service": map[string]any{"spec": map[string]any{"type": "ClusterIP"}},
		}),
		g.object(gatewayAPIVersion, "Gateway", g.Config.GatewayName, map[string]any{
			"gatewayClassName": gatewayClass,
			"infrastructure": map[string]any{
				// The NetworkPolicy of every sandbox lets it reach pods with this label.
				"labels":        map[string]any{atalayav1.LabelComponent: atalayav1.ComponentGateway},
				"parametersRef": map[string]any{"group": agwGroup, "kind": "AgentgatewayParameters", "name": g.Config.GatewayName},
			},
			"listeners": []any{map[string]any{
				"name": "sandboxes", "protocol": "HTTP", "port": int64(g.Config.Port),
				// Only routes of the platform namespace: nobody else can add a way through.
				"allowedRoutes": map[string]any{"namespaces": map[string]any{"from": "Same"}},
			}},
		}),
		// Every request needs a token of the cluster with the gateways'
		// audience. Strict: the default of agentgateway's own
		// configuration file lets requests without a token through.
		g.object(agwVersion, "AgentgatewayPolicy", tokenPolicyName, map[string]any{
			"targetRefs": []any{gatewayRef},
			"traffic": map[string]any{"jwtAuthentication": map[string]any{
				"mode": "Strict",
				"providers": []any{map[string]any{
					"issuer":    issuer.Issuer,
					"audiences": []any{issuer.Audience},
					"jwks":      map[string]any{"inline": issuer.JWKS},
				}},
			}},
		}),
		// A call that waits for a person waits inside the decision service;
		// without this the gateway would give up on it.
		g.object(agwVersion, "AgentgatewayPolicy", holdPolicyName, map[string]any{
			"targetRefs": []any{map[string]any{"group": "", "kind": "Service", "name": g.Config.DecisionService}},
			"backend":    map[string]any{"http": map[string]any{"requestTimeout": duration(g.Config.HoldTimeout)}},
		}),
	}
}

// EnsurePlatform applies PlatformObjects.
func (g *Gateway) EnsurePlatform(ctx context.Context, issuer gateway.TokenIssuer) error {
	if issuer.Issuer == "" || issuer.Audience == "" {
		return fmt.Errorf("token issuer and audience are required: the gateway must never accept unverified callers")
	}
	var keys struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal([]byte(issuer.JWKS), &keys); err != nil || len(keys.Keys) == 0 {
		return fmt.Errorf("the cluster's signing keys are not a key set with at least one key")
	}
	for _, u := range g.PlatformObjects(issuer) {
		if err := g.apply(ctx, u); err != nil {
			return err
		}
	}
	return nil
}

// --- connectors ---------------------------------------------------------------------

func connectorObject(name string) string { return "connector-" + name }

func modelObject(name string) string { return "model-" + name }

// maxName leaves room for the prefixes above, and for the one of the synced
// credential, in an object name (253).
const maxName = 230

func checkName(name string) error {
	if len(name) > maxName {
		return &gateway.InvalidError{Problem: fmt.Sprintf("the name is longer than %d characters", maxName)}
	}
	return nil
}

// endpoint is a URL split the way agentgateway wants it.
type endpoint struct {
	host string
	port int64
	path string
	tls  bool
}

func parseEndpoint(raw string) (endpoint, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return endpoint{}, &gateway.InvalidError{Problem: fmt.Sprintf("url %q: %v", raw, err)}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return endpoint{}, &gateway.InvalidError{Problem: fmt.Sprintf("url %q: only http and https are served", raw)}
	}
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return endpoint{}, &gateway.InvalidError{Problem: fmt.Sprintf("url %q: it must be scheme://host[:port][/path], without credentials, query or fragment", raw)}
	}
	e := endpoint{host: u.Hostname(), path: u.EscapedPath(), tls: u.Scheme == "https", port: 80}
	if e.tls {
		e.port = 443
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseInt(p, 10, 32)
		if err != nil || n < 1 || n > 65535 {
			return endpoint{}, &gateway.InvalidError{Problem: fmt.Sprintf("url %q: invalid port", raw)}
		}
		e.port = n
	}
	return e, nil
}

// credential renders the gateway's "auth" block: which Secret of the platform
// namespace holds the credential and where it goes in the outgoing request.
// The operator never reads the Secret; only the gateway does.
//
// A credential kept in a Secret of the platform namespace is used where it
// is. One kept in OpenBao, or one that must be encoded first (basic), is
// taken from the copy the secret-sync component keeps for its owner.
func credential(ref atalayav1.SecretRef, kind atalayav1.CredentialInjectionType, name, ownerKind, owner string) (map[string]any, error) {
	var source map[string]any
	switch store := secrets.StoreOf(ref); {
	case secrets.NeedsSync(ref, kind):
		if store == atalayav1.SecretStoreKubernetes && ref.Key == "" {
			return nil, &gateway.InvalidError{Problem: "secretRef.key is required with store \"kubernetes\": it names the key of the Secret that holds the credential"}
		}
		source = map[string]any{"name": secrets.SyncedName(ownerKind, owner), "key": secrets.SyncedKey}
	case store == atalayav1.SecretStoreKubernetes:
		if ref.Key == "" {
			return nil, &gateway.InvalidError{Problem: "secretRef.key is required with store \"kubernetes\": it names the key of the Secret that holds the credential"}
		}
		source = map[string]any{"name": ref.Path, "key": ref.Key}
	default:
		return nil, &gateway.NotSupportedError{What: fmt.Sprintf("secretRef store %q", store)}
	}
	auth := map[string]any{"secretRef": source}
	switch kind {
	case "", atalayav1.InjectBearer:
		// agentgateway's default: "Authorization: Bearer <credential>".
	case atalayav1.InjectHeader:
		auth["location"] = map[string]any{"header": map[string]any{"name": name}}
	case atalayav1.InjectQuery:
		auth["location"] = map[string]any{"queryParameter": map[string]any{"name": name}}
	case atalayav1.InjectBasic:
		// The synced copy already holds base64("user:password").
		auth["location"] = map[string]any{"header": map[string]any{"name": "Authorization", "prefix": "Basic "}}
	default:
		return nil, &gateway.InvalidError{Problem: fmt.Sprintf("unknown credential injection type %q", kind)}
	}
	return auth, nil
}

// celString writes a string as a CEL literal.
func celString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// guardrails sends every MCP method of a connector to the decision service.
func (g *Gateway) guardrails(connector string) map[string]any {
	return map[string]any{"mcp": map[string]any{"guardrails": map[string]any{"processors": []any{map[string]any{
		// Every method goes to the decision service before it reaches the
		// server. Three methods can only be consulted on the way back; the
		// decision service refuses them there. The tool list is consulted
		// both ways: on the way back the decision service takes out the tools
		// the agent has no grant for.
		"methods": map[string]any{
			"*":                     "Request",
			"tools/list":            "Full",
			"resources/subscribe":   "Response",
			"resources/unsubscribe": "Response",
			"completion/complete":   "Response",
		},
		"remote": map[string]any{
			"backendRef":  map[string]any{"name": g.Config.DecisionService, "port": int64(g.Config.DecisionPort)},
			"failureMode": "FailClosed",
			// The decision service needs no header to decide: the token stays in
			// the gateway. The trace context goes along so that its decision
			// shows in the trace of the agent's call (telemetry only).
			"allowedRequestHeaders": []any{":path", "traceparent"},
			// The connector of this route and the claims of the token the
			// gateway has just verified (CEL expressions).
			"metadata": map[string]any{
				extmcp.MetadataConnector:      celString(connector),
				extmcp.MetadataNamespace:      `jwt["kubernetes.io"]["namespace"]`,
				extmcp.MetadataPod:            `jwt["kubernetes.io"]["pod"]["name"]`,
				extmcp.MetadataPodUID:         `jwt["kubernetes.io"]["pod"]["uid"]`,
				extmcp.MetadataServiceAccount: `jwt["kubernetes.io"]["serviceaccount"]["name"]`,
			},
		},
	}}}}}
}

// ConnectorObjects renders what serves a connector: the backend, with the
// consultation of the decision service, and its route. An mcp connector goes
// to its remote server with its credential added; ssh and http connectors go
// to the platform's own MCP servers, which hold no credential in the gateway.
func (g *Gateway) ConnectorObjects(c *atalayav1.Connector) ([]*unstructured.Unstructured, error) {
	if err := checkName(c.Name); err != nil {
		return nil, err
	}
	var target map[string]any
	policies := g.guardrails(c.Name)
	switch {
	case c.Spec.Type == atalayav1.ConnectorMCP && c.Spec.MCP != nil:
		ep, err := parseEndpoint(c.Spec.MCP.URL)
		if err != nil {
			return nil, err
		}
		if ep.path == "" {
			ep.path = "/"
		}
		target = map[string]any{"host": ep.host, "port": ep.port, "path": ep.path, "protocol": "StreamableHTTP"}
		targetPolicies := map[string]any{}
		if ep.tls {
			targetPolicies["tls"] = map[string]any{"sni": ep.host}
		}
		if auth := c.Spec.MCP.Auth; auth != nil {
			block, err := credential(auth.SecretRef, auth.Type, auth.Name, secrets.OwnerConnector, c.Name)
			if err != nil {
				return nil, err
			}
			targetPolicies["auth"] = block
		}
		if len(targetPolicies) > 0 {
			target["policies"] = targetPolicies
		}
	case c.Spec.Type == atalayav1.ConnectorSSH && c.Spec.SSH != nil:
		// Checked with the code that will run it: what cannot be compiled is
		// reported on the Connector instead of failing at the first call.
		if _, err := sshexec.Compile(c.Spec.SSH); err != nil {
			return nil, &gateway.InvalidError{Problem: "ssh: " + err.Error()}
		}
		if g.Config.SSHConnectorService == "" {
			return nil, &gateway.NotSupportedError{What: "connector type \"ssh\" (no SSH connector is deployed)"}
		}
		target = g.platformTarget(g.Config.SSHConnectorService, c.Name)
		policies["http"] = map[string]any{"requestTimeout": duration(g.Config.ConnectorTimeout)}
	case c.Spec.Type == atalayav1.ConnectorHTTP && c.Spec.HTTP != nil:
		if err := httpconn.Validate(c.Spec.HTTP); err != nil {
			return nil, &gateway.InvalidError{Problem: "http: " + err.Error()}
		}
		if auth := c.Spec.HTTP.Auth; auth != nil && secrets.StoreOf(auth.SecretRef) != atalayav1.SecretStoreOpenBao {
			return nil, &gateway.NotSupportedError{What: fmt.Sprintf("secretRef store %q for http connectors (their credential is read from OpenBao for each request)", auth.SecretRef.Store)}
		}
		if g.Config.HTTPConnectorService == "" {
			return nil, &gateway.NotSupportedError{What: "connector type \"http\" (no HTTP connector is deployed)"}
		}
		target = g.platformTarget(g.Config.HTTPConnectorService, c.Name)
		policies["http"] = map[string]any{"requestTimeout": duration(g.Config.ConnectorTimeout)}
	default:
		return nil, &gateway.InvalidError{Problem: fmt.Sprintf("connector type %q without its block", c.Spec.Type)}
	}

	name := connectorObject(c.Name)
	backend := ownedBy(g.object(agwVersion, "AgentgatewayBackend", name, map[string]any{
		"mcp": map[string]any{
			"targets": []any{map[string]any{"name": c.Name, "static": target}},
			// One connector, one server: tool names reach the agent and the
			// decision service exactly as the server names them.
			"prefixMode": "Never",
		},
		"policies": policies,
	}), c, "Connector")
	return []*unstructured.Unstructured{backend, ownedBy(g.route(name, gateway.ConnectorPath(c.Name)), c, "Connector")}, nil
}

// platformTarget is the MCP endpoint of a connector served by one of the
// platform's own components.
func (g *Gateway) platformTarget(service, connector string) map[string]any {
	return map[string]any{
		"host": service + "." + g.Config.Namespace + ".svc", "port": int64(g.Config.ConnectorPort),
		"path": gateway.ConnectorPath(connector) + "/mcp", "protocol": "StreamableHTTP",
	}
}

// route sends a path prefix of the gateway to the backend of the same name.
func (g *Gateway) route(name, path string) *unstructured.Unstructured {
	return g.object(gatewayAPIVersion, "HTTPRoute", name, map[string]any{
		"parentRefs": []any{map[string]any{"name": g.Config.GatewayName}},
		"rules": []any{map[string]any{
			"matches":     []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": path}}},
			"backendRefs": []any{map[string]any{"group": agwGroup, "kind": "AgentgatewayBackend", "name": name}},
		}},
	})
}

// EnsureConnector applies ConnectorObjects and reports whether agentgateway accepted them.
func (g *Gateway) EnsureConnector(ctx context.Context, c *atalayav1.Connector) (gateway.Status, error) {
	objects, err := g.ConnectorObjects(c)
	if err != nil {
		// Not served (any more): nothing of it may stay behind.
		name := connectorObject(c.Name)
		if rerr := g.remove(ctx, gatewayAPIVersion, "HTTPRoute", name); rerr != nil {
			return gateway.Status{}, rerr
		}
		if rerr := g.remove(ctx, agwVersion, "AgentgatewayBackend", name); rerr != nil {
			return gateway.Status{}, rerr
		}
		return gateway.Status{}, err
	}
	for _, u := range objects {
		if err := g.apply(ctx, u); err != nil {
			return gateway.Status{}, err
		}
	}
	return g.served(ctx, connectorObject(c.Name), gateway.ConnectorPath(c.Name)+"/mcp")
}

// --- model providers ----------------------------------------------------------------

// ModelProviderObjects renders what serves a model provider: the backend with
// the provider's key, its route, and who may use it.
func (g *Gateway) ModelProviderObjects(p *atalayav1.ModelProvider, callers []gateway.ModelCaller) ([]*unstructured.Unstructured, error) {
	if err := checkName(p.Name); err != nil {
		return nil, err
	}
	provider := map[string]any{}
	switch p.Spec.Type {
	case atalayav1.ModelProviderOpenAI, atalayav1.ModelProviderOpenAICompatible:
		provider["openai"] = map[string]any{}
	case atalayav1.ModelProviderAnthropic:
		provider["anthropic"] = map[string]any{}
	default:
		return nil, &gateway.NotSupportedError{What: fmt.Sprintf("model provider type %q", p.Spec.Type)}
	}
	policies := map[string]any{
		"http": map[string]any{"requestTimeout": duration(g.Config.ModelTimeout)},
	}
	if p.Spec.URL != "" {
		ep, err := parseEndpoint(p.Spec.URL)
		if err != nil {
			return nil, err
		}
		provider["host"], provider["port"] = ep.host, ep.port
		if prefix := strings.TrimRight(ep.path, "/"); prefix != "" {
			provider["pathPrefix"] = prefix
		}
		if ep.tls {
			policies["tls"] = map[string]any{"sni": ep.host}
		}
	} else if p.Spec.Type == atalayav1.ModelProviderOpenAICompatible {
		return nil, &gateway.InvalidError{Problem: "url is required for an openai-compatible provider"}
	}
	if p.Spec.Auth != nil {
		block, err := credential(p.Spec.Auth.SecretRef, atalayav1.InjectBearer, "", secrets.OwnerModel, p.Name)
		if err != nil {
			return nil, err
		}
		policies["auth"] = block
	}

	// Only the agents that declare this provider may call it. The token is
	// already verified when this runs, so "sub" can be trusted.
	subjects := make([]string, 0, len(callers))
	for _, c := range callers {
		subjects = append(subjects, celString(c.Subject()))
	}
	sort.Strings(subjects)
	allowed := "false"
	if len(subjects) > 0 {
		allowed = "jwt.sub in [" + strings.Join(subjects, ", ") + "]"
	}

	name := modelObject(p.Name)
	backend := ownedBy(g.object(agwVersion, "AgentgatewayBackend", name, map[string]any{
		"ai":       map[string]any{"provider": provider},
		"policies": policies,
	}), p, "ModelProvider")
	// Who is calling, for the decision service: the claims of the verified token.
	claims := map[string]string{
		llm.HeaderProvider:       celString(p.Name),
		llm.HeaderNamespace:      `jwt["kubernetes.io"]["namespace"]`,
		llm.HeaderPod:            `jwt["kubernetes.io"]["pod"]["name"]`,
		llm.HeaderPodUID:         `jwt["kubernetes.io"]["pod"]["uid"]`,
		llm.HeaderServiceAccount: `jwt["kubernetes.io"]["serviceaccount"]["name"]`,
	}
	headers := map[string]any{}
	for k, v := range claims {
		headers[k] = v
	}
	// One usage report per call and direction, sent when the call ends with
	// the tokens the provider counted.
	usage := func(direction, cost string) map[string]any {
		return map[string]any{
			"unit": "Tokens", "cost": cost,
			"entries": []any{
				map[string]any{"name": llm.EntryDirection, "expression": celString(direction)},
				map[string]any{"name": llm.EntryProvider, "expression": celString(p.Name)},
				map[string]any{"name": llm.EntryNamespace, "expression": claims[llm.HeaderNamespace]},
				map[string]any{"name": llm.EntryPod, "expression": claims[llm.HeaderPod]},
				map[string]any{"name": llm.EntryPodUID, "expression": claims[llm.HeaderPodUID]},
				map[string]any{"name": llm.EntryModel, "expression": "llm.requestModel"},
			},
		}
	}
	decisionService := func(port int32) map[string]any {
		return map[string]any{"name": g.Config.DecisionService, "port": int64(port)}
	}
	access := ownedBy(g.object(agwVersion, "AgentgatewayPolicy", name, map[string]any{
		"targetRefs": []any{map[string]any{"group": gatewayAPIGroup, "kind": "HTTPRoute", "name": name}},
		"traffic": map[string]any{
			"authorization": map[string]any{
				"action": "Allow",
				"policy": map[string]any{"matchExpressions": []any{allowed}},
			},
			// Then the decision service: the session must be active, the model
			// one of the provider's, and no budget of the agent exhausted. It
			// sees the body, which names the model. Fails closed.
			"extAuth": map[string]any{
				"backendRef":  decisionService(g.Config.DecisionHTTPPort),
				"failureMode": "FailClosed",
				"forwardBody": map[string]any{"maxSize": g.Config.MaxModelRequest},
				"http": map[string]any{
					"path":              celString(llm.AuthorizePath),
					"addRequestHeaders": headers,
					// Not even the sandbox's token goes to the decision service.
					"allowedRequestHeaders": []any{"content-type"},
				},
			},
			// And, once the provider has answered, what the call used.
			"rateLimit": map[string]any{"global": map[string]any{
				"backendRef":  decisionService(g.Config.DecisionPort),
				"domain":      llm.Domain,
				"failureMode": "FailClosed",
				"descriptors": []any{usage(llm.DirectionInput, "llm.inputTokens"), usage(llm.DirectionOutput, "llm.outputTokens")},
			}},
		},
	}), p, "ModelProvider")
	// The access policy goes first: the route must never exist without it.
	return []*unstructured.Unstructured{access, backend, ownedBy(g.route(name, gateway.ModelProviderPath(p.Name)), p, "ModelProvider")}, nil
}

// EnsureModelProvider applies ModelProviderObjects and reports whether agentgateway accepted them.
func (g *Gateway) EnsureModelProvider(ctx context.Context, p *atalayav1.ModelProvider, callers []gateway.ModelCaller) (gateway.Status, error) {
	objects, err := g.ModelProviderObjects(p, callers)
	if err != nil {
		name := modelObject(p.Name)
		for _, kind := range []struct{ apiVersion, kind string }{
			{gatewayAPIVersion, "HTTPRoute"}, {agwVersion, "AgentgatewayBackend"}, {agwVersion, "AgentgatewayPolicy"},
		} {
			if rerr := g.remove(ctx, kind.apiVersion, kind.kind, name); rerr != nil {
				return gateway.Status{}, rerr
			}
		}
		return gateway.Status{}, err
	}
	for _, u := range objects {
		if err := g.apply(ctx, u); err != nil {
			return gateway.Status{}, err
		}
	}
	return g.served(ctx, modelObject(p.Name), gateway.ModelProviderPath(p.Name))
}

// --- what agentgateway says about it ------------------------------------------------

// served reads back the backend and the route of the given name and turns
// agentgateway's conditions into a Status.
func (g *Gateway) served(ctx context.Context, name, path string) (gateway.Status, error) {
	st := gateway.Status{Path: path}
	backend, err := g.get(ctx, agwVersion, "AgentgatewayBackend", name)
	if err != nil {
		return st, err
	}
	route, err := g.get(ctx, gatewayAPIVersion, "HTTPRoute", name)
	if err != nil {
		return st, err
	}

	// agentgateway reports problems it can work around (a Secret that does
	// not exist yet, say) as Accepted=True with a reason other than
	// "Accepted": the backend is there, but calls through it would fail.
	accepted := condition(backend.Object, backend.GetGeneration(), "status", "conditions")("Accepted")
	switch {
	case accepted == nil:
		st.Reason, st.Message = gateway.ReasonPending, "waiting for agentgateway to accept the backend"
		return st, nil
	case accepted.status != "True" || accepted.reason != "Accepted":
		st.Reason, st.Message = gateway.ReasonRejected, "agentgateway: "+accepted.message
		return st, nil
	}

	parents, _, _ := unstructured.NestedSlice(route.Object, "status", "parents")
	for _, p := range parents {
		parent, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if ref, _, _ := unstructured.NestedString(parent, "parentRef", "name"); ref != g.Config.GatewayName {
			continue
		}
		find := condition(parent, route.GetGeneration(), "conditions")
		for _, typ := range []string{"Accepted", "ResolvedRefs"} {
			c := find(typ)
			if c == nil {
				st.Reason, st.Message = gateway.ReasonPending, "waiting for agentgateway to accept the route"
				return st, nil
			}
			if c.status != "True" {
				st.Reason, st.Message = gateway.ReasonRejected, fmt.Sprintf("agentgateway: route %s=%s: %s %s", typ, c.status, c.reason, c.message)
				return st, nil
			}
		}
		st.Ready, st.Reason, st.Message = true, gateway.ReasonProgrammed, "served by the gateway at "+path
		return st, nil
	}
	st.Reason, st.Message = gateway.ReasonPending, "waiting for agentgateway to attach the route to gateway "+g.Config.GatewayName
	return st, nil
}

type cond struct{ status, reason, message string }

// condition finds a condition by type in a list of standard conditions, and
// ignores those that describe an older generation of the object.
func condition(obj map[string]any, generation int64, fields ...string) func(string) *cond {
	list, _, _ := unstructured.NestedSlice(obj, fields...)
	return func(typ string) *cond {
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok || m["type"] != typ {
				continue
			}
			if observed, ok := m["observedGeneration"].(int64); ok && observed < generation {
				return nil
			}
			c := &cond{}
			c.status, _ = m["status"].(string)
			c.reason, _ = m["reason"].(string)
			c.message, _ = m["message"].(string)
			return c
		}
		return nil
	}
}

// duration writes a duration the way Gateway API does ("30m", "90s").
func duration(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int64(d/time.Minute))
	}
	return fmt.Sprintf("%ds", int64(d/time.Second))
}
