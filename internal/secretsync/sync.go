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

// Package secretsync copies credentials to where the gateway can use them.
//
// Credentials are kept in OpenBao, read only by the gateways. The
// gateway in use can only take a credential from a Secret of its own
// namespace, as it is. So, for mcp connectors and model providers whose
// credential lives in OpenBao (or must be encoded before it goes into a
// header: basic), this component logs in to OpenBao with its own
// ServiceAccount, reads the credential and keeps a copy in a Secret of the
// platform namespace, owned by the Connector or ModelProvider. The operator
// only names that Secret in the gateway's configuration; it never reads it.
//
// The price is a second copy of the credential, in the cluster's own store,
// for as long as the object exists; who can read Secrets of the platform
// namespace can read it. Rotations in OpenBao arrive at the next pass.
// Connectors of type ssh and http do not go through here: their components
// read OpenBao themselves, for each call.
package secretsync

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/secrets"
)

// AnnotationSource says where the copy comes from (never the value).
const AnnotationSource = "atalaya.dev/credential-source"

// Syncer keeps the copies up to date.
type Syncer struct {
	// Reader lists Connectors and ModelProviders (a cache is fine).
	Reader client.Reader
	// Client reads and writes Secrets of the platform namespace, uncached.
	Client client.Client
	// Namespace is the platform namespace.
	Namespace string
	// Store reads credentials kept in OpenBao.
	Store secrets.Reader
	Log   *slog.Logger
}

// wanted is one credential the gateway needs a copy of.
type wanted struct {
	ownerKind string // secrets.OwnerConnector or secrets.OwnerModel
	owner     client.Object
	apiKind   string
	ref       atalayav1.SecretRef
	injection atalayav1.CredentialInjectionType
}

func (s *Syncer) wanted(ctx context.Context) ([]wanted, error) {
	var out []wanted
	var connectors atalayav1.ConnectorList
	if err := s.Reader.List(ctx, &connectors); err != nil {
		return nil, err
	}
	for i := range connectors.Items {
		c := &connectors.Items[i]
		if c.DeletionTimestamp != nil || c.Spec.Type != atalayav1.ConnectorMCP || c.Spec.MCP == nil || c.Spec.MCP.Auth == nil {
			continue
		}
		if auth := c.Spec.MCP.Auth; secrets.NeedsSync(auth.SecretRef, auth.Type) {
			out = append(out, wanted{secrets.OwnerConnector, c, "Connector", auth.SecretRef, auth.Type})
		}
	}
	var providers atalayav1.ModelProviderList
	if err := s.Reader.List(ctx, &providers); err != nil {
		return nil, err
	}
	for i := range providers.Items {
		p := &providers.Items[i]
		if p.DeletionTimestamp != nil || p.Spec.Auth == nil {
			continue
		}
		if secrets.NeedsSync(p.Spec.Auth.SecretRef, atalayav1.InjectBearer) {
			out = append(out, wanted{secrets.OwnerModel, p, "ModelProvider", p.Spec.Auth.SecretRef, atalayav1.InjectBearer})
		}
	}
	return out, nil
}

// read fetches the credential from its store.
func (s *Syncer) read(ctx context.Context, ref atalayav1.SecretRef) (string, error) {
	if secrets.StoreOf(ref) == atalayav1.SecretStoreOpenBao {
		return s.Store.Read(ctx, ref)
	}
	// A Secret of the platform namespace (only reached for basic credentials).
	if ref.Key == "" {
		return "", errors.New("secretRef.key is required with store \"kubernetes\"")
	}
	var source corev1.Secret
	if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: ref.Path}, &source); err != nil {
		if apierrors.IsNotFound(err) {
			return "", &secrets.NotFoundError{Ref: secrets.Describe(ref)}
		}
		return "", err
	}
	if source.Labels[secrets.LabelSynced] != "" {
		return "", errors.New("a synced Secret cannot be the source of another credential")
	}
	value := source.Data[ref.Key]
	if len(value) == 0 {
		return "", &secrets.NotFoundError{Ref: secrets.Describe(ref)}
	}
	return string(value), nil
}

// Sync makes one pass: every wanted copy is created or refreshed, and the
// copies nobody wants any more are removed. It returns how many credentials
// could not be synced; their previous copy, if any, is left as it was,
// unless the source is gone, in which case the copy goes too.
func (s *Syncer) Sync(ctx context.Context) (failed int, err error) {
	list, err := s.wanted(ctx)
	if err != nil {
		return 0, err
	}
	keep := map[string]bool{}
	for _, w := range list {
		name := secrets.SyncedName(w.ownerKind, w.owner.GetName())
		keep[name] = true
		source := secrets.Describe(w.ref)
		value, err := s.read(ctx, w.ref)
		var notFound *secrets.NotFoundError
		if errors.As(err, &notFound) {
			// Removed from the store: revoked. The copy must not outlive it.
			keep[name] = false
		}
		if err != nil {
			failed++
			s.Log.Warn("credential not synced", "owner", w.apiKind+"/"+w.owner.GetName(), "source", source, "error", err.Error())
			continue
		}
		if w.injection == atalayav1.InjectBasic {
			// "user:password", as the Authorization header carries it.
			value = base64.StdEncoding.EncodeToString([]byte(value))
		}
		desired := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: s.Namespace,
				Labels:      map[string]string{secrets.LabelSynced: w.ownerKind, "app.kubernetes.io/managed-by": "atalaya-secret-sync"},
				Annotations: map[string]string{AnnotationSource: source},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: atalayav1.GroupVersion.String(), Kind: w.apiKind,
					Name: w.owner.GetName(), UID: w.owner.GetUID(), Controller: ptr.To(true),
				}},
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{secrets.SyncedKey: []byte(value)},
		}
		var current corev1.Secret
		switch err := s.Client.Get(ctx, client.ObjectKeyFromObject(desired), &current); {
		case apierrors.IsNotFound(err):
			if err := s.Client.Create(ctx, desired); err != nil {
				failed++
				s.Log.Error("creating the synced Secret", "secret", name, "error", err.Error())
				continue
			}
			s.Log.Info("credential synced", "owner", w.apiKind+"/"+w.owner.GetName(), "source", source, "secret", name)
		case err != nil:
			failed++
			s.Log.Error("reading the synced Secret", "secret", name, "error", err.Error())
		case current.Labels[secrets.LabelSynced] == "":
			// Somebody else's Secret under this name: never overwrite it.
			failed++
			s.Log.Error("a Secret with the name of a synced credential exists and is not ours", "secret", name)
		case !bytes.Equal(current.Data[secrets.SyncedKey], desired.Data[secrets.SyncedKey]) ||
			current.Annotations[AnnotationSource] != source || len(current.OwnerReferences) != 1 || current.OwnerReferences[0].UID != w.owner.GetUID():
			desired.ResourceVersion = current.ResourceVersion
			if err := s.Client.Update(ctx, desired); err != nil {
				failed++
				s.Log.Error("updating the synced Secret", "secret", name, "error", err.Error())
				continue
			}
			s.Log.Info("credential refreshed", "owner", w.apiKind+"/"+w.owner.GetName(), "source", source, "secret", name)
		}
	}

	var existing corev1.SecretList
	if err := s.Client.List(ctx, &existing, client.InNamespace(s.Namespace), client.HasLabels{secrets.LabelSynced}); err != nil {
		return failed, fmt.Errorf("listing synced Secrets: %w", err)
	}
	for i := range existing.Items {
		secret := &existing.Items[i]
		if keep[secret.Name] {
			continue
		}
		if err := s.Client.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
			failed++
			s.Log.Error("removing a synced Secret nobody uses", "secret", secret.Name, "error", err.Error())
			continue
		}
		s.Log.Info("synced credential removed", "secret", secret.Name)
	}
	return failed, nil
}
