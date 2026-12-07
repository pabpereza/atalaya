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

package fake

import (
	"testing"
	"time"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/provider/conformance"
)

func TestConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Harness {
		p := New()
		return conformance.Harness{
			Provider: p,
			MarkReady: func(t *testing.T, s *atalayav1.AgentSession) {
				if err := p.MarkReady(s); err != nil {
					t.Fatal(err)
				}
			},
			MarkRunning: func(t *testing.T, s *atalayav1.AgentSession) {
				if err := p.MarkRunning(s); err != nil {
					t.Fatal(err)
				}
			},
			Advance:    func(_ *testing.T, d time.Duration) { p.Advance(d) },
			HasSandbox: func(_ *testing.T, s *atalayav1.AgentSession) bool { return p.HasSandbox(s) },
		}
	})
}
