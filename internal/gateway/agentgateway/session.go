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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"strconv"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
)

// labelSessionNamespace goes, with atalayav1.LabelSession, on the objects of
// a session's route. They live in the platform namespace, so the session
// cannot own them: they are found, and removed, by these labels.
const labelSessionNamespace = "atalaya.dev/session-namespace"

const telemetryObject = "telemetry"

// The operator lists the routes of the sessions to remove those left behind.
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,namespace=atalaya-system,resources=httproutes,verbs=list

// Sessions implements gateway.SessionGateway on agentgateway: for each
// session, a route of the platform's gateway to the session's sandbox.
type Sessions struct {
	*Gateway
	// Caller is the "sub" claim of the only token that may use the session
	// routes: the BFF's ServiceAccount.
	Caller string
}

var _ gateway.SessionGateway = (*Sessions)(nil)

// BFFSubject is the subject of the BFF's ServiceAccount in config/default.
func BFFSubject(platformNamespace string) string {
	return "system:serviceaccount:" + platformNamespace + ":atalaya-bff"
}

// sessionObject names the objects of a session's route. Namespace and name
// together may be longer than a name can be, and "a-b"/"c" must not collide
// with "a"/"b-c": the name is a hash, and the labels say whose it is.
func sessionObject(namespace, name string) string {
	sum := sha256.Sum256([]byte(namespace + "/" + name))
	return "session-" + hex.EncodeToString(sum[:16])
}

func sessionLabels(u *unstructured.Unstructured, namespace, name string) *unstructured.Unstructured {
	labels := u.GetLabels()
	labels[labelSessionNamespace], labels[atalayav1.LabelSession] = namespace, name
	u.SetLabels(labels)
	return u
}

// onlyCaller lets one subject use a route. The token is already verified
// when this runs (the gateway's own policy), so "sub" can be trusted.
func (s *Sessions) onlyCaller(route string) *unstructured.Unstructured {
	return s.object(agwVersion, "AgentgatewayPolicy", route, map[string]any{
		"targetRefs": []any{map[string]any{"group": gatewayAPIGroup, "kind": "HTTPRoute", "name": route}},
		"traffic": map[string]any{"authorization": map[string]any{
			"action": "Allow",
			"policy": map[string]any{"matchExpressions": []any{"jwt.sub == " + celString(s.Caller)}},
		}},
	})
}

// passThrough is a route that forwards a path prefix to a plain HTTP
// backend, without the prefix and without the caller's token: what is
// behind the route must never get a token that the gateway accepts.
func (s *Sessions) passThrough(name, path string) *unstructured.Unstructured {
	return s.object(gatewayAPIVersion, "HTTPRoute", name, map[string]any{
		"parentRefs": []any{map[string]any{"name": s.Config.GatewayName}},
		"rules": []any{map[string]any{
			"matches": []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": path}}},
			"filters": []any{
				map[string]any{"type": "URLRewrite", "urlRewrite": map[string]any{"path": map[string]any{"type": "ReplacePrefixMatch", "replacePrefixMatch": "/"}}},
				map[string]any{"type": "RequestHeaderModifier", "requestHeaderModifier": map[string]any{"remove": []any{"Authorization"}}},
			},
			"backendRefs": []any{map[string]any{"group": agwGroup, "kind": "AgentgatewayBackend", "name": name}},
		}},
	})
}

// SessionObjects renders the route of a session: who may use it, where it
// goes and the route itself, in the order they must be written.
func (s *Sessions) SessionObjects(r gateway.SessionRoute) ([]*unstructured.Unstructured, error) {
	if s.Caller == "" {
		return nil, fmt.Errorf("no caller configured for the session routes: they must never be open to every token")
	}
	if r.Namespace == "" || r.Name == "" {
		return nil, &gateway.InvalidError{Problem: "a session route needs the namespace and the name of the session"}
	}
	// An address, never a name: the route must lead to the sandbox the
	// platform chose and nowhere a name could be made to point.
	if _, err := netip.ParseAddr(r.Address); err != nil || r.Port < 1 {
		return nil, &gateway.InvalidError{Problem: fmt.Sprintf("the sandbox of session %s/%s has no address yet", r.Namespace, r.Name)}
	}
	name := sessionObject(r.Namespace, r.Name)
	objects := []*unstructured.Unstructured{
		// The access policy goes first: the route must never exist without it.
		s.onlyCaller(name),
		s.object(agwVersion, "AgentgatewayBackend", name, map[string]any{
			"static": map[string]any{"host": r.Address, "port": int64(r.Port)},
		}),
		s.passThrough(name, gateway.SessionPath(r.Namespace, r.Name)),
	}
	for _, u := range objects {
		sessionLabels(u, r.Namespace, r.Name)
	}
	return objects, nil
}

// EnsureSession applies SessionObjects and reports whether agentgateway accepted them.
func (s *Sessions) EnsureSession(ctx context.Context, r gateway.SessionRoute) (gateway.Status, error) {
	objects, err := s.SessionObjects(r)
	if err != nil {
		return gateway.Status{}, err
	}
	for _, u := range objects {
		if err := s.apply(ctx, u); err != nil {
			return gateway.Status{}, err
		}
	}
	return s.served(ctx, sessionObject(r.Namespace, r.Name), gateway.SessionPath(r.Namespace, r.Name))
}

// removeRoute removes a route and what hangs from it, the route first: its
// access policy must outlive it.
func (s *Sessions) removeRoute(ctx context.Context, name string) error {
	for _, kind := range []struct{ apiVersion, kind string }{
		{gatewayAPIVersion, "HTTPRoute"}, {agwVersion, "AgentgatewayBackend"}, {agwVersion, "AgentgatewayPolicy"},
	} {
		if err := s.remove(ctx, kind.apiVersion, kind.kind, name); err != nil {
			return err
		}
	}
	return nil
}

// RemoveSession removes the route of a session.
func (s *Sessions) RemoveSession(ctx context.Context, namespace, name string) error {
	return s.removeRoute(ctx, sessionObject(namespace, name))
}

// Sessions lists the sessions that have a route.
func (s *Sessions) Sessions(ctx context.Context) ([]types.NamespacedName, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.FromAPIVersionAndKind(gatewayAPIVersion, "HTTPRouteList"))
	err := s.Client.List(ctx, list, client.InNamespace(s.Config.Namespace), client.HasLabels{labelSessionNamespace, atalayav1.LabelSession})
	if apimeta.IsNoMatchError(err) {
		return nil, nil // no gateway installed: no routes
	}
	if err != nil {
		return nil, err
	}
	out := make([]types.NamespacedName, 0, len(list.Items))
	for i := range list.Items {
		labels := list.Items[i].GetLabels()
		out = append(out, types.NamespacedName{Namespace: labels[labelSessionNamespace], Name: labels[atalayav1.LabelSession]})
	}
	return out, nil
}

// TelemetryObjects renders the route the sandboxes send their spans by. Any
// verified token of a sandbox may use it; the token stays in the gateway.
func (s *Sessions) TelemetryObjects(collector string) ([]*unstructured.Unstructured, error) {
	host, portText, err := net.SplitHostPort(collector)
	port, perr := strconv.ParseInt(portText, 10, 32)
	if err != nil || perr != nil || host == "" || port < 1 || port > 65535 {
		return nil, &gateway.InvalidError{Problem: fmt.Sprintf("telemetry collector %q: it must be host:port", collector)}
	}
	return []*unstructured.Unstructured{
		s.object(agwVersion, "AgentgatewayBackend", telemetryObject, map[string]any{
			"static": map[string]any{"host": host, "port": port},
		}),
		s.passThrough(telemetryObject, gateway.TelemetryPath),
	}, nil
}

// EnsureTelemetry applies TelemetryObjects, or removes them.
func (s *Sessions) EnsureTelemetry(ctx context.Context, collector string) error {
	if collector == "" {
		return s.removeRoute(ctx, telemetryObject)
	}
	objects, err := s.TelemetryObjects(collector)
	if err != nil {
		return err
	}
	for _, u := range objects {
		if err := s.apply(ctx, u); err != nil {
			return err
		}
	}
	return nil
}
