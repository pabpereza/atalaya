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

// Package secrets is how platform components reach credentials.
// Manifests only carry a SecretRef; the value lives in the secret store and
// is read by the component that adds it to an outgoing call, never by the
// operator and never by a sandbox.
package secrets

import (
	"context"
	"fmt"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// DefaultKey is the key read from a secret when the reference names none.
const DefaultKey = "value"

// Reader reads the value a SecretRef points at.
type Reader interface {
	Read(ctx context.Context, ref atalayav1.SecretRef) (string, error)
}

// NotFoundError says the secret, or the key in it, does not exist.
type NotFoundError struct{ Ref string }

func (e *NotFoundError) Error() string { return "secret " + e.Ref + " not found" }

// StoreOf is the store of a reference, with the API's default applied.
func StoreOf(ref atalayav1.SecretRef) atalayav1.SecretStore {
	if ref.Store == "" {
		return atalayav1.SecretStoreOpenBao
	}
	return ref.Store
}

// KeyOf is the key of a reference, with the default applied.
func KeyOf(ref atalayav1.SecretRef) string {
	if ref.Key == "" {
		return DefaultKey
	}
	return ref.Key
}

// Describe names a credential for logs and the audit trail
// ("<store>:<path>#<key>"); it never contains the value.
func Describe(ref atalayav1.SecretRef) string {
	s := string(StoreOf(ref)) + ":" + ref.Path
	if ref.Key != "" {
		s += "#" + ref.Key
	}
	return s
}

// --- credentials copied for the gateway ---------------------------------------
//
// The gateway can only take a credential from a Secret of its own namespace,
// and only as it is. Credentials kept in OpenBao, and those that must be
// encoded before they go into a header (basic), are therefore copied by the
// secret-sync component into a Secret of the platform namespace, named after
// the object that owns the credential.

// SyncedKey is the key of a synced Secret that holds the credential, ready
// to be put in the request.
const SyncedKey = "credential"

// LabelSynced marks the Secrets secret-sync owns; the value is the kind of
// the owner ("connector" or "model").
const LabelSynced = "atalaya.dev/synced-credential"

// Owner kinds of a synced Secret.
const (
	OwnerConnector = "connector"
	OwnerModel     = "model"
)

// SyncedName is the name of the Secret that holds the copy of the credential
// of a Connector or a ModelProvider.
func SyncedName(ownerKind, name string) string {
	return fmt.Sprintf("credential-%s-%s", ownerKind, name)
}

// NeedsSync tells whether the gateway cannot use the credential where it is:
// it lives in OpenBao, or it must be encoded (basic).
func NeedsSync(ref atalayav1.SecretRef, injection atalayav1.CredentialInjectionType) bool {
	return StoreOf(ref) == atalayav1.SecretStoreOpenBao || injection == atalayav1.InjectBasic
}
