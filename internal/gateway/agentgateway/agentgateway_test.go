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

package agentgateway

import (
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
)

var gw = &Gateway{Config: DefaultConfig("atalaya-system")}

func connector(mutate func(*atalayav1.MCPConnector)) *atalayav1.Connector {
	c := &atalayav1.Connector{
		ObjectMeta: metav1.ObjectMeta{Name: "ops", UID: "uid-1"},
		Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorMCP, MCP: &atalayav1.MCPConnector{
			URL: "https://mcp.example.com/v2/mcp",
			Auth: &atalayav1.CredentialInjection{Type: atalayav1.InjectHeader, Name: "Api-Token",
				SecretRef: atalayav1.SecretRef{Store: atalayav1.SecretStoreKubernetes, Path: "ops-credential", Key: "token"}},
		}},
	}
	if mutate != nil {
		mutate(c.Spec.MCP)
	}
	return c
}

func find(t *testing.T, objects []*unstructured.Unstructured, kind string) *unstructured.Unstructured {
	t.Helper()
	for _, o := range objects {
		if o.GetKind() == kind {
			return o
		}
	}
	t.Fatalf("no %s rendered", kind)
	return nil
}

func nested(t *testing.T, o *unstructured.Unstructured, fields ...string) any {
	t.Helper()
	var cur any = o.Object
	for _, f := range fields {
		switch v := cur.(type) {
		case map[string]any:
			cur = v[f]
		case []any:
			cur = v[0].(map[string]any)[f]
		default:
			t.Fatalf("%s: no field %s", strings.Join(fields, "."), f)
		}
	}
	return cur
}

func TestConnectorIsServedBehindTheDecisionService(t *testing.T) {
	objects, err := gw.ConnectorObjects(connector(nil))
	if err != nil {
		t.Fatal(err)
	}
	backend, route := find(t, objects, "AgentgatewayBackend"), find(t, objects, "HTTPRoute")
	for _, o := range objects {
		if o.GetNamespace() != "atalaya-system" || o.GetName() != "connector-ops" {
			t.Errorf("%s is %s/%s", o.GetKind(), o.GetNamespace(), o.GetName())
		}
		if refs := o.GetOwnerReferences(); len(refs) != 1 || refs[0].Kind != "Connector" || refs[0].UID != "uid-1" {
			t.Errorf("%s owner = %+v: it would outlive its Connector", o.GetKind(), refs)
		}
	}
	target := nested(t, backend, "spec", "mcp", "targets", "static").(map[string]any)
	if target["host"] != "mcp.example.com" || target["port"] != int64(443) || target["path"] != "/v2/mcp" {
		t.Errorf("target = %v", target)
	}
	if sni := nested(t, backend, "spec", "mcp", "targets", "static", "policies", "tls", "sni"); sni != "mcp.example.com" {
		t.Errorf("https target without TLS: %v", sni)
	}
	auth := nested(t, backend, "spec", "mcp", "targets", "static", "policies", "auth").(map[string]any)
	if ref := auth["secretRef"].(map[string]any); ref["name"] != "ops-credential" || ref["key"] != "token" {
		t.Errorf("secretRef = %v", ref)
	}
	if name := nested(t, backend, "spec", "mcp", "targets", "static", "policies", "auth", "location", "header", "name"); name != "Api-Token" {
		t.Errorf("credential header = %v", name)
	}
	processor := nested(t, backend, "spec", "policies", "mcp", "guardrails", "processors").([]any)[0].(map[string]any)
	if processor["methods"].(map[string]any)["*"] != "Request" {
		t.Error("not every method is consulted with the decision service")
	}
	remote := processor["remote"].(map[string]any)
	if remote["failureMode"] != "FailClosed" {
		t.Errorf("failureMode = %v", remote["failureMode"])
	}
	if ref := remote["backendRef"].(map[string]any); ref["name"] != "atalaya-pdp" || ref["port"] != int64(9001) {
		t.Errorf("decision service = %v", ref)
	}
	metadata := remote["metadata"].(map[string]any)
	if metadata["connector"] != `"ops"` || !strings.Contains(metadata["podUID"].(string), `["pod"]["uid"]`) {
		t.Errorf("metadata = %v", metadata)
	}
	for _, h := range remote["allowedRequestHeaders"].([]any) {
		if strings.EqualFold(h.(string), "authorization") {
			t.Error("the caller's token is forwarded to the decision service")
		}
	}
	if path := nested(t, route, "spec", "rules", "matches", "path", "value"); path != "/connectors/ops" {
		t.Errorf("route path = %v", path)
	}
	if parent := nested(t, route, "spec", "parentRefs", "name"); parent != "atalaya-gateway" {
		t.Errorf("route parent = %v", parent)
	}
}

func TestConnectorsThatCannotBeServed(t *testing.T) {
	for _, tc := range []struct {
		name         string
		connector    *atalayav1.Connector
		notSupported bool
		message      string
	}{
		{"connector without its block", &atalayav1.Connector{Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorSSH}}, false, "without its block"},
		{"ssh connector that does not compile", sshConnector(func(c *atalayav1.SSHConnector) { c.KnownHosts = nil }), false, "has no key in knownHosts"},
		{"ssh connector with its CA outside OpenBao", sshConnector(func(c *atalayav1.SSHConnector) { c.Auth.SecretRef.Store = atalayav1.SecretStoreKubernetes }), false, "lives in OpenBao"},
		{"http connector with a path that is not canonical", httpConnector(func(c *atalayav1.HTTPConnector) { c.Operations[0].Path = "/items/../admin" }), false, "segments are not allowed"},
		{"http connector with its credential in a Secret", httpConnector(func(c *atalayav1.HTTPConnector) { c.Auth.SecretRef.Store = atalayav1.SecretStoreKubernetes }), true, "not supported yet"},
		{"basic authentication from a Secret without a key", connector(func(m *atalayav1.MCPConnector) {
			m.Auth.Type, m.Auth.Name, m.Auth.SecretRef.Key = atalayav1.InjectBasic, "", ""
		}), false, "secretRef.key is required"},
		{"Kubernetes Secret without a key", connector(func(m *atalayav1.MCPConnector) { m.Auth.SecretRef.Key = "" }), false, "secretRef.key is required"},
		{"url with credentials", connector(func(m *atalayav1.MCPConnector) { m.URL = "https://user:pass@mcp.example.com/mcp" }), false, "without credentials"},
		{"url with a query", connector(func(m *atalayav1.MCPConnector) { m.URL = "https://mcp.example.com/mcp?key=1" }), false, "without credentials, query"},
		{"url that is not http", connector(func(m *atalayav1.MCPConnector) { m.URL = "file:///etc/passwd" }), false, "only http and https"},
	} {
		_, err := gw.ConnectorObjects(tc.connector)
		var ns *gateway.NotSupportedError
		var inv *gateway.InvalidError
		if err == nil || !strings.Contains(err.Error(), tc.message) || errors.As(err, &ns) != tc.notSupported || errors.As(err, &inv) == tc.notSupported {
			t.Errorf("%s: got %v", tc.name, err)
		}
	}
}

func sshConnector(mutate func(*atalayav1.SSHConnector)) *atalayav1.Connector {
	c := &atalayav1.Connector{
		ObjectMeta: metav1.ObjectMeta{Name: "hosts", UID: "uid-3"},
		Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorSSH, SSH: &atalayav1.SSHConnector{
			Hosts: []string{"web-01.staging"}, User: "agent",
			Auth:       atalayav1.SSHAuth{SecretRef: atalayav1.SecretRef{Path: "ssh-client-signer/sign/agent-readonly"}, Principal: "agent-readonly"},
			KnownHosts: []string{"web-01.staging ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDUQ+G5+Fkb8Nuv6a+xbyJ6Tj9AbmBcxYqUplrS/chEL"},
			Commands:   []atalayav1.SSHCommand{{Binary: "df"}},
		}},
	}
	if mutate != nil {
		mutate(c.Spec.SSH)
	}
	return c
}

func httpConnector(mutate func(*atalayav1.HTTPConnector)) *atalayav1.Connector {
	c := &atalayav1.Connector{
		ObjectMeta: metav1.ObjectMeta{Name: "api", UID: "uid-4"},
		Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorHTTP, HTTP: &atalayav1.HTTPConnector{
			BaseURL:    "https://api.example.com/v1",
			Auth:       &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Path: "platform/connectors/api"}},
			Operations: []atalayav1.HTTPOperation{{Name: "get_item", Method: "GET", Path: "/items/{id}"}},
		}},
	}
	if mutate != nil {
		mutate(c.Spec.HTTP)
	}
	return c
}

// The connectors of type ssh and http are served by the platform's own MCP
// servers: the gateway routes to them, with the decision service in front as
// for any connector, and holds no credential.
func TestPlatformConnectorsGoToThePlatformsOwnServers(t *testing.T) {
	for _, tc := range []struct {
		connector *atalayav1.Connector
		host      string
	}{
		{sshConnector(nil), "atalaya-ssh-connector.atalaya-system.svc"},
		{httpConnector(nil), "atalaya-http-connector.atalaya-system.svc"},
	} {
		name := tc.connector.Name
		objects, err := gw.ConnectorObjects(tc.connector)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		backend := find(t, objects, "AgentgatewayBackend")
		target := nested(t, backend, "spec", "mcp", "targets", "static").(map[string]any)
		if target["host"] != tc.host || target["port"] != int64(8080) || target["path"] != "/connectors/"+name+"/mcp" {
			t.Errorf("%s: target = %v", name, target)
		}
		if _, ok := target["policies"]; ok {
			t.Errorf("%s: the gateway holds a credential or TLS settings for a platform connector: %v", name, target["policies"])
		}
		processor := nested(t, backend, "spec", "policies", "mcp", "guardrails", "processors").([]any)[0].(map[string]any)
		if processor["remote"].(map[string]any)["failureMode"] != "FailClosed" || processor["methods"].(map[string]any)["*"] != "Request" {
			t.Errorf("%s: calls are not consulted with the decision service: %v", name, processor)
		}
		if timeout := nested(t, backend, "spec", "policies", "http", "requestTimeout"); timeout != "2m" {
			t.Errorf("%s: the gateway would give up before the connector does: %v", name, timeout)
		}
		if path := nested(t, find(t, objects, "HTTPRoute"), "spec", "rules", "matches", "path", "value"); path != "/connectors/"+name {
			t.Errorf("%s: route path = %v", name, path)
		}
	}
}

func TestToolListIsConsultedBothWays(t *testing.T) {
	objects, _ := gw.ConnectorObjects(connector(nil))
	methods := nested(t, find(t, objects, "AgentgatewayBackend"), "spec", "policies", "mcp", "guardrails", "processors").([]any)[0].(map[string]any)["methods"].(map[string]any)
	if methods["tools/list"] != "Full" {
		t.Errorf("tools/list = %v: the decision service could not take out the tools the agent may not call", methods["tools/list"])
	}
}

// A credential the gateway cannot use where it is (kept in OpenBao, or to be
// encoded) is taken from the copy secret-sync keeps for the connector.
func TestCredentialsCopiedForTheGateway(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*atalayav1.MCPConnector)
	}{
		{"OpenBao", func(m *atalayav1.MCPConnector) {
			m.Auth.SecretRef = atalayav1.SecretRef{Store: atalayav1.SecretStoreOpenBao, Path: "platform/connectors/ops"}
		}},
		{"store left to its default", func(m *atalayav1.MCPConnector) {
			m.Auth.SecretRef = atalayav1.SecretRef{Path: "platform/connectors/ops", Key: "token"}
		}},
	} {
		objects, err := gw.ConnectorObjects(connector(tc.mutate))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		auth := nested(t, find(t, objects, "AgentgatewayBackend"), "spec", "mcp", "targets", "static", "policies", "auth").(map[string]any)
		if ref := auth["secretRef"].(map[string]any); ref["name"] != "credential-connector-ops" || ref["key"] != "credential" {
			t.Errorf("%s: secretRef = %v", tc.name, ref)
		}
		if name := auth["location"].(map[string]any)["header"].(map[string]any)["name"]; name != "Api-Token" {
			t.Errorf("%s: the credential's place was lost: %v", tc.name, auth["location"])
		}
	}
	basic, err := gw.ConnectorObjects(connector(func(m *atalayav1.MCPConnector) { m.Auth.Type, m.Auth.Name = atalayav1.InjectBasic, "" }))
	if err != nil {
		t.Fatal(err)
	}
	auth := nested(t, find(t, basic, "AgentgatewayBackend"), "spec", "mcp", "targets", "static", "policies", "auth").(map[string]any)
	header := auth["location"].(map[string]any)["header"].(map[string]any)
	if ref := auth["secretRef"].(map[string]any); ref["name"] != "credential-connector-ops" || header["name"] != "Authorization" || header["prefix"] != "Basic " {
		t.Errorf("basic: auth = %v", auth)
	}
}

func TestCredentialLocations(t *testing.T) {
	bearer, _ := gw.ConnectorObjects(connector(func(m *atalayav1.MCPConnector) { m.Auth.Type, m.Auth.Name = atalayav1.InjectBearer, "" }))
	auth := nested(t, find(t, bearer, "AgentgatewayBackend"), "spec", "mcp", "targets", "static", "policies", "auth").(map[string]any)
	if _, ok := auth["location"]; ok {
		t.Errorf("bearer must use the gateway's default (Authorization: Bearer): %v", auth)
	}
	query, _ := gw.ConnectorObjects(connector(func(m *atalayav1.MCPConnector) { m.Auth.Type, m.Auth.Name = atalayav1.InjectQuery, "api_key" }))
	if name := nested(t, find(t, query, "AgentgatewayBackend"), "spec", "mcp", "targets", "static", "policies", "auth", "location", "queryParameter", "name"); name != "api_key" {
		t.Errorf("query parameter = %v", name)
	}
	none, _ := gw.ConnectorObjects(connector(func(m *atalayav1.MCPConnector) { m.Auth, m.URL = nil, "http://mcp.tools.svc:8080" }))
	target := nested(t, find(t, none, "AgentgatewayBackend"), "spec", "mcp", "targets", "static").(map[string]any)
	if _, ok := target["policies"]; ok || target["port"] != int64(8080) || target["path"] != "/" {
		t.Errorf("plain http target without credential = %v", target)
	}
}

func TestModelProviderIsServedOnlyToItsAgents(t *testing.T) {
	p := &atalayav1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "local", UID: "uid-2"}, Spec: atalayav1.ModelProviderSpec{
		Type: atalayav1.ModelProviderOpenAICompatible, URL: "http://llm.models.svc:8000/v1",
		Auth: &atalayav1.ModelProviderAuth{SecretRef: atalayav1.SecretRef{Store: atalayav1.SecretStoreKubernetes, Path: "llm-key", Key: "apiKey"}},
	}}
	objects, err := gw.ModelProviderObjects(p, []gateway.ModelCaller{{Namespace: "team-sre", ServiceAccount: "sre-agent"}, {Namespace: "team-a", ServiceAccount: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if objects[0].GetKind() != "AgentgatewayPolicy" {
		t.Error("the access policy must be written before the route it protects")
	}
	backend := find(t, objects, "AgentgatewayBackend")
	provider := nested(t, backend, "spec", "ai", "provider").(map[string]any)
	if provider["host"] != "llm.models.svc" || provider["port"] != int64(8000) || provider["pathPrefix"] != "/v1" {
		t.Errorf("provider = %v", provider)
	}
	if ref := nested(t, backend, "spec", "policies", "auth", "secretRef").(map[string]any); ref["name"] != "llm-key" || ref["key"] != "apiKey" {
		t.Errorf("key = %v", ref)
	}
	rule := nested(t, find(t, objects, "AgentgatewayPolicy"), "spec", "traffic", "authorization", "policy", "matchExpressions").([]any)[0]
	if rule != `jwt.sub in ["system:serviceaccount:team-a:a", "system:serviceaccount:team-sre:sre-agent"]` {
		t.Errorf("who may call = %v", rule)
	}
	if path := nested(t, find(t, objects, "HTTPRoute"), "spec", "rules", "matches", "path", "value"); path != "/models/local" {
		t.Errorf("route path = %v", path)
	}

	// The decision service is asked before each call, sees the body and none
	// of the caller's credentials, and fails closed.
	extAuth := nested(t, find(t, objects, "AgentgatewayPolicy"), "spec", "traffic", "extAuth").(map[string]any)
	if ref := extAuth["backendRef"].(map[string]any); ref["name"] != "atalaya-pdp" || ref["port"] != int64(9002) || extAuth["failureMode"] != "FailClosed" {
		t.Errorf("model authorization = %v", extAuth)
	}
	if _, ok := extAuth["forwardBody"].(map[string]any)["maxSize"]; !ok {
		t.Error("the decision service would not see the model the call asks for")
	}
	httpAuth := extAuth["http"].(map[string]any)
	if httpAuth["path"] != `"/v1/model/authorize"` || httpAuth["addRequestHeaders"].(map[string]any)["x-atalaya-provider"] != `"local"` ||
		!strings.Contains(httpAuth["addRequestHeaders"].(map[string]any)["x-atalaya-pod-uid"].(string), `["pod"]["uid"]`) {
		t.Errorf("what the decision service is told = %v", httpAuth)
	}
	for _, h := range httpAuth["allowedRequestHeaders"].([]any) {
		if strings.EqualFold(h.(string), "authorization") {
			t.Error("the caller's token is forwarded to the decision service")
		}
	}
	// And it is told what each call used, per direction, when it ends.
	usage := nested(t, find(t, objects, "AgentgatewayPolicy"), "spec", "traffic", "rateLimit", "global").(map[string]any)
	descriptors := usage["descriptors"].([]any)
	if ref := usage["backendRef"].(map[string]any); ref["port"] != int64(9001) || usage["domain"] != "atalaya-model-usage" || len(descriptors) != 2 {
		t.Fatalf("usage reports = %v", usage)
	}
	for i, cost := range []string{"llm.inputTokens", "llm.outputTokens"} {
		d := descriptors[i].(map[string]any)
		if d["unit"] != "Tokens" || d["cost"] != cost || len(d["entries"].([]any)) != 6 {
			t.Errorf("usage descriptor %d = %v", i, d)
		}
	}

	// A key kept in OpenBao comes from the copy secret-sync keeps.
	p.Spec.Auth.SecretRef = atalayav1.SecretRef{Path: "platform/models/local"}
	synced, err := gw.ModelProviderObjects(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ref := nested(t, find(t, synced, "AgentgatewayBackend"), "spec", "policies", "auth", "secretRef").(map[string]any); ref["name"] != "credential-model-local" || ref["key"] != "credential" {
		t.Errorf("key in OpenBao = %v", ref)
	}

	nobody, _ := gw.ModelProviderObjects(p, nil)
	if rule := nested(t, find(t, nobody, "AgentgatewayPolicy"), "spec", "traffic", "authorization", "policy", "matchExpressions").([]any)[0]; rule != "false" {
		t.Errorf("a provider no agent declares must be closed to everyone, got %v", rule)
	}
	p.Spec.URL = ""
	if _, err := gw.ModelProviderObjects(p, nil); err == nil {
		t.Error("an openai-compatible provider without url was rendered")
	}
}

func TestPlatformGatewayVerifiesTokensStrictly(t *testing.T) {
	objects := gw.PlatformObjects(gateway.TokenIssuer{Issuer: "https://kubernetes.default.svc.cluster.local", Audience: "atalaya-gateway", JWKS: `{"keys":[{}]}`})
	var token *unstructured.Unstructured
	for _, o := range objects {
		if o.GetName() == tokenPolicyName {
			token = o
		}
	}
	jwt := nested(t, token, "spec", "traffic", "jwtAuthentication").(map[string]any)
	if jwt["mode"] != "Strict" {
		t.Errorf("mode = %v: requests without a token would pass", jwt["mode"])
	}
	provider := jwt["providers"].([]any)[0].(map[string]any)
	if provider["issuer"] != "https://kubernetes.default.svc.cluster.local" || provider["audiences"].([]any)[0] != "atalaya-gateway" {
		t.Errorf("provider = %v", provider)
	}
	gateway := find(t, objects, "Gateway")
	if from := nested(t, gateway, "spec", "listeners", "allowedRoutes", "namespaces", "from"); from != "Same" {
		t.Errorf("routes allowed from %v", from)
	}
	if label := nested(t, gateway, "spec", "infrastructure", "labels", atalayav1.LabelComponent); label != atalayav1.ComponentGateway {
		t.Errorf("gateway pods are not labelled for the sandboxes' NetworkPolicy: %v", label)
	}

	for _, bad := range []gatewayIssuer{{"", "a", `{"keys":[{}]}`}, {"i", "", `{"keys":[{}]}`}, {"i", "a", `{"keys":[]}`}, {"i", "a", "not json"}} {
		if err := gw.EnsurePlatform(t.Context(), gateway2(bad)); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

type gatewayIssuer struct{ issuer, audience, jwks string }

func gateway2(i gatewayIssuer) gateway.TokenIssuer {
	return gateway.TokenIssuer{Issuer: i.issuer, Audience: i.audience, JWKS: i.jwks}
}
