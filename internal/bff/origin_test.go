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

package bff

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// The audit trail names the schedule as the origin of the first message of
// the sessions it starts, and only of those.
func TestInputOrigin(t *testing.T) {
	owner := func(kind, name string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: atalayav1.GroupVersion.String(), Kind: kind, Name: name, UID: "u", Controller: ptr.To(true)}}
	}
	label := map[string]string{atalayav1.LabelSchedule: "nightly"}
	for _, tc := range []struct {
		name   string
		meta   metav1.ObjectMeta
		origin string
	}{
		{"made by a schedule", metav1.ObjectMeta{Namespace: "team-sre", Labels: label, OwnerReferences: owner("AgentSchedule", "nightly")}, "agentschedule/team-sre/nightly"},
		{"made by a person", metav1.ObjectMeta{Namespace: "team-sre"}, "agentsession/spec.input"},
		{"the label alone", metav1.ObjectMeta{Namespace: "team-sre", Labels: label}, "agentsession/spec.input"},
		{"label and owner disagree", metav1.ObjectMeta{Namespace: "team-sre", Labels: label, OwnerReferences: owner("AgentSchedule", "other")}, "agentsession/spec.input"},
		{"owner of another kind", metav1.ObjectMeta{Namespace: "team-sre", Labels: label, OwnerReferences: owner("Agent", "nightly")}, "agentsession/spec.input"},
	} {
		if got := inputOrigin(&atalayav1.AgentSession{ObjectMeta: tc.meta}); got != tc.origin {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.origin)
		}
	}
}
