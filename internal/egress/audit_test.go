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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pabpereza/atalaya/internal/audit"
)

// Every decision reaches the audit trail before it takes effect, and a
// connection that cannot be recorded is not made.
func TestProxyRecordsDecisionsAndFailsClosedOnTheAuditTrail(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"Traceparent", "Baggage"} {
			if r.Header.Get(name) != "" {
				t.Errorf("the proxy forwarded the %s header to the destination", name)
			}
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	f := newFixture(t, upstream)
	trail := &audit.Memory{}
	f.proxy.Audit = trail

	request := func(url string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		req.Header.Set("baggage", "session.id=s1")
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("X-Atalaya-Egress-Reason")
	}

	if status, _ := request("http://example.com/"); status != http.StatusOK {
		t.Fatalf("allowed request: status %d", status)
	}
	if status, reason := request("http://pastebin.com/"); status != http.StatusForbidden || reason != ReasonHostNotAllowed {
		t.Fatalf("denied request: status %d, reason %q", status, reason)
	}
	events := trail.Events()
	if len(events) != 2 {
		t.Fatalf("want one record per decision, got %d", len(events))
	}
	allowed, denied := events[0], events[1]
	if allowed.Decision != audit.Allow || allowed.Action != audit.ActionEgressConnect || allowed.DestinationHost != "example.com" || allowed.DestinationPort != 80 ||
		allowed.Session != "s1" || allowed.Agent != "sre-agent" || allowed.PolicyID != "AgentPolicy/team-sre/web" {
		t.Errorf("record of the allowed connection: %+v", allowed)
	}
	if denied.Decision != audit.Deny || denied.Reason != ReasonHostNotAllowed || denied.DestinationHost != "pastebin.com" {
		t.Errorf("record of the denied connection: %+v", denied)
	}

	// The trail stops taking records: what was allowed is now refused, and
	// nothing is dialed; what was denied is still denied, for its own reason.
	trail.Err = errors.New("database down")
	before := len(f.dialed)
	if status, reason := request("http://example.com/"); status != http.StatusServiceUnavailable || reason != ReasonAuditUnavailable {
		t.Errorf("allowed request without audit trail: status %d, reason %q; want 503 %s", status, reason, ReasonAuditUnavailable)
	}
	if len(f.dialed) != before {
		t.Error("the proxy connected to the destination without a record of it")
	}
	if status, reason := request("http://pastebin.com/"); status != http.StatusForbidden || reason != ReasonHostNotAllowed {
		t.Errorf("denied request without audit trail: status %d, reason %q", status, reason)
	}
	if got := f.lastDecision(t)["reason"]; got != ReasonHostNotAllowed {
		t.Errorf("the log keeps the denial even without the trail: reason %v", got)
	}
}
