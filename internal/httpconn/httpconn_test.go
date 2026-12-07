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

package httpconn

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func testConnector() *atalayav1.HTTPConnector {
	return &atalayav1.HTTPConnector{
		BaseURL: "https://api.example.com/v1",
		Auth:    &atalayav1.CredentialInjection{Type: atalayav1.InjectQuery, Name: "api_key", SecretRef: atalayav1.SecretRef{Path: "platform/connectors/x"}},
		Operations: []atalayav1.HTTPOperation{
			{Name: "get_issue", Method: "GET", Path: "/repos/{owner}/{repo}/issues/{number}"},
			{Name: "create_comment", Method: "POST", Path: "/repos/{owner}/{repo}/issues/{number}/comments"},
			{Name: "list_repos", Method: "GET", Path: "/repos"},
		},
	}
}

func TestCleanPathAcceptsOnlyCanonicalPaths(t *testing.T) {
	for _, path := range []string{
		"/", "/items", "/items/42", "/items/", "/repos/my-org/my.repo/issues/7", "/a/b%20c", "/files/report.final.pdf",
		"/items/42;v=1", "/a/..b", "/a/b..", "/a/...", "/~user/@me", "/a:b/c,d", "/caf%C3%A9",
	} {
		if got, err := CleanPath(path); err != nil || got != path {
			t.Errorf("CleanPath(%q) = %q, %v: want it accepted unchanged", path, got, err)
		}
	}
	for name, path := range map[string]string{
		"no leading slash":            "items/42",
		"empty":                       "",
		"absolute URL":                "http://169.254.169.254/latest/meta-data/",
		"scheme-relative URL":         "//evil.example/x",
		"dot-dot segment":             "/items/../admin",
		"trailing dot-dot":            "/items/..",
		"dot segment":                 "/items/./42",
		"trailing dot":                "/items/.",
		"empty segment":               "/items//42",
		"encoded dot-dot":             "/items/%2e%2e/admin",
		"encoded dot-dot, upper case": "/items/%2E%2E/admin",
		"half-encoded dot-dot":        "/items/.%2e/admin",
		"encoded slash":               "/items/..%2fadmin",
		"encoded slash, upper case":   "/items/42%2Fsecrets",
		"encoded backslash":           "/items/..%5cadmin",
		"double encoding":             "/items/%252e%252e/admin",
		"backslash":                   `/items\..\admin`,
		"query":                       "/items/42?admin=true",
		"fragment":                    "/items/42#x",
		"space":                       "/items/4 2",
		"tab":                         "/items/4\t2",
		"newline":                     "/items/42\nX-Injected: 1",
		"encoded newline":             "/items/42%0d%0aX-Injected:1",
		"encoded NUL":                 "/items/42%00",
		"raw NUL":                     "/items/42\x00",
		"non-ASCII":                   "/café",
		"overlong UTF-8 slash":        "/items/..\xc0\xafadmin",
		"truncated escape":            "/items/42%2",
		"invalid escape":              "/items/42%zz",
		"too long":                    "/" + strings.Repeat("a", 3000),
	} {
		if got, err := CleanPath(path); err == nil {
			t.Errorf("%s: CleanPath(%q) = %q, want it refused", name, path, got)
		}
	}
}

// args decodes arguments the way the decision service does: numbers keep
// their text.
func args(t *testing.T, raw string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var a map[string]any
	if err := dec.Decode(&a); err != nil {
		t.Fatalf("arguments %s: %v", raw, err)
	}
	return a
}

func TestResolve(t *testing.T) {
	c := testConnector()
	base, err := BaseURL(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tool, args string
		method, path     string
		url              string
	}{
		{"operation with parameters", "get_issue", `{"path":{"owner":"my-org","repo":"atalaya","number":7}}`,
			"GET", "/repos/my-org/atalaya/issues/7", "https://api.example.com/v1/repos/my-org/atalaya/issues/7"},
		{"operation without parameters, with a query", "list_repos", `{"query":{"page":2,"type":["public","fork"],"archived":false}}`,
			"GET", "/repos", "https://api.example.com/v1/repos?archived=false&page=2&type=public&type=fork"},
		{"a parameter is always one segment", "get_issue", `{"path":{"owner":"my-org","repo":"a?b#c d","number":"7"}}`,
			"GET", "/repos/my-org/a%3Fb%23c%20d/issues/7", "https://api.example.com/v1/repos/my-org/a%3Fb%23c%20d/issues/7"},
		{"generic request", "http_request", `{"method":"DELETE","path":"/repos/my-org/atalaya"}`,
			"DELETE", "/repos/my-org/atalaya", "https://api.example.com/v1/repos/my-org/atalaya"},
		{"generic request keeps its escapes", "http_request", `{"method":"GET","path":"/search/a%20b"}`,
			"GET", "/search/a%20b", "https://api.example.com/v1/search/a%20b"},
	} {
		req, err := Resolve(c, tc.tool, args(t, tc.args))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if req.Method != tc.method || req.Path != tc.path {
			t.Errorf("%s: %s %s, want %s %s", tc.name, req.Method, req.Path, tc.method, tc.path)
		}
		if got := URL(base, req).String(); got != tc.url {
			t.Errorf("%s: URL %s, want %s", tc.name, got, tc.url)
		}
		// Whatever the arguments, the request goes to the connector's host.
		if u := URL(base, req); u.Host != "api.example.com" || u.Scheme != "https" || !strings.HasPrefix(u.EscapedPath(), "/v1/") {
			t.Errorf("%s: the request leaves the base URL: %s", tc.name, u)
		}
	}

	body, err := Resolve(c, "create_comment", args(t, `{"path":{"owner":"o","repo":"r","number":1},"body":{"body":"hi"},"headers":{"accept":"application/json"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(body.Body) != `{"body":"hi"}` || body.Headers.Get("Content-Type") != "application/json" || body.Headers.Get("Accept") != "application/json" {
		t.Errorf("body %s, headers %v", body.Body, body.Headers)
	}
	text, err := Resolve(c, "http_request", args(t, `{"method":"PUT","path":"/notes/1","body":"plain text","headers":{"Content-Type":"text/plain"}}`))
	if err != nil || string(text.Body) != "plain text" {
		t.Errorf("text body: %q, %v", text.Body, err)
	}
}

func TestResolveRefuses(t *testing.T) {
	c := testConnector()
	issue := func(owner string) string {
		return `{"path":{"owner":` + owner + `,"repo":"r","number":1}}`
	}
	for _, tc := range []struct {
		name, tool, args, reason string
	}{
		{"unknown operation", "delete_everything", `{}`, ReasonOperationUnknown},
		{"missing parameters", "get_issue", `{}`, ReasonBadRequest},
		{"one parameter missing", "get_issue", `{"path":{"owner":"o","repo":"r"}}`, ReasonBadRequest},
		{"extra parameter", "get_issue", `{"path":{"owner":"o","repo":"r","number":1,"extra":"x"}}`, ReasonBadRequest},
		{"parameter that is an object", "get_issue", issue(`{"a":1}`), ReasonBadRequest},
		{"parameter with a traversal", "get_issue", issue(`"../../admin"`), ReasonPathNotAllowed},
		{"parameter that is ..", "get_issue", issue(`".."`), ReasonPathNotAllowed},
		{"parameter that is .", "get_issue", issue(`"."`), ReasonPathNotAllowed},
		{"parameter with a slash", "get_issue", issue(`"a/b"`), ReasonPathNotAllowed},
		{"parameter with a backslash", "get_issue", issue(`"a\\b"`), ReasonPathNotAllowed},
		{"parameter with an encoded slash", "get_issue", issue(`"a%2fb"`), ReasonPathNotAllowed},
		{"parameter with an encoded dot", "get_issue", issue(`"%2e%2e"`), ReasonPathNotAllowed},
		{"empty parameter", "get_issue", issue(`""`), ReasonPathNotAllowed},
		{"parameter with a newline", "get_issue", issue(`"a\nb"`), ReasonPathNotAllowed},
		{"unknown argument", "get_issue", `{"path":{"owner":"o","repo":"r","number":1},"url":"http://evil.example"}`, ReasonBadRequest},
		{"generic: no method", "http_request", `{"path":"/repos"}`, ReasonBadRequest},
		{"generic: unknown method", "http_request", `{"method":"CONNECT","path":"/repos"}`, ReasonBadRequest},
		{"generic: lower-case method", "http_request", `{"method":"get","path":"/repos"}`, ReasonBadRequest},
		{"generic: traversal", "http_request", `{"method":"GET","path":"/repos/../admin"}`, ReasonPathNotAllowed},
		{"generic: absolute URL", "http_request", `{"method":"GET","path":"https://evil.example/"}`, ReasonPathNotAllowed},
		{"generic: path that is not a string", "http_request", `{"method":"GET","path":["/repos"]}`, ReasonBadRequest},
		{"header: Authorization", "list_repos", `{"headers":{"Authorization":"Bearer x"}}`, ReasonHeaderNotAllowed},
		{"header: authorization, lower case", "list_repos", `{"headers":{"authorization":"Bearer x"}}`, ReasonHeaderNotAllowed},
		{"header: Host", "list_repos", `{"headers":{"Host":"evil.example"}}`, ReasonHeaderNotAllowed},
		{"header: X-Forwarded-For", "list_repos", `{"headers":{"X-Forwarded-For":"10.0.0.1"}}`, ReasonHeaderNotAllowed},
		{"header: Cookie", "list_repos", `{"headers":{"Cookie":"a=b"}}`, ReasonHeaderNotAllowed},
		{"header: Proxy-Authorization", "list_repos", `{"headers":{"Proxy-Authorization":"x"}}`, ReasonHeaderNotAllowed},
		{"header value with CRLF", "list_repos", `{"headers":{"Accept":"a\r\nX-Injected: 1"}}`, ReasonBadRequest},
		{"header given twice in two cases", "list_repos", `{"headers":{"Accept":"a","accept":"b"}}`, ReasonBadRequest},
		{"query that sets the credential", "list_repos", `{"query":{"api_key":"mine"}}`, ReasonBadRequest},
		{"query that sets the credential in another case", "list_repos", `{"query":{"API_Key":"mine"}}`, ReasonBadRequest},
		{"query value that is an object", "list_repos", `{"query":{"filter":{"a":1}}}`, ReasonBadRequest},
		{"body on a GET", "list_repos", `{"body":{"a":1}}`, ReasonBadRequest},
	} {
		_, err := Resolve(c, tc.tool, args(t, tc.args))
		var refusal *Refusal
		if !errors.As(err, &refusal) {
			t.Errorf("%s: got %v, want a refusal", tc.name, err)
			continue
		}
		if refusal.Reason != tc.reason {
			t.Errorf("%s: reason %s (%s), want %s", tc.name, refusal.Reason, refusal.Message, tc.reason)
		}
	}
}

func TestMatchPath(t *testing.T) {
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"/repos", "/repos", true},
		{"/repos", "/repos/", false},
		{"/repos", "/repos/x", false},
		{"/repos", "/reposx", false},
		{"/repos/*", "/repos/x", true},
		{"/repos/*", "/repos/", false},
		{"/repos/*", "/repos", false},
		{"/repos/*", "/repos/x/y", false},
		{"/repos/*/issues/*", "/repos/x/issues/7", true},
		{"/repos/*/issues/*", "/repos/x/y/issues/7", false},
		{"/repos/my-org/**", "/repos/my-org/x", true},
		{"/repos/my-org/**", "/repos/my-org/x/issues/7", true},
		{"/repos/my-org/**", "/repos/my-org", false},
		{"/repos/my-org/**", "/repos/my-org/", false},
		{"/repos/my-org/**", "/repos/my-organization/x", false},
		{"/repos/my-org/**", "/repos/other/my-org/x", false},
		{"/**", "/anything/at/all", true},
		{"/**", "/", false},
		{"/a.b/c+d", "/a.b/c+d", true},
		{"/a.b/c+d", "/aXb/c+d", false}, // the pattern is text, not a regular expression
		{"/a.b/c+d", "/a.b/ccd", false},
		{"/Repos", "/repos", false},
	} {
		if got := MatchPath(tc.pattern, tc.path); got != tc.want {
			t.Errorf("MatchPath(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
	for _, bad := range []string{"repos", "/repos/a*", "/repos/**/x", "/repos/***"} {
		if _, err := PatternRegexp(bad); err == nil {
			t.Errorf("PatternRegexp(%q): want an error", bad)
		}
	}
	// What the patterns compile to is anchored and compiles.
	expr, _ := PatternRegexp("/repos/*/issues/**")
	if !strings.HasPrefix(expr, "^") || !strings.HasSuffix(expr, "$") || regexp.MustCompile(expr) == nil {
		t.Errorf("pattern compiled to %q", expr)
	}
}

func TestMayMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, template string
		want              bool
	}{
		{"/repos/my-org/**", "/repos/{owner}/{repo}/issues/{number}", true},
		{"/repos/*/issues/*", "/repos/{owner}/issues/{number}", true},
		{"/repos/*/*/issues/*", "/repos/{owner}/{repo}/issues/{number}", true},
		{"/repos/*", "/repos/{owner}/{repo}", false},
		{"/users/**", "/repos/{owner}/{repo}", false},
		{"/repos/my-org/**", "/repos", false},
		{"/repos", "/repos", true},
		{"/repos/*/pulls/*", "/repos/{owner}/issues/{number}", false},
	} {
		if got := MayMatch(tc.pattern, tc.template); got != tc.want {
			t.Errorf("MayMatch(%q, %q) = %v, want %v", tc.pattern, tc.template, got, tc.want)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(testConnector()); err != nil {
		t.Fatalf("valid connector: %v", err)
	}
	for name, change := range map[string]func(*atalayav1.HTTPConnector){
		"base URL with credentials":           func(c *atalayav1.HTTPConnector) { c.BaseURL = "https://user:pass@api.example.com" },
		"base URL with a query":               func(c *atalayav1.HTTPConnector) { c.BaseURL = "https://api.example.com/v1?x=1" },
		"base URL that is not http":           func(c *atalayav1.HTTPConnector) { c.BaseURL = "file:///etc/passwd" },
		"base URL with a traversal":           func(c *atalayav1.HTTPConnector) { c.BaseURL = "https://api.example.com/v1/../admin" },
		"operation path with traversal":       func(c *atalayav1.HTTPConnector) { c.Operations[0].Path = "/repos/../admin" },
		"parameter inside a segment":          func(c *atalayav1.HTTPConnector) { c.Operations[0].Path = "/repos/x{owner}" },
		"parameter twice":                     func(c *atalayav1.HTTPConnector) { c.Operations[0].Path = "/repos/{a}/{a}" },
		"operation named as the generic tool": func(c *atalayav1.HTTPConnector) { c.Operations[0].Name = GenericTool },
	} {
		c := testConnector()
		change(c)
		if err := Validate(c); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestToolsAndURL(t *testing.T) {
	tools := Tools(testConnector())
	if len(tools) != 4 || tools[3].Name != GenericTool || tools[0].Name != "get_issue" || tools[0].Method != "GET" {
		t.Fatalf("tools: %+v", tools)
	}
	base, _ := url.Parse("http://api.internal:8080")
	if got := URL(base, &Request{Path: "/x", Query: url.Values{}}).String(); got != "http://api.internal:8080/x" {
		t.Errorf("URL without a base path: %s", got)
	}
}
