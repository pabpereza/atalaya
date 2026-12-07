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

// Package httpconn turns a tool call on a connector of type "http" into one
// HTTP request, and nothing but that request. The decision service uses it
// to know which method and path a call stands for before it judges it, and
// the HTTP connector uses the same code to send it: what is judged is what
// runs.
//
// The agent chooses very little. The scheme, the host and the port are those
// of the connector's base URL; the credential is added by the connector; and
// the path must already be in its canonical form, so that the text the grants
// were matched against is, byte for byte, the path the API receives:
//
//   - no "." or ".." segments, no empty segments, no backslashes;
//   - no percent-encoded "/", "\", "." or "%" and no encoded control
//     characters: nothing a server could decode into a different path;
//   - parameters of named operations fill exactly one segment each.
package httpconn

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// GenericTool is the tool every http connector offers next to its named
// operations: any method and path, as far as the grants' http rules allow.
const GenericTool = "http_request"

// Reasons a call is refused before it is judged or sent.
const (
	ReasonBadRequest       = "bad-request"
	ReasonOperationUnknown = "operation-unknown"
	ReasonPathNotAllowed   = "path-not-canonical"
	ReasonHeaderNotAllowed = "header-not-allowed"
)

// Refusal is a call that cannot be turned into a request.
type Refusal struct{ Reason, Message string }

func (r *Refusal) Error() string { return r.Reason + ": " + r.Message }

func refuse(reason, format string, args ...any) error {
	return &Refusal{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// allowedHeaders are the request headers an agent may set. Everything else
// (Authorization, Host, Cookie, forwarding headers, the credential's own
// header) is the connector's business.
var allowedHeaders = map[string]bool{
	"Accept": true, "Accept-Language": true, "Content-Type": true,
	"If-Match": true, "If-None-Match": true, "If-Modified-Since": true, "If-Unmodified-Since": true,
	"Prefer": true,
}

// Request is the HTTP request a call stands for, without the base URL and
// without the credential.
type Request struct {
	Method string
	// Path under the base URL, in canonical escaped form, starting with "/".
	Path    string
	Query   url.Values
	Headers http.Header
	// Body is nil when the call has none.
	Body []byte
}

// Tool describes a tool for the MCP listing.
type Tool struct {
	Name, Description string
	InputSchema       map[string]any
	// Method and Path (a template) of a named operation; empty for the generic tool.
	Method, Path string
}

var templateParam = regexp.MustCompile(`^\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// templateSegments splits the path of an operation and names its parameters
// ("" for a literal segment).
func templateSegments(path string) (segments, params []string, err error) {
	if !strings.HasPrefix(path, "/") {
		return nil, nil, errors.New("must start with /")
	}
	segments = strings.Split(path[1:], "/")
	seen := map[string]bool{}
	for i, seg := range segments {
		name := ""
		if m := templateParam.FindStringSubmatch(seg); m != nil {
			name = m[1]
			if seen[name] {
				return nil, nil, fmt.Errorf("parameter {%s} appears twice", name)
			}
			seen[name] = true
		} else {
			if strings.ContainsAny(seg, "{}") {
				return nil, nil, fmt.Errorf("segment %q: a parameter must be a whole segment, written {name}", seg)
			}
			if seg == "" && i != len(segments)-1 {
				return nil, nil, errors.New("empty segment")
			}
		}
		params = append(params, name)
	}
	return segments, params, nil
}

// Validate checks the http block of a connector. An error means it can never
// be served as written.
func Validate(spec *atalayav1.HTTPConnector) error {
	if spec == nil {
		return errors.New("no http block")
	}
	if _, err := BaseURL(spec); err != nil {
		return err
	}
	for _, op := range spec.Operations {
		if op.Name == GenericTool {
			return fmt.Errorf("operation %q: the name is reserved for the generic tool", op.Name)
		}
		segments, params, err := templateSegments(op.Path)
		if err != nil {
			return fmt.Errorf("operation %s: path %q: %v", op.Name, op.Path, err)
		}
		// The literal part must be canonical too.
		literal := make([]string, len(segments))
		for i, seg := range segments {
			literal[i] = seg
			if params[i] != "" {
				literal[i] = "x"
			}
		}
		if _, err := CleanPath("/" + strings.Join(literal, "/")); err != nil {
			return fmt.Errorf("operation %s: path %q: %v", op.Name, op.Path, err)
		}
	}
	return nil
}

// BaseURL parses the base URL of a connector: scheme, host and an optional
// path prefix, and nothing else.
func BaseURL(spec *atalayav1.HTTPConnector) (*url.URL, error) {
	u, err := url.Parse(spec.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("baseURL: %v", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("baseURL %q: want http(s)://host[:port][/prefix], without credentials, query or fragment", spec.BaseURL)
	}
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	if prefix != "" {
		if _, err := CleanPath(prefix); err != nil {
			return nil, fmt.Errorf("baseURL %q: %v", spec.BaseURL, err)
		}
	}
	return u, nil
}

// URL is where a request goes: the base URL with the request's path and
// query under it. The host can only be the connector's.
func URL(base *url.URL, r *Request) *url.URL {
	escaped := strings.TrimRight(base.EscapedPath(), "/") + r.Path
	unescaped, _ := url.PathUnescape(escaped) // canonical paths always decode
	return &url.URL{Scheme: base.Scheme, Host: base.Host, Path: unescaped, RawPath: escaped, RawQuery: r.Query.Encode()}
}

func hexValue(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// CleanPath accepts a path only if it is already canonical, and returns it
// unchanged. It never rewrites: a path that would need normalising is refused.
func CleanPath(path string) (string, error) {
	if !strings.HasPrefix(path, "/") {
		return "", errors.New("the path must start with /")
	}
	if len(path) > 2048 {
		return "", errors.New("the path is too long")
	}
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c <= 0x20 || c >= 0x7f:
			return "", errors.New("spaces, control characters and non-ASCII bytes must be percent-encoded")
		case c == '\\' || c == '?' || c == '#':
			return "", fmt.Errorf("%q is not allowed in the path (the query goes in its own argument)", string(c))
		case c == '%':
			if i+2 >= len(path) {
				return "", errors.New("truncated percent-encoding")
			}
			hi, ok1 := hexValue(path[i+1])
			lo, ok2 := hexValue(path[i+2])
			if !ok1 || !ok2 {
				return "", errors.New("invalid percent-encoding")
			}
			switch decoded := hi<<4 | lo; {
			case decoded == '/' || decoded == '\\' || decoded == '.' || decoded == '%':
				return "", fmt.Errorf("an encoded %q is not allowed: a server could decode it into another path", string(decoded))
			case decoded < 0x20 || decoded == 0x7f:
				return "", errors.New("encoded control characters are not allowed")
			}
			i += 2
		}
	}
	segments := strings.Split(path[1:], "/")
	for i, seg := range segments {
		switch {
		case seg == "." || seg == "..":
			return "", errors.New("\".\" and \"..\" segments are not allowed")
		case seg == "" && i != len(segments)-1:
			return "", errors.New("empty segments (\"//\") are not allowed")
		}
	}
	return path, nil
}

// PatternRegexp compiles a path pattern of an http rule: "*" is exactly one
// segment and a trailing "/**" is everything below. Everything else is literal.
func PatternRegexp(pattern string) (string, error) {
	if !strings.HasPrefix(pattern, "/") {
		return "", errors.New("must start with /")
	}
	body, below := pattern, false
	if strings.HasSuffix(pattern, "/**") {
		body, below = strings.TrimSuffix(pattern, "/**"), true
	}
	var b strings.Builder
	b.WriteString("^")
	if body != "" {
		for _, seg := range strings.Split(body[1:], "/") {
			b.WriteString("/")
			switch {
			case seg == "*":
				b.WriteString("[^/]+")
			case strings.Contains(seg, "*"):
				return "", fmt.Errorf("segment %q: \"*\" stands for a whole segment, and \"**\" is only valid as the last one", seg)
			default:
				b.WriteString(regexp.QuoteMeta(seg))
			}
		}
	}
	if below {
		b.WriteString("/.+")
	}
	b.WriteString("$")
	return b.String(), nil
}

// MatchPath tells whether a canonical path matches a pattern.
func MatchPath(pattern, path string) bool {
	expr, err := PatternRegexp(pattern)
	if err != nil {
		return false
	}
	ok, _ := regexp.MatchString(expr, path)
	return ok
}

// MayMatch tells whether some call of an operation could match a pattern:
// its parameters stand for any one segment. It is what decides whether an
// agent is shown the operation, not whether a call is allowed.
func MayMatch(pattern, template string) bool {
	segments, params, err := templateSegments(template)
	if err != nil || !strings.HasPrefix(pattern, "/") {
		return false
	}
	body, below := pattern, false
	if strings.HasSuffix(pattern, "/**") {
		body, below = strings.TrimSuffix(pattern, "/**"), true
	}
	var want []string
	if body != "" {
		want = strings.Split(body[1:], "/")
	}
	if below && len(segments) <= len(want) || !below && len(segments) != len(want) {
		return false
	}
	for i, w := range want {
		if w != "*" && params[i] == "" && w != segments[i] {
			return false
		}
	}
	return true
}

// Tools lists what the connector offers: one tool per named operation and
// the generic one.
func Tools(spec *atalayav1.HTTPConnector) []Tool {
	extras := map[string]any{
		"query":   map[string]any{"type": "object", "description": "Query parameters: strings, numbers, booleans or lists of them."},
		"headers": map[string]any{"type": "object", "description": "Request headers. Only Accept, Accept-Language, Content-Type, If-Match, If-None-Match, If-Modified-Since, If-Unmodified-Since and Prefer may be set."},
		"body":    map[string]any{"description": "Request body: any JSON value (sent as JSON), or a string with its own Content-Type header."},
	}
	var out []Tool
	for _, op := range spec.Operations {
		_, params, err := templateSegments(op.Path)
		if err != nil {
			continue
		}
		props := map[string]any{}
		for k, v := range extras {
			props[k] = v
		}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		pathProps, required := map[string]any{}, []string{}
		for _, name := range params {
			if name != "" {
				pathProps[name] = map[string]any{"type": "string"}
				required = append(required, name)
			}
		}
		if len(required) > 0 {
			props["path"] = map[string]any{"type": "object", "properties": pathProps, "required": required, "additionalProperties": false,
				"description": "Values of the path parameters; each fills exactly one segment."}
			schema["required"] = []string{"path"}
		}
		description := op.Description
		if description == "" {
			description = string(op.Method) + " " + op.Path
		} else {
			description += " (" + string(op.Method) + " " + op.Path + ")"
		}
		out = append(out, Tool{Name: op.Name, Description: description, InputSchema: schema, Method: string(op.Method), Path: op.Path})
	}
	props := map[string]any{
		"method": map[string]any{"type": "string", "enum": []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}},
		"path":   map[string]any{"type": "string", "description": "Path under the API's base URL, starting with \"/\", without a query string."},
	}
	for k, v := range extras {
		props[k] = v
	}
	out = append(out, Tool{
		Name:        GenericTool,
		Description: "Send one request to the API. The host and the credential are fixed by the platform; the method and the path must be allowed by a grant.",
		InputSchema: map[string]any{"type": "object", "properties": props, "required": []string{"method", "path"}, "additionalProperties": false},
	})
	return out
}

var methods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

func scalar(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case json.Number:
		return t.String(), true
	case bool:
		if t {
			return "true", true
		}
		return "false", true
	}
	return "", false
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// Resolve turns a tool call into the request it stands for. The arguments
// must be decoded with json.Number (policy.ParseArguments does). Unknown
// arguments are refused: nothing is silently ignored.
func Resolve(spec *atalayav1.HTTPConnector, tool string, args map[string]any) (*Request, error) {
	req := &Request{Query: url.Values{}, Headers: http.Header{}}
	known := map[string]bool{"query": true, "headers": true, "body": true}

	if tool == GenericTool {
		known["method"], known["path"] = true, true
		method, _ := args["method"].(string)
		if !methods[method] {
			return nil, refuse(ReasonBadRequest, "method must be one of GET, HEAD, POST, PUT, PATCH, DELETE")
		}
		path, ok := args["path"].(string)
		if !ok {
			return nil, refuse(ReasonBadRequest, "path must be a string")
		}
		clean, err := CleanPath(path)
		if err != nil {
			return nil, refuse(ReasonPathNotAllowed, "%v", err)
		}
		req.Method, req.Path = method, clean
	} else {
		var op *atalayav1.HTTPOperation
		for i := range spec.Operations {
			if spec.Operations[i].Name == tool {
				op = &spec.Operations[i]
			}
		}
		if op == nil {
			return nil, refuse(ReasonOperationUnknown, "the connector has no operation %q", tool)
		}
		known["path"] = true
		segments, params, err := templateSegments(op.Path)
		if err != nil {
			return nil, refuse(ReasonBadRequest, "operation %s: %v", tool, err)
		}
		values, _ := args["path"].(map[string]any)
		if args["path"] != nil && values == nil {
			return nil, refuse(ReasonBadRequest, "path must be an object with the path parameters")
		}
		used := 0
		for i, name := range params {
			if name == "" {
				continue
			}
			v, ok := scalar(values[name])
			if !ok {
				return nil, refuse(ReasonBadRequest, "path parameter %q is required (a string or a number)", name)
			}
			used++
			// One parameter, one segment: nothing that could add or climb one.
			if v == "" || v == "." || v == ".." || strings.ContainsAny(v, "/\\%") || hasControl(v) {
				return nil, refuse(ReasonPathNotAllowed, "path parameter %q must be a plain segment: no \"/\", \"\\\", \"%%\", \".\" or \"..\"", name)
			}
			segments[i] = url.PathEscape(v)
		}
		if used != len(values) {
			return nil, refuse(ReasonBadRequest, "unknown path parameters for operation %s", tool)
		}
		clean, err := CleanPath("/" + strings.Join(segments, "/"))
		if err != nil {
			return nil, refuse(ReasonPathNotAllowed, "%v", err)
		}
		req.Method, req.Path = string(op.Method), clean
	}
	for k := range args {
		if !known[k] {
			return nil, refuse(ReasonBadRequest, "unknown argument %q", k)
		}
	}

	if raw, present := args["query"]; present && raw != nil {
		query, ok := raw.(map[string]any)
		if !ok {
			return nil, refuse(ReasonBadRequest, "query must be an object")
		}
		names := make([]string, 0, len(query))
		for k := range query {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if spec.Auth != nil && spec.Auth.Type == atalayav1.InjectQuery && strings.EqualFold(k, spec.Auth.Name) {
				return nil, refuse(ReasonBadRequest, "query parameter %q carries the credential and cannot be set", k)
			}
			items, isList := query[k].([]any)
			if !isList {
				items = []any{query[k]}
			}
			for _, item := range items {
				v, ok := scalar(item)
				if !ok {
					return nil, refuse(ReasonBadRequest, "query parameter %q must be a string, a number, a boolean or a list of them", k)
				}
				req.Query.Add(k, v)
			}
		}
	}

	if raw, present := args["headers"]; present && raw != nil {
		headers, ok := raw.(map[string]any)
		if !ok {
			return nil, refuse(ReasonBadRequest, "headers must be an object")
		}
		for k, item := range headers {
			name := http.CanonicalHeaderKey(k)
			if !allowedHeaders[name] {
				return nil, refuse(ReasonHeaderNotAllowed, "header %q cannot be set by the agent", clip(k))
			}
			v, ok := item.(string)
			if !ok || hasControl(v) {
				return nil, refuse(ReasonBadRequest, "header %q must be a string without control characters", name)
			}
			if req.Headers.Get(name) != "" {
				return nil, refuse(ReasonBadRequest, "header %q is given twice", name)
			}
			req.Headers.Set(name, v)
		}
	}

	if body, present := args["body"]; present && body != nil {
		if req.Method == http.MethodGet || req.Method == http.MethodHead {
			return nil, refuse(ReasonBadRequest, "%s requests carry no body", req.Method)
		}
		text, isText := body.(string)
		contentType := req.Headers.Get("Content-Type")
		if isText && contentType != "" && !strings.Contains(contentType, "json") {
			req.Body = []byte(text)
		} else {
			encoded, err := json.Marshal(body)
			if err != nil {
				return nil, refuse(ReasonBadRequest, "body: %v", err)
			}
			req.Body = encoded
			if contentType == "" {
				req.Headers.Set("Content-Type", "application/json")
			}
		}
	}
	return req, nil
}

func clip(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}
