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

package decision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/httpconn"
	"github.com/pabpereza/atalaya/internal/policy"
)

// FilterTools takes out of a connector's tool list (the result of
// "tools/list", on its way back to the agent) every tool no grant of the
// agent covers: an agent is only shown what it could call. A tool stays if
// some rule names it, whatever the rule says about arguments or approval,
// because those depend on the call.
//
// It hides, it does not enforce: every call is decided on its own. It
// returns an error if the list cannot be filtered safely, and the caller
// must then withhold it.
func (s *Service) FilterTools(ctx context.Context, in Call, result []byte) ([]byte, error) {
	if s.Ready == nil || !s.Ready() {
		return nil, errors.New("the decision service is starting")
	}
	caller, err := s.Identify(ctx, in.Token)
	if err != nil {
		return nil, err
	}
	connector, err := s.Connector(ctx, in.Connector)
	if err != nil {
		return nil, fmt.Errorf("connector %s does not exist", in.Connector)
	}
	namespaceLabels, err := s.NamespaceLabels(ctx, caller.Namespace)
	if err != nil {
		return nil, err
	}
	subject := policy.Subject{Namespace: caller.Namespace, AgentLabels: caller.AgentLabels, NamespaceLabels: namespaceLabels}
	visible, err := s.Policy.Visible(ctx, subject, in.Connector)
	if err != nil {
		return nil, err
	}

	// Only "tools" is rewritten; the cursor and anything else pass as they are.
	var list map[string]json.RawMessage
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, fmt.Errorf("the tool list is not an object: %w", err)
	}
	var tools []json.RawMessage
	if raw, ok := list["tools"]; ok {
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, fmt.Errorf("the tool list has no list of tools: %w", err)
		}
	}
	kept := make([]json.RawMessage, 0, len(tools))
	for _, raw := range tools {
		var tool struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &tool); err != nil || tool.Name == "" {
			continue // a tool without a name cannot be called, or granted
		}
		if toolVisible(connector, visible, tool.Name) {
			kept = append(kept, raw)
		}
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	list["tools"] = encoded
	return json.Marshal(list)
}

// toolVisible tells whether some rule of the agent's grants covers the tool,
// and no deny rule without conditions refuses it.
func toolVisible(c *atalayav1.Connector, v policy.Visibility, tool string) bool {
	if v.Hidden["*"] || v.Hidden[tool] {
		return false
	}
	if v.Tools["*"] || v.Tools[tool] {
		return true
	}
	if c.Spec.Type != atalayav1.ConnectorHTTP || c.Spec.HTTP == nil || len(v.HTTP) == 0 {
		return false
	}
	// Rules by method and path: the generic tool can reach whatever they
	// allow; a named operation, only if one of them can match its path.
	if tool == httpconn.GenericTool {
		return true
	}
	for _, op := range c.Spec.HTTP.Operations {
		if op.Name != tool {
			continue
		}
		for _, rule := range v.HTTP {
			for _, method := range rule.Methods {
				if method != string(op.Method) {
					continue
				}
				for _, pattern := range rule.Paths {
					if httpconn.MayMatch(pattern, op.Path) {
						return true
					}
				}
			}
		}
	}
	return false
}
