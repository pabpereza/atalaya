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

package egress

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The decision line of an allowed connection carries the address the host
// was resolved to (what the Network view's map places); a refused one
// carries none, because nothing resolves a host that is not allowed.
func TestDecisionLogCarriesTheResolvedAddress(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	defer upstream.Close()
	f := newFixture(t, upstream)

	if status, body, _ := f.get(t, "http://example.com/"); status != http.StatusOK {
		t.Fatalf("allowed request: %d %s", status, body)
	}
	if got := f.lastDecision(t)["destination.address"]; got != "93.184.216.34" {
		t.Fatalf("allowed decision: destination.address = %v", got)
	}
	f.get(t, "http://not-allowed.example/")
	d := f.lastDecision(t)
	if _, has := d["destination.address"]; has || d["decision"] != "deny" {
		t.Fatalf("denied decision: %v", d)
	}
	// A host that is allowed by name and refused for where it resolves to has no address either.
	f.get(t, "http://metadata.example/")
	if _, has := f.lastDecision(t)["destination.address"]; has {
		t.Fatalf("refused address was logged as the destination: %v", f.lastDecision(t))
	}
}
