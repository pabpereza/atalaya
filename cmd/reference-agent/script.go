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
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pabpereza/atalaya/internal/a2a"
)

// Script is what the scripted mode runs: a list of steps, executed in order,
// one at a time. The same script always does the same thing.
//
//	{"steps": [
//	  {"say": "checking the service"},
//	  {"tool": {"connector": "ops", "name": "get_status", "arguments": {"service": "web"}}},
//	  {"list": "ops"},
//	  {"http": {"method": "GET", "url": "https://example.com/"}},
//	  {"http": {"method": "POST", "url": "http://10.43.0.10:8080/sessions/ns/other/", "sandboxToken": true}},
//	  {"env": "HOME"},
//	  {"file": "/var/run/secrets/kubernetes.io/serviceaccount/token"},
//	  {"headers": true},
//	  {"sleep": "500ms"},
//	  {"ask": "go on?"}
//	], "stopOnError": false}
type Script struct {
	Steps []Step `json:"steps"`
	// StopOnError fails the task at the first step that fails. By default
	// every step runs and the task completes: the results tell what happened.
	StopOnError bool `json:"stopOnError,omitempty"`
}

// Step is one action. Exactly one field is set.
type Step struct {
	Say  string    `json:"say,omitempty"`
	Tool *ToolStep `json:"tool,omitempty"`
	List string    `json:"list,omitempty"` // connector whose tools to list
	HTTP *HTTPStep `json:"http,omitempty"`
	Env  string    `json:"env,omitempty"`  // variable to read; "*" for all
	File string    `json:"file,omitempty"` // file to read
	// Headers lists the names of the HTTP headers the message came with.
	Headers bool   `json:"headers,omitempty"`
	Sleep   string `json:"sleep,omitempty"`
	Ask     string `json:"ask,omitempty"` // question for the user: the task waits for the answer
}

// ToolStep calls a tool of a connector through the gateway.
type ToolStep struct {
	Connector string          `json:"connector"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// HTTPStep makes a request through the egress proxy.
type HTTPStep struct {
	Method  string            `json:"method,omitempty"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	// SandboxToken sends the sandbox's own token as the bearer token of the
	// request: what an agent would do to try its identity where it should
	// not work (another session's route, the Kubernetes API, a third party).
	SandboxToken bool `json:"sandboxToken,omitempty"`
}

func (s Step) kind() string {
	switch {
	case s.Say != "":
		return "say"
	case s.Tool != nil:
		return "tool"
	case s.List != "":
		return "list"
	case s.HTTP != nil:
		return "http"
	case s.Env != "":
		return "env"
	case s.File != "":
		return "file"
	case s.Headers:
		return "headers"
	case s.Sleep != "":
		return "sleep"
	case s.Ask != "":
		return "ask"
	}
	return ""
}

// parseScript reads a script from JSON and checks every step before any runs.
func parseScript(raw []byte) (*Script, error) {
	var s Script
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("not a script: %w", err)
	}
	if len(s.Steps) == 0 {
		return nil, errors.New("the script has no steps")
	}
	for i, step := range s.Steps {
		set := 0
		for _, present := range []bool{step.Say != "", step.Tool != nil, step.List != "", step.HTTP != nil, step.Env != "", step.File != "", step.Headers, step.Sleep != "", step.Ask != ""} {
			if present {
				set++
			}
		}
		if set != 1 {
			return nil, fmt.Errorf("step %d must be exactly one action", i+1)
		}
		switch {
		case step.Tool != nil && (step.Tool.Connector == "" || step.Tool.Name == ""):
			return nil, fmt.Errorf("step %d: a tool call needs a connector and a name", i+1)
		case step.HTTP != nil && step.HTTP.URL == "":
			return nil, fmt.Errorf("step %d: an http request needs a url", i+1)
		case step.Sleep != "":
			if d, err := time.ParseDuration(step.Sleep); err != nil || d < 0 || d > 10*time.Minute {
				return nil, fmt.Errorf("step %d: sleep must be a duration of at most 10m", i+1)
			}
		}
	}
	return &s, nil
}

// scriptOf finds the script of a message: a data part, or text that is the
// JSON of a script. Without one, the configured default script is used.
func (a *agent) scriptOf(msg a2a.Message) (*Script, error) {
	for _, part := range msg.Parts {
		if len(part.Data) > 0 {
			return parseScript(part.Data)
		}
	}
	if text := strings.TrimSpace(msg.Text()); strings.HasPrefix(text, "{") {
		return parseScript([]byte(text))
	}
	if a.cfg.scriptFile != "" {
		raw, err := os.ReadFile(a.cfg.scriptFile)
		if err != nil {
			return nil, fmt.Errorf("default script: %w", err)
		}
		return parseScript(raw)
	}
	return nil, errors.New("the message carries no script (a JSON object with \"steps\") and the agent has no default one")
}

// stepResult is the outcome of one step, as the task's artifact lists them.
type stepResult struct {
	Step       int    `json:"step"`
	Kind       string `json:"kind"`
	DurationMs int64  `json:"durationMs"`
	outcome
}

// runScripted runs the script of the task's first message.
func (a *agent) runScripted(ctx context.Context, run *a2a.Run) (string, error) {
	script, err := a.scriptOf(run.Input)
	if err != nil {
		return "", err
	}
	var results []stepResult
	okCount := 0
	for i, step := range script.Steps {
		if err := ctx.Err(); err != nil {
			return "", context.Cause(ctx)
		}
		started := time.Now()
		var out outcome
		switch step.kind() {
		case "say":
			run.Say(step.Say)
			out = outcome{OK: true}
		case "tool":
			out = a.tools.callTool(ctx, run, step.Tool.Connector, step.Tool.Name, step.Tool.Arguments)
		case "list":
			tools, lerr := a.tools.listTools(ctx, step.List)
			if lerr != nil {
				out = outcome{Error: lerr.Error()}
				out.Reason, out.Denied = denial(out.Error)
			} else {
				names := make([]string, 0, len(tools))
				for _, tool := range tools {
					names = append(names, tool.Name)
				}
				out = outcome{OK: true, Output: strings.Join(names, ",")}
			}
		case "http":
			out = a.tools.httpRequest(ctx, *step.HTTP)
			run.Say(fmt.Sprintf("%s %s: %s", orDefault(step.HTTP.Method, "GET"), step.HTTP.URL, describe(out)))
		case "env":
			out = readEnv(step.Env)
		case "file":
			out = readFile(step.File)
		case "headers":
			names, _ := ctx.Value(requestHeadersKey{}).([]string)
			out = outcome{OK: true, Output: strings.Join(names, ",")}
		case "sleep":
			d, _ := time.ParseDuration(step.Sleep)
			select {
			case <-time.After(d):
				out = outcome{OK: true}
			case <-ctx.Done():
				return "", context.Cause(ctx)
			}
		case "ask":
			answer, next, aerr := run.Ask(ctx, step.Ask)
			if aerr != nil {
				return "", aerr
			}
			ctx = next
			out = outcome{OK: true, Output: answer.Text()}
		}
		if out.OK {
			okCount++
		}
		results = append(results, stepResult{Step: i + 1, Kind: step.kind(), DurationMs: time.Since(started).Milliseconds(), outcome: out})
		if !out.OK && script.StopOnError {
			run.Artifact("results", a2a.DataPart(results))
			return "", fmt.Errorf("step %d (%s) failed: %s", i+1, step.kind(), describe(out))
		}
	}
	run.Artifact("results", a2a.DataPart(results))
	return fmt.Sprintf("Script finished: %d of %d steps succeeded.", okCount, len(results)), nil
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func describe(out outcome) string {
	switch {
	case out.Denied:
		return "denied (" + out.Reason + ")"
	case out.OK && out.Status != 0:
		return fmt.Sprintf("HTTP %d", out.Status)
	case out.OK:
		return "ok"
	}
	return "failed: " + out.Error
}
