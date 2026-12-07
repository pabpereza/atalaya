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
	"encoding/json"
	"regexp"
	"strings"
)

// The test model can stand in for a model that uses tools, deterministically:
// what it "decides" is written in the prompt.
//
//   - If the last user message contains a line "use NAME ARGUMENTS", where
//     NAME is one of the tools offered in the request and ARGUMENTS a JSON
//     object, it answers with a call to that tool.
//   - If the last message is the result of a tool, it answers with it.
//   - Otherwise it answers as it always did ("pong from the test model").
//
// The same request always gets the same answer, whatever the temperature and
// the seed: that is the point.

var useDirective = regexp.MustCompile(`(?m)^\s*use\s+([A-Za-z0-9_.-]+)\s*(\{.*\})?\s*$`)

type simulatedRequest struct {
	Messages []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func contentText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any: // content parts
		var texts []string
		for _, part := range v {
			if m, ok := part.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					texts = append(texts, text)
				}
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

// simulatedReply returns the assistant message and the finish reason for a
// request the test model has something specific to say about.
func simulatedReply(body []byte) (message map[string]any, finish string, ok bool) {
	var req simulatedRequest
	if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) == 0 {
		return nil, "", false
	}
	last := req.Messages[len(req.Messages)-1]
	switch last.Role {
	case "tool":
		return map[string]any{"role": "assistant", "content": "The tool returned: " + contentText(last.Content)}, "stop", true
	case "user":
		m := useDirective.FindStringSubmatch(contentText(last.Content))
		if m == nil {
			return nil, "", false
		}
		for _, tool := range req.Tools {
			if tool.Function.Name != m[1] {
				continue
			}
			arguments := m[2]
			if arguments == "" || !json.Valid([]byte(arguments)) {
				arguments = "{}"
			}
			return map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{
				"id": "call_testbed_1", "type": "function", "function": map[string]any{"name": m[1], "arguments": arguments},
			}}}, "tool_calls", true
		}
		return map[string]any{"role": "assistant", "content": "I have no tool named " + m[1] + "."}, "stop", true
	}
	return nil, "", false
}
