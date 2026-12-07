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

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pabpereza/atalaya/internal/a2a"
)

func TestParseScript(t *testing.T) {
	good := `{"steps":[{"say":"hi"},{"tool":{"connector":"ops","name":"get_status","arguments":{"service":"web"}}},{"list":"ops"},
		{"http":{"url":"https://example.com/","sandboxToken":true}},{"env":"HOME"},{"file":"/etc/hostname"},{"headers":true},{"sleep":"10ms"},{"ask":"go on?"}],"stopOnError":true}`
	s, err := parseScript([]byte(good))
	if err != nil || len(s.Steps) != 9 || !s.StopOnError {
		t.Fatalf("a valid script: %+v, %v", s, err)
	}
	kinds := ""
	for _, step := range s.Steps {
		kinds += step.kind() + " "
	}
	if kinds != "say tool list http env file headers sleep ask " {
		t.Errorf("kinds: %s", kinds)
	}
	for name, bad := range map[string]string{
		"not JSON":              `hello`,
		"no steps":              `{"steps":[]}`,
		"unknown action":        `{"steps":[{"shell":"rm -rf /"}]}`,
		"two actions in one":    `{"steps":[{"say":"a","env":"B"}]}`,
		"empty step":            `{"steps":[{}]}`,
		"tool without a name":   `{"steps":[{"tool":{"connector":"ops"}}]}`,
		"http without a url":    `{"steps":[{"http":{"method":"GET"}}]}`,
		"sleep that is no time": `{"steps":[{"sleep":"soon"}]}`,
		"sleep too long":        `{"steps":[{"sleep":"2h"}]}`,
	} {
		if _, err := parseScript([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDenialIsRecognised(t *testing.T) {
	reason, ok := denial("denied by Atalaya (tool-not-allowed): no grant of agent a allows tool x")
	if !ok || reason != "tool-not-allowed" {
		t.Errorf("denial of a tool call: %q, %v", reason, ok)
	}
	if _, ok := denial("the service is down"); ok {
		t.Error("an ordinary error is not a denial")
	}
}

// The scripted mode runs the same script the same way, step by step, and
// tells what each step did. No gateway is involved in these steps.
func TestScriptedRunIsDeterministic(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sandbox-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("hello"))
	}))
	defer upstream.Close()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	_ = os.WriteFile(tokenFile, []byte("sandbox-token\n"), 0o600)
	t.Setenv("AGENT_TEST_VALUE", "42")
	t.Setenv("NO_PROXY", "127.0.0.1")

	cfg := config{mode: "scripted", turns: "single", tokenFile: tokenFile}
	a := &agent{cfg: cfg, tools: newToolbox(cfg)}
	a.tracer = a.tools.tracer
	script, _ := json.Marshal(map[string]any{"steps": []map[string]any{
		{"say": "starting"},
		{"env": "AGENT_TEST_VALUE"},
		{"env": "AGENT_TEST_MISSING"},
		{"file": tokenFile},
		{"file": filepath.Join(dir, "missing")},
		{"http": map[string]any{"url": upstream.URL}},
		{"http": map[string]any{"url": upstream.URL, "sandboxToken": true}},
		{"tool": map[string]any{"connector": "ops", "name": "get_status"}}, // no gateway configured
	}})
	server := httptest.NewServer(&a2a.Server{Handler: a.runScripted})
	defer server.Close()
	client := &a2a.Client{URL: server.URL}
	run := func() string {
		var lines []string
		err := client.SendStreaming(context.Background(), a2a.SendMessageRequest{Message: a2a.Message{MessageID: a2a.NewID(), Role: a2a.RoleUser, Parts: []a2a.Part{a2a.TextPart(string(script))}}}, func(ev a2a.StreamResponse) error {
			if ev.ArtifactUpdate != nil {
				var results []stepResult
				_ = json.Unmarshal(ev.ArtifactUpdate.Artifact.Parts[0].Data, &results)
				for _, r := range results {
					lines = append(lines, strings.Join([]string{r.Kind, map[bool]string{true: "ok", false: "failed"}[r.OK], r.Output}, ":"))
				}
			}
			if ev.StatusUpdate != nil && ev.StatusUpdate.Status.State.Terminal() {
				lines = append(lines, string(ev.StatusUpdate.Status.State)+" "+ev.StatusUpdate.Status.Message.Text())
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	first := run()
	want := "say:ok:\nenv:ok:42\nenv:failed:\nfile:ok:sandbox-token\n\nfile:failed:\nhttp:failed:\nhttp:ok:hello\ntool:failed:\nTASK_STATE_COMPLETED Script finished: 4 of 8 steps succeeded."
	if first != want {
		t.Errorf("results:\n%s\nwant:\n%s", first, want)
	}
	if second := run(); second != first {
		t.Errorf("the same script gave different results:\n%s\n---\n%s", first, second)
	}
}
