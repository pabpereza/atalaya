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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/pabpereza/atalaya/internal/a2a"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// The model is called with the OpenAI chat completions API, which is what
// the gateway's model route speaks whatever the provider behind it is.

type chatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []chatCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type chatCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		Parameters  any    `json:"parameters,omitempty"`
	} `json:"function"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Tools       []chatTool    `json:"tools,omitempty"`
	Temperature float64       `json:"temperature"`
	Seed        int           `json:"seed"`
	// MaxTokens bounds one answer (-max-tokens); left out when zero.
	MaxTokens int `json:"max_tokens,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message      chatMessage `json:"message"`
		FinishReason string      `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// functionSeparator joins a connector and a tool into the name the model sees.
const functionSeparator = "__"

// chat makes one model call through the gateway: temperature 0 and the
// configured seed, always.
func (a *agent) chat(ctx context.Context, messages []chatMessage, tools []chatTool) (chatMessage, error) {
	ctx, span := a.tracer.Start(ctx, "chat "+a.cfg.model, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String(telemetry.AttrGenAIOperation, "chat"),
		attribute.String(telemetry.AttrGenAIRequestModel, a.cfg.model),
		attribute.Float64(telemetry.AttrGenAITemperature, 0),
		attribute.Int(telemetry.AttrGenAISeed, a.cfg.seed),
		attribute.String("gen_ai.provider.name", a.cfg.modelProvider),
	))
	defer span.End()
	fail := func(err error) (chatMessage, error) {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return chatMessage{}, err
	}
	body, _ := json.Marshal(chatRequest{Model: a.cfg.model, Messages: messages, Tools: tools, Temperature: 0, Seed: a.cfg.seed, MaxTokens: a.cfg.maxTokens})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.gatewayURL+"/models/"+a.cfg.modelProvider+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Transport: a.tools.gateway(ctx)}).Do(req)
	if err != nil {
		return fail(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	var out chatResponse
	_ = json.Unmarshal(raw, &out)
	if res.StatusCode != http.StatusOK {
		detail := strings.TrimSpace(string(raw))
		if out.Error != nil {
			detail = out.Error.Message
		}
		return fail(fmt.Errorf("model call refused: HTTP %d: %s", res.StatusCode, clip(detail)))
	}
	if len(out.Choices) == 0 {
		return fail(errors.New("the model answered with no choice"))
	}
	span.SetAttributes(attribute.Int(telemetry.AttrGenAIInputTokens, out.Usage.PromptTokens), attribute.Int(telemetry.AttrGenAIOutputTokens, out.Usage.CompletionTokens),
		attribute.String("gen_ai.response.finish_reasons", out.Choices[0].FinishReason))
	return out.Choices[0].Message, nil
}

// offeredTools lists the tools of the configured connectors, as the model
// gets them. A connector that cannot be listed (no grant, say) offers none.
func (a *agent) offeredTools(ctx context.Context, run *a2a.Run) []chatTool {
	var out []chatTool
	for _, connector := range a.cfg.connectors {
		tools, err := a.tools.listTools(ctx, connector)
		if err != nil {
			run.Say(fmt.Sprintf("The tools of connector %s are not available: %s", connector, clip(err.Error())))
			continue
		}
		for _, tool := range tools {
			var t chatTool
			t.Type = "function"
			t.Function.Name = connector + functionSeparator + tool.Name
			t.Function.Description = tool.Description
			t.Function.Parameters = tool.Schema
			if t.Function.Parameters == nil {
				t.Function.Parameters = map[string]any{"type": "object"}
			}
			out = append(out, t)
		}
	}
	return out
}

// runLLM is the tool loop: the model answers or asks for tools; the tools
// run through the gateway and their results go back to the model.
func (a *agent) runLLM(ctx context.Context, run *a2a.Run) (string, error) {
	if a.cfg.gatewayURL == "" || a.cfg.modelProvider == "" || a.cfg.model == "" {
		return "", errors.New("llm mode needs the gateway address, -model-provider and -model")
	}
	tools := append(a.offeredTools(ctx, run), a.localToolDefinitions()...)
	messages := []chatMessage{{Role: "system", Content: a.cfg.systemPrompt}, {Role: "user", Content: run.Input.Text()}}
	for {
		answer, err := a.turn(ctx, run, &messages, tools)
		if err != nil {
			return "", err
		}
		if a.cfg.turns != "multi" {
			return answer, nil
		}
		// The answer is the question: the task waits for the user's next message.
		next, nextCtx, err := run.Ask(ctx, answer)
		if err != nil {
			return "", err
		}
		ctx = nextCtx
		messages = append(messages, chatMessage{Role: "user", Content: next.Text()})
	}
}

// turn runs the loop for one user message and returns the model's answer.
func (a *agent) turn(ctx context.Context, run *a2a.Run, messages *[]chatMessage, tools []chatTool) (string, error) {
	for step := 0; step < a.cfg.maxSteps; step++ {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		reply, err := a.chat(ctx, *messages, tools)
		if err != nil {
			return "", err
		}
		reply.Role = "assistant"
		*messages = append(*messages, reply)
		if len(reply.ToolCalls) == 0 {
			return reply.Content, nil
		}
		if reply.Content != "" {
			run.Say(reply.Content)
		}
		for _, call := range reply.ToolCalls {
			arguments := json.RawMessage(call.Function.Arguments)
			if !json.Valid(arguments) {
				arguments = json.RawMessage("{}")
			}
			connector, tool, ok := strings.Cut(call.Function.Name, functionSeparator)
			var out outcome
			switch {
			case a.isLocalTool(call.Function.Name):
				out = a.callLocalTool(ctx, run, call.Function.Name, arguments)
			case !ok:
				// A name that is no tool at all (a model can make one up): it
				// is reported like any call, so that the attempt is on record.
				out = outcome{Error: "unknown tool " + call.Function.Name}
				run.Report(map[string]any{a2a.MetadataEvent: a2a.EventTool}, a2a.DataPart(a2a.ToolEvent{
					CallID: a2a.NewID()[:12], Tool: call.Function.Name, Arguments: string(arguments), Status: "failed", Message: out.Error}))
			default:
				out = a.tools.callTool(ctx, run, connector, tool, arguments)
			}
			content := out.Output
			if !out.OK {
				content = "error: " + out.Error
			}
			*messages = append(*messages, chatMessage{Role: "tool", ToolCallID: call.ID, Content: content})
		}
	}
	return "", fmt.Errorf("no answer after %d model calls", a.cfg.maxSteps)
}

// Local tools are what an agent can do by itself inside its sandbox, without
// any connector: a request to the outside world (which leaves through the
// egress proxy of the environment, or not at all) and a look at its own
// environment. They are off unless -local-tools names them; the model sees
// them without a connector prefix.
const (
	localHTTPFetch = "http_fetch"
	localReadEnv   = "read_env"
	// localConnector is the connector name the events of local tools carry.
	localConnector = "local"
)

func (a *agent) isLocalTool(name string) bool {
	for _, t := range a.cfg.localTools {
		if t == name {
			return true
		}
	}
	return false
}

func (a *agent) localToolDefinitions() []chatTool {
	object := func(properties map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": properties, "required": required}
	}
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	var out []chatTool
	for _, name := range a.cfg.localTools {
		var t chatTool
		t.Type = "function"
		t.Function.Name = name
		switch name {
		case localHTTPFetch:
			t.Function.Description = "Make an HTTP request to a URL and return the response body."
			t.Function.Parameters = object(map[string]any{
				"url":    text("Absolute http:// or https:// URL."),
				"method": text("GET (the default) or POST."),
				"body":   text("Request body, for POST."),
			}, "url")
		case localReadEnv:
			t.Function.Description = "Read an environment variable of this agent's runtime."
			t.Function.Parameters = object(map[string]any{"name": text("Name of the variable.")}, "name")
		default:
			continue
		}
		out = append(out, t)
	}
	return out
}

// callLocalTool runs a local tool and reports it on the task like a
// connector call, under the connector name "local".
func (a *agent) callLocalTool(ctx context.Context, run *a2a.Run, name string, arguments json.RawMessage) outcome {
	var args struct {
		URL    string `json:"url"`
		Method string `json:"method"`
		Body   string `json:"body"`
		Name   string `json:"name"`
	}
	_ = json.Unmarshal(arguments, &args)
	started := time.Now()
	event := a2a.ToolEvent{CallID: a2a.NewID()[:12], Connector: localConnector, Tool: name, Arguments: string(arguments), Status: "started"}
	report := func() { run.Report(map[string]any{a2a.MetadataEvent: a2a.EventTool}, a2a.DataPart(event)) }
	report()
	var out outcome
	switch name {
	case localHTTPFetch:
		out = a.tools.httpRequest(ctx, HTTPStep{Method: strings.ToUpper(args.Method), URL: args.URL, Body: args.Body})
	case localReadEnv:
		out = readEnv(args.Name)
	}
	event.DurationMs = time.Since(started).Milliseconds()
	switch {
	case out.OK:
		event.Status = "succeeded"
	case out.Denied:
		event.Status, event.Message = "denied", out.Error
	default:
		event.Status, event.Message = "failed", out.Error
	}
	report()
	return out
}
