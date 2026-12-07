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

package secretsync

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/secrets"
)

const platform = "atalaya-system"

// store is an OpenBao with a few secrets.
type store map[string]string

func (s store) Read(_ context.Context, ref atalayav1.SecretRef) (string, error) {
	v, ok := s[ref.Path+"#"+secrets.KeyOf(ref)]
	if !ok {
		return "", &secrets.NotFoundError{Ref: secrets.Describe(ref)}
	}
	if v == "" {
		return "", errors.New("openbao is sealed")
	}
	return v, nil
}

func mcp(name string, auth *atalayav1.CredentialInjection) *atalayav1.Connector {
	return &atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorMCP, MCP: &atalayav1.MCPConnector{URL: "https://mcp.example/mcp", Auth: auth}}}
}

func TestSync(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = atalayav1.AddToScheme(scheme)
	inBao := func(path string) atalayav1.SecretRef { return atalayav1.SecretRef{Path: path} }
	objects := []client.Object{
		mcp("in-openbao", &atalayav1.CredentialInjection{Type: atalayav1.InjectHeader, Name: "X-Key", SecretRef: inBao("platform/connectors/a")}),
		mcp("basic-in-secret", &atalayav1.CredentialInjection{Type: atalayav1.InjectBasic, SecretRef: atalayav1.SecretRef{Store: atalayav1.SecretStoreKubernetes, Path: "basic-source", Key: "userpass"}}),
		// Used where it is: no copy.
		mcp("in-secret", &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Store: atalayav1.SecretStoreKubernetes, Path: "plain", Key: "token"}}),
		mcp("no-credential", nil),
		mcp("missing", &atalayav1.CredentialInjection{SecretRef: inBao("platform/connectors/missing")}),
		// ssh and http connectors read OpenBao themselves.
		&atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: "api"}, Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorHTTP,
			HTTP: &atalayav1.HTTPConnector{BaseURL: "https://api.example", Auth: &atalayav1.CredentialInjection{SecretRef: inBao("platform/connectors/api")}}}},
		&atalayav1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "anthropic", UID: "uid-model"},
			Spec: atalayav1.ModelProviderSpec{Auth: &atalayav1.ModelProviderAuth{SecretRef: atalayav1.SecretRef{Path: "platform/models/anthropic", Key: "apiKey"}}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: platform, Name: "basic-source"}, Data: map[string][]byte{"userpass": []byte("svc:pa55")}},
		// A copy left behind by a connector that no longer exists, and a Secret that is not ours.
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: platform, Name: "credential-connector-gone", Labels: map[string]string{secrets.LabelSynced: secrets.OwnerConnector}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: platform, Name: "somebody-elses"}, Data: map[string][]byte{"k": []byte("v")}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	bao := store{"platform/connectors/a#value": "key-a", "platform/models/anthropic#apiKey": "sk-ant", "platform/connectors/api#value": "never-copied"}
	syncer := &Syncer{Reader: c, Client: c, Namespace: platform, Store: bao, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	failed, err := syncer.Sync(ctx)
	if err != nil || failed != 1 { // "missing" is not in the store
		t.Fatalf("Sync: failed=%d err=%v", failed, err)
	}
	get := func(name string) *corev1.Secret {
		var s corev1.Secret
		if err := c.Get(ctx, client.ObjectKey{Namespace: platform, Name: name}, &s); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			t.Fatal(err)
		}
		return &s
	}
	a := get("credential-connector-in-openbao")
	if a == nil || string(a.Data[secrets.SyncedKey]) != "key-a" || a.Annotations[AnnotationSource] != "openbao:platform/connectors/a" ||
		len(a.OwnerReferences) != 1 || a.OwnerReferences[0].Kind != "Connector" || a.OwnerReferences[0].Name != "in-openbao" {
		t.Errorf("copy of a credential kept in OpenBao: %+v", a)
	}
	// Basic: what goes after "Basic " in the header.
	if b := get("credential-connector-basic-in-secret"); b == nil || string(b.Data[secrets.SyncedKey]) != base64.StdEncoding.EncodeToString([]byte("svc:pa55")) {
		t.Errorf("encoded copy of a basic credential: %+v", b)
	}
	if m := get("credential-model-anthropic"); m == nil || string(m.Data[secrets.SyncedKey]) != "sk-ant" || m.OwnerReferences[0].Kind != "ModelProvider" {
		t.Errorf("copy of a model provider's key: %+v", m)
	}
	for _, name := range []string{"credential-connector-in-secret", "credential-connector-no-credential", "credential-connector-missing", "credential-connector-api", "credential-connector-gone"} {
		if get(name) != nil {
			t.Errorf("Secret %s exists and should not", name)
		}
	}
	if s := get("somebody-elses"); s == nil || string(s.Data["k"]) != "v" {
		t.Error("a Secret that is not a copy was touched")
	}

	// A rotation in the store reaches the copy; a pass without changes writes nothing.
	version := a.ResourceVersion
	if _, err := syncer.Sync(ctx); err != nil || get("credential-connector-in-openbao").ResourceVersion != version {
		t.Errorf("a pass without changes rewrote the copy (%v)", err)
	}
	bao["platform/connectors/a#value"] = "key-a-rotated"
	_, _ = syncer.Sync(ctx)
	if got := string(get("credential-connector-in-openbao").Data[secrets.SyncedKey]); got != "key-a-rotated" {
		t.Errorf("after a rotation the copy says %q", got)
	}

	// The store cannot be read: the copy stays as it was.
	bao["platform/connectors/a#value"] = ""
	if failed, _ := syncer.Sync(ctx); failed != 2 || get("credential-connector-in-openbao") == nil {
		t.Errorf("an unreadable store removed the copy (failed=%d)", failed)
	}
	// The secret is removed from the store: revoked, so the copy goes too.
	delete(bao, "platform/connectors/a#value")
	_, _ = syncer.Sync(ctx)
	if get("credential-connector-in-openbao") != nil {
		t.Error("the copy outlived the secret it was a copy of")
	}

	// A Secret of somebody else's under the name of a copy is never overwritten.
	_ = c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: platform, Name: "credential-connector-in-openbao"}, Data: map[string][]byte{"mine": []byte("x")}})
	bao["platform/connectors/a#value"] = "key-a"
	_, _ = syncer.Sync(ctx)
	if s := get("credential-connector-in-openbao"); string(s.Data["mine"]) != "x" || s.Data[secrets.SyncedKey] != nil {
		t.Errorf("a Secret that is not ours was overwritten: %+v", s.Data)
	}
}
