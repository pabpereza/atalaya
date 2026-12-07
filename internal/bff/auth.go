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

// Package bff is the backend of the consoles: what
// they need that is not in the Kubernetes API. It serves the conversation of
// each session (as the A2A client of its agent), predefined queries over the
// observability backends, the decisions and the audit trail; and, for the
// standalone web console, its static files and a pass-through to the
// Kubernetes API.
//
// It knows who is asking in two ways and trusts nothing else: the identity
// the API server passes when the BFF is called as an aggregated API (the
// Headlamp plugin), and the user's own Kubernetes token (the web console).
// Either way every request is authorized as that user with a
// SubjectAccessReview. The BFF holds no permission to read or change the
// users' objects on their behalf.
package bff

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// User is who makes a request, as Kubernetes knows them.
type User struct {
	Name   string
	UID    string
	Groups []string
	Extra  map[string][]string
	// Via is how the identity was established: "front-proxy" or "token".
	Via string
}

// Authenticator establishes who makes a request.
type Authenticator interface {
	// Authenticate returns the user, or an error if the request carries no
	// identity that can be trusted.
	Authenticate(r *http.Request) (User, error)
}

// Authorizer answers whether a user may do something to AgentSessions,
// which is what every permission of this API is expressed as.
type Authorizer interface {
	// Allowed asks about a verb on agentsessions in a namespace ("" for
	// every namespace) and, for single objects, a name.
	Allowed(ctx context.Context, u User, verb, namespace, name string) (bool, error)
}

// ErrNoIdentity: the request says nothing trustworthy about who makes it.
var ErrNoIdentity = errors.New("no identity: send the user's Kubernetes token, or call through the Kubernetes API server")

// FrontProxy is what the API server's aggregation layer is recognised by
// (the ConfigMap kube-system/extension-apiserver-authentication).
type FrontProxy struct {
	// CA signs the client certificate the API server presents.
	CA *x509.CertPool
	// AllowedNames are the common names accepted in that certificate; empty
	// means any certificate the CA signed.
	AllowedNames []string
	// Headers the identity comes in.
	UsernameHeaders, GroupHeaders, ExtraPrefixes []string
}

// ParseFrontProxy reads the ConfigMap's data.
func ParseFrontProxy(data map[string]string) (*FrontProxy, error) {
	pem := data["requestheader-client-ca-file"]
	if pem == "" {
		return nil, errors.New("the cluster has no request header CA: the aggregation layer is not configured")
	}
	fp := &FrontProxy{CA: x509.NewCertPool()}
	if !fp.CA.AppendCertsFromPEM([]byte(pem)) {
		return nil, errors.New("the request header CA holds no certificate")
	}
	list := func(key string, fallback ...string) []string {
		var out []string
		if raw := data[key]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &out)
		}
		if len(out) == 0 {
			return fallback
		}
		return out
	}
	fp.AllowedNames = list("requestheader-allowed-names")
	fp.UsernameHeaders = list("requestheader-username-headers", "X-Remote-User")
	fp.GroupHeaders = list("requestheader-group-headers", "X-Remote-Group")
	fp.ExtraPrefixes = list("requestheader-extra-headers-prefix", "X-Remote-Extra-")
	return fp, nil
}

// verified tells whether the request came over a connection whose client
// certificate was signed by the front proxy CA and carries an allowed name.
// The certificate is verified here, against this CA only, whatever the TLS
// listener accepted.
func (fp *FrontProxy) verified(r *http.Request) bool {
	if fp == nil || r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return false
	}
	leaf := r.TLS.PeerCertificates[0]
	intermediates := x509.NewCertPool()
	for _, c := range r.TLS.PeerCertificates[1:] {
		intermediates.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: fp.CA, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return false
	}
	if len(fp.AllowedNames) == 0 {
		return true
	}
	for _, name := range fp.AllowedNames {
		if leaf.Subject.CommonName == name {
			return true
		}
	}
	return false
}

// user reads the identity headers.
func (fp *FrontProxy) user(h http.Header) (User, bool) {
	u := User{Via: "front-proxy", Extra: map[string][]string{}}
	for _, name := range fp.UsernameHeaders {
		if v := h.Get(name); v != "" {
			u.Name = v
			break
		}
	}
	if u.Name == "" {
		return u, false
	}
	u.UID = h.Get("X-Remote-Uid")
	for _, name := range fp.GroupHeaders {
		u.Groups = append(u.Groups, h.Values(name)...)
	}
	for key, values := range h {
		for _, prefix := range fp.ExtraPrefixes {
			if len(key) > len(prefix) && strings.EqualFold(key[:len(prefix)], prefix) {
				name, err := url.PathUnescape(strings.ToLower(key[len(prefix):]))
				if err != nil {
					name = strings.ToLower(key[len(prefix):])
				}
				u.Extra[name] = append(u.Extra[name], values...)
			}
		}
	}
	return u, true
}

// IdentityHeader tells whether a header is one the API server, or this
// service, would take as identity. They are never forwarded anywhere.
func IdentityHeader(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), "x-remote-")
}

// KubeAuthenticator authenticates with the cluster: front-proxy headers
// over a verified connection, or a bearer token checked with a TokenReview.
type KubeAuthenticator struct {
	// FrontProxy returns the current front proxy settings, or nil if the
	// aggregated API is not in use.
	FrontProxy func() *FrontProxy
	Client     kubernetes.Interface
	// TTL of a successful token check. Short: a revoked token must stop working.
	TTL time.Duration

	mu     sync.Mutex
	tokens map[[32]byte]cachedUser
}

type cachedUser struct {
	user    User
	expires time.Time
}

func (a *KubeAuthenticator) Authenticate(r *http.Request) (User, error) {
	// 1. The API server, calling for a user it has authenticated. The
	//    headers count only on a connection that proves it is the API server.
	if fp := a.frontProxy(); fp != nil && fp.verified(r) {
		if u, ok := fp.user(r.Header); ok {
			return u, nil
		}
		return User{}, ErrNoIdentity
	}
	// 2. The user's own token (the web console).
	token, ok := BearerToken(r)
	if !ok {
		return User{}, ErrNoIdentity
	}
	return a.review(r.Context(), token)
}

func (a *KubeAuthenticator) frontProxy() *FrontProxy {
	if a.FrontProxy == nil {
		return nil
	}
	return a.FrontProxy()
}

// BearerToken returns the token of the Authorization header.
func BearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return "", false
	}
	return strings.TrimSpace(token), true
}

func (a *KubeAuthenticator) review(ctx context.Context, token string) (User, error) {
	key := sha256.Sum256([]byte(token))
	now := time.Now()
	a.mu.Lock()
	if c, ok := a.tokens[key]; ok && now.Before(c.expires) {
		a.mu.Unlock()
		return c.user, nil
	}
	a.mu.Unlock()

	review, err := a.Client.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: token}}, metav1.CreateOptions{})
	if err != nil {
		return User{}, fmt.Errorf("checking the token: %w", err)
	}
	if !review.Status.Authenticated || review.Status.User.Username == "" {
		return User{}, ErrNoIdentity
	}
	u := User{Name: review.Status.User.Username, UID: review.Status.User.UID, Groups: review.Status.User.Groups, Extra: map[string][]string{}, Via: "token"}
	for k, v := range review.Status.User.Extra {
		u.Extra[k] = v
	}
	ttl := a.TTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	a.mu.Lock()
	if a.tokens == nil {
		a.tokens = map[[32]byte]cachedUser{}
	}
	for k, c := range a.tokens { // the cache holds few entries: sweep on write
		if now.After(c.expires) {
			delete(a.tokens, k)
		}
	}
	a.tokens[key] = cachedUser{user: u, expires: now.Add(ttl)}
	a.mu.Unlock()
	return u, nil
}

// KubeAuthorizer asks the API server, with a SubjectAccessReview, whether
// the user may do something to agentsessions.agents.tfg.dev.
type KubeAuthorizer struct {
	Client kubernetes.Interface
	// Group and Resource the permissions are expressed on.
	Group, Resource string
	// TTL of an answer. Short: a permission taken away must stop working.
	TTL time.Duration

	mu      sync.Mutex
	answers map[string]cachedAnswer
}

type cachedAnswer struct {
	allowed bool
	expires time.Time
}

func (a *KubeAuthorizer) Allowed(ctx context.Context, u User, verb, namespace, name string) (bool, error) {
	key := strings.Join([]string{u.Name, u.UID, strings.Join(u.Groups, ","), verb, namespace, name}, "\x00")
	now := time.Now()
	a.mu.Lock()
	if c, ok := a.answers[key]; ok && now.Before(c.expires) {
		a.mu.Unlock()
		return c.allowed, nil
	}
	a.mu.Unlock()

	extra := map[string]authorizationv1.ExtraValue{}
	for k, v := range u.Extra {
		extra[k] = v
	}
	review, err := a.Client.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
		User: u.Name, UID: u.UID, Groups: u.Groups, Extra: extra,
		ResourceAttributes: &authorizationv1.ResourceAttributes{Group: a.Group, Resource: a.Resource, Verb: verb, Namespace: namespace, Name: name},
	}}, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("checking the user's permissions: %w", err)
	}
	allowed := review.Status.Allowed && !review.Status.Denied
	ttl := a.TTL
	if ttl <= 0 {
		ttl = 10 * time.Second
	}
	a.mu.Lock()
	if a.answers == nil {
		a.answers = map[string]cachedAnswer{}
	}
	for k, c := range a.answers {
		if now.After(c.expires) {
			delete(a.answers, k)
		}
	}
	a.answers[key] = cachedAnswer{allowed: allowed, expires: now.Add(ttl)}
	a.mu.Unlock()
	return allowed, nil
}

// ServerTLS is the TLS configuration of the BFF's listener. A client
// certificate is asked for and not required: the API server presents one,
// browsers do not. Whether a certificate is the API server's is decided per
// request (FrontProxy.verified), so any certificate is let through here.
func ServerTLS(cert func() (*tls.Certificate, error)) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		ClientAuth:     tls.RequestClientCert,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cert() },
		NextProtos:     []string{"h2", "http/1.1"},
	}
}
