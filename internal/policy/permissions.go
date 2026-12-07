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

package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// EffectivePermissions summarises what the given grants (those that select
// one agent) and AgentPolicies (those bound to it) let it do, per connector.
// It is a static view for people: the conditions on arguments are not shown.
// A tool needs approval if any rule that covers it asks for it, and it is
// denied if a deny rule without conditions covers it, which is how the policy
// decides. Policies never add a connector: only grants do.
func EffectivePermissions(grants []atalayav1.ConnectorGrant, policies ...atalayav1.AgentPolicy) []atalayav1.EffectivePermission {
	type rule struct {
		tools    map[string]bool
		approval bool
	}
	type connector struct {
		grants []string
		rules  []rule
		denied map[string]bool
	}
	matchTools := func(m atalayav1.ToolMatch) map[string]bool {
		tools := map[string]bool{}
		for _, t := range m.Tools {
			tools[t] = true
		}
		for _, method := range m.Methods {
			for _, p := range m.Paths {
				tools[string(method)+" "+p] = true
			}
		}
		return tools
	}
	byConnector := map[string]*connector{}
	for i := range grants {
		g := &grants[i]
		c := byConnector[g.Spec.Connector]
		if c == nil {
			c = &connector{denied: map[string]bool{}}
			byConnector[g.Spec.Connector] = c
		}
		c.grants = append(c.grants, g.Name)
		for _, r := range g.Spec.Tools {
			tools := map[string]bool{}
			for _, t := range r.Tools {
				tools[t] = true
			}
			c.rules = append(c.rules, rule{tools: tools, approval: r.RequireApproval})
		}
		for _, r := range g.Spec.HTTP {
			tools := map[string]bool{}
			for _, m := range r.Methods {
				for _, p := range r.Paths {
					tools[string(m)+" "+p] = true
				}
			}
			c.rules = append(c.rules, rule{tools: tools, approval: r.RequireApproval})
		}
		for _, d := range g.Spec.Deny {
			if len(d.When) == 0 {
				for t := range matchTools(d) {
					c.denied[t] = true
				}
			}
		}
	}
	for i := range policies {
		if policies[i].Spec.Tools == nil {
			continue
		}
		for name, c := range byConnector {
			for _, d := range policies[i].Spec.Tools.Deny {
				if (d.Connector == "*" || d.Connector == name) && len(d.When) == 0 {
					for t := range matchTools(d) {
						c.denied[t] = true
					}
				}
			}
			for _, a := range policies[i].Spec.Tools.RequireApproval {
				if a.Connector == "*" || a.Connector == name {
					c.rules = append(c.rules, rule{tools: matchTools(a), approval: true})
				}
			}
		}
	}
	out := make([]atalayav1.EffectivePermission, 0, len(byConnector))
	for name, c := range byConnector {
		names := map[string]bool{}
		for _, r := range c.rules {
			if r.approval {
				continue // an approval rule of a policy does not allow anything by itself
			}
			for t := range r.tools {
				names[t] = true
			}
		}
		// Grant rules that ask for approval do allow.
		for i := range grants {
			if grants[i].Spec.Connector != name {
				continue
			}
			for _, r := range grants[i].Spec.Tools {
				for _, t := range r.Tools {
					names[t] = true
				}
			}
			for _, r := range grants[i].Spec.HTTP {
				for _, m := range r.Methods {
					for _, p := range r.Paths {
						names[string(m)+" "+p] = true
					}
				}
			}
		}
		p := atalayav1.EffectivePermission{Connector: name, Grants: c.grants}
		for t := range c.denied {
			p.Denied = append(p.Denied, t)
		}
		for t := range names {
			if c.denied[t] || (c.denied["*"] && !strings.Contains(t, " ")) {
				continue
			}
			p.Tools = append(p.Tools, t)
			for _, r := range c.rules {
				// "*" covers every tool name, but not the "METHOD path" entries of http rules.
				if r.approval && (r.tools[t] || (r.tools["*"] && !strings.Contains(t, " "))) {
					p.ApprovalRequired = append(p.ApprovalRequired, t)
					break
				}
			}
		}
		sort.Strings(p.Tools)
		sort.Strings(p.ApprovalRequired)
		sort.Strings(p.Denied)
		sort.Strings(p.Grants)
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Connector < out[j].Connector })
	return out
}

// ParseArguments decodes the arguments of a call strictly: a JSON object (or
// nothing), without duplicate keys at any depth. Two parsers may disagree on
// which of two equal keys wins, and the policy must judge exactly what the
// tool will run. Numbers are kept as json.Number.
func ParseArguments(raw []byte) (map[string]any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the arguments object")
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("arguments must be a JSON object")
	}
	return object, nil
}

const maxDepth = 64

func decodeValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("arguments are nested too deeply")
	}
	token, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil // string, json.Number, bool or nil
	}
	switch delim {
	case '{':
		object := map[string]any{}
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("invalid JSON: %w", err)
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, errors.New("invalid JSON: object key is not a string")
			}
			if _, dup := object[key]; dup {
				return nil, fmt.Errorf("duplicate key %q", key)
			}
			if object[key], err = decodeValue(dec, depth+1); err != nil {
				return nil, err
			}
		}
		if _, err := dec.Token(); err != nil { // the closing brace
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		return object, nil
	case '[':
		list := []any{}
		for dec.More() {
			item, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, item)
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		return list, nil
	}
	return nil, errors.New("invalid JSON")
}
