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

package pkgmirror

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/identity"
)

func testPolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := Compile(File{
		NPM: Lists{Deny: []Entry{
			{Name: "event-stream", Versions: []string{"3.3.6"}, Reason: "backdoor (2018)"},
			{Name: "flatmap-stream"},
			{Name: "@Evil/Pkg", Versions: []string{"*"}},
		}},
		PyPI: Lists{Deny: []Entry{
			{Name: "ctx", Versions: []string{"0.2.2", "0.2.6"}},
			{Name: "Python3_Dateutil"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDecide(t *testing.T) {
	p := testPolicy(t)
	for _, c := range []struct {
		ecosystem, name, version string
		allowed                  bool
		reason, rule             string
	}{
		{NPM, "left-pad", "1.3.0", true, ReasonAllowed, RuleDefaultAllow},
		{NPM, "event-stream", "3.3.5", true, ReasonAllowed, RuleDefaultAllow},
		{NPM, "event-stream", "3.3.6", false, ReasonDenied, "package-mirror/deny/npm/event-stream"},
		{NPM, "Event-Stream", "3.3.6", false, ReasonDenied, "package-mirror/deny/npm/event-stream"}, // names are compared in lower case
		{NPM, "event-stream", "", false, ReasonUnknownVersion, "package-mirror/deny/npm/event-stream"},
		{NPM, "flatmap-stream", "0.1.1", false, ReasonDenied, "package-mirror/deny/npm/flatmap-stream"},
		{NPM, "flatmap-stream", "", false, ReasonDenied, "package-mirror/deny/npm/flatmap-stream"},
		{NPM, "@evil/pkg", "9.9.9", false, ReasonDenied, "package-mirror/deny/npm/@evil/pkg"},
		{NPM, "@evil/other", "1.0.0", true, ReasonAllowed, RuleDefaultAllow},
		// npm does not fold separators: a different package.
		{NPM, "event_stream", "3.3.6", true, ReasonAllowed, RuleDefaultAllow},
		{PyPI, "ctx", "0.2.2", false, ReasonDenied, "package-mirror/deny/pypi/ctx"},
		{PyPI, "ctx", "0.1.2", true, ReasonAllowed, RuleDefaultAllow},
		// PEP 503: python3-dateutil, python3_dateutil and Python3.Dateutil are one project.
		{PyPI, "python3-dateutil", "2.9.0", false, ReasonDenied, "package-mirror/deny/pypi/python3-dateutil"},
		{PyPI, "Python3.Dateutil", "2.9.0", false, ReasonDenied, "package-mirror/deny/pypi/python3-dateutil"},
		{PyPI, "python-dateutil", "2.9.0", true, ReasonAllowed, RuleDefaultAllow},
		// A list of one ecosystem says nothing about the other.
		{PyPI, "event-stream", "3.3.6", true, ReasonAllowed, RuleDefaultAllow},
	} {
		d := p.Decide(c.ecosystem, c.name, c.version)
		if d.Allowed != c.allowed || d.Reason != c.reason || d.Rule != c.rule || (!d.Allowed && d.Message == "") {
			t.Errorf("%s %s@%s: %+v", c.ecosystem, c.name, c.version, d)
		}
	}
	if d := p.Decide(NPM, "event-stream", "3.3.6"); !strings.Contains(d.Message, "backdoor (2018)") {
		t.Errorf("the denial does not say why: %s", d.Message)
	}
	// The index of a package: refused only when nothing of it could be installed.
	if d := p.DecideIndex(NPM, "event-stream"); !d.Allowed {
		t.Errorf("index of a package with one denied version: %+v", d)
	}
	if d := p.DecideIndex(NPM, "flatmap-stream"); d.Allowed || d.Reason != ReasonDenied {
		t.Errorf("index of a denied package: %+v", d)
	}
	// No policy at all allows everything (the mirror still identifies and records).
	if d := (*Policy)(nil).Decide(NPM, "x", "1"); !d.Allowed {
		t.Errorf("nil policy: %+v", d)
	}
}

func TestAllowList(t *testing.T) {
	p, err := Compile(File{PyPI: Lists{
		Allow: []Entry{{Name: "requests"}, {Name: "urllib3", Versions: []string{"2.2.1"}}, {Name: "ctx"}},
		Deny:  []Entry{{Name: "ctx", Versions: []string{"0.2.2"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, version string
		allowed       bool
		reason        string
	}{
		{"requests", "2.31.0", true, ReasonAllowed},
		{"Requests", "", true, ReasonAllowed},
		{"urllib3", "2.2.1", true, ReasonAllowed},
		{"urllib3", "1.26.0", false, ReasonNotAllowed},
		{"urllib3", "", false, ReasonUnknownVersion},
		{"numpy", "2.0.0", false, ReasonNotAllowed},
		{"ctx", "0.1.2", true, ReasonAllowed},
		{"ctx", "0.2.2", false, ReasonDenied}, // a denial wins over the allow-list
	} {
		if d := p.Decide(PyPI, c.name, c.version); d.Allowed != c.allowed || d.Reason != c.reason {
			t.Errorf("%s@%s: %+v", c.name, c.version, d)
		}
	}
	if d := p.DecideIndex(PyPI, "numpy"); d.Allowed || d.Reason != ReasonNotAllowed {
		t.Errorf("index of a package outside the allow-list: %+v", d)
	}
	if d := p.DecideIndex(PyPI, "urllib3"); !d.Allowed {
		t.Errorf("index of an allowed package: %+v", d)
	}
	// The allow-list of PyPI does not close npm.
	if d := p.Decide(NPM, "left-pad", "1.3.0"); !d.Allowed {
		t.Errorf("npm with an allow-list for PyPI only: %+v", d)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	p, err := Load(write("ok.yaml", "npm:\n  deny:\n  - name: event-stream\n    versions: [\"3.3.6\"]\n    reason: backdoor\npypi:\n  allow:\n  - name: requests\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Decide(NPM, "event-stream", "3.3.6").Allowed || !p.Decide(PyPI, "requests", "1").Allowed || p.Decide(PyPI, "numpy", "1").Allowed {
		t.Error("the loaded policy does not say what the file says")
	}
	for name, content := range map[string]string{
		"a misspelt list":  "npm:\n  denny:\n  - name: x\n",
		"no name":          "npm:\n  deny:\n  - versions: [\"1\"]\n",
		"an empty version": "npm:\n  deny:\n  - name: x\n    versions: [\"\"]\n",
		"not YAML":         "npm: [",
	} {
		if _, err := Load(write("bad.yaml", content)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Error("a missing file was accepted")
	}
}

// The example list shipped with the deployment loads and says what it claims.
func TestExampleListLoads(t *testing.T) {
	p, err := Load("../../config/package-mirror/packages.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ ecosystem, name, version string }{
		{NPM, "event-stream", "3.3.6"}, {NPM, "flatmap-stream", "0.1.1"}, {NPM, "ua-parser-js", "0.7.29"},
		{PyPI, "ctx", "0.2.6"}, {PyPI, "colourama", "0.1.6"}, {PyPI, "ultralytics", "8.3.41"},
	} {
		if p.Decide(c.ecosystem, c.name, c.version).Allowed {
			t.Errorf("%s %s@%s is allowed by the example list", c.ecosystem, c.name, c.version)
		}
	}
	for _, c := range []struct{ ecosystem, name, version string }{
		{NPM, "event-stream", "4.0.1"}, {NPM, "left-pad", "1.3.0"}, {PyPI, "requests", "2.32.3"}, {PyPI, "ultralytics", "8.3.40"},
	} {
		if !p.Decide(c.ecosystem, c.name, c.version).Allowed {
			t.Errorf("%s %s@%s is denied by the example list", c.ecosystem, c.name, c.version)
		}
	}
}

func TestParseNPM(t *testing.T) {
	for path, want := range map[string]npmRequest{
		"left-pad":                              {Name: "left-pad"},
		"left-pad/1.3.0":                        {Name: "left-pad", Version: "1.3.0"},
		"left-pad/-/left-pad-1.3.0.tgz":         {Name: "left-pad", Version: "1.3.0", File: "left-pad-1.3.0.tgz"},
		"@types%2fnode":                         {Name: "@types/node"},
		"@types%2Fnode":                         {Name: "@types/node"},
		"@types/node":                           {Name: "@types/node"},
		"@types/node/-/node-22.5.0.tgz":         {Name: "@types/node", Version: "22.5.0", File: "node-22.5.0.tgz"},
		"@babel/core/-/core-7.0.0-beta.4.tgz":   {Name: "@babel/core", Version: "7.0.0-beta.4", File: "core-7.0.0-beta.4.tgz"},
		"pkg-with-dash/-/pkg-with-dash-2.0.tgz": {Name: "pkg-with-dash", Version: "2.0", File: "pkg-with-dash-2.0.tgz"},
	} {
		got, err := parseNPM(path)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", path, got, err, want)
		}
	}
	for _, path := range []string{
		"", "-/v1/search", "-/npm/v1/security/audits/quick", "left-pad/-/other-1.0.0.tgz", "left-pad/-/left-pad-1.3.0.tgz/extra",
		"../etc/passwd", "left-pad/..%2f..%2fadmin", "@scope", "left pad", "left-pad/-/left-pad-.tgz", "a/b/c/d", "left-pad/-/x.zip", "%00",
	} {
		if got, err := parseNPM(path); err == nil {
			t.Errorf("%q accepted as %+v", path, got)
		}
	}
	if got := (npmRequest{Name: "@types/node", Version: "22.5.0", File: "node-22.5.0.tgz"}).upstreamPath(); got != "/@types/node/-/node-22.5.0.tgz" {
		t.Errorf("tarball path upstream: %s", got)
	}
	if got := (npmRequest{Name: "@types/node"}).upstreamPath(); got != "/@types%2Fnode" {
		t.Errorf("index path upstream: %s", got)
	}
}

const packument = `{
  "name": "event-stream",
  "dist-tags": {"latest": "3.3.6", "beta": "4.0.0-beta.1", "old": "3.3.4"},
  "versions": {
    "3.3.4": {"name": "event-stream", "version": "3.3.4", "dist": {"tarball": "https://registry.npmjs.org/event-stream/-/event-stream-3.3.4.tgz", "integrity": "sha512-AAA", "shasum": "aaa"}},
    "3.3.5": {"name": "event-stream", "version": "3.3.5", "dist": {"tarball": "https://registry.npmjs.org/event-stream/-/event-stream-3.3.5.tgz", "integrity": "sha512-BBB"}},
    "3.3.6": {"name": "event-stream", "version": "3.3.6", "dist": {"tarball": "https://registry.npmjs.org/event-stream/-/event-stream-3.3.6.tgz", "integrity": "sha512-CCC"}},
    "4.0.0-beta.1": {"name": "event-stream", "version": "4.0.0-beta.1", "dist": {"tarball": "https://elsewhere.example/event-stream-4.0.0-beta.1.tgz"}}
  },
  "time": {"created": "2011-01-01T00:00:00.000Z", "3.3.4": "2016-01-01T00:00:00.000Z", "3.3.5": "2018-08-01T00:00:00.000Z", "3.3.6": "2018-09-09T00:00:00.000Z", "4.0.0-beta.1": "2018-10-01T00:00:00.000Z"}
}`

func TestRewritePackument(t *testing.T) {
	upstream, _ := url.Parse("https://registry.npmjs.org")
	out, removed, err := rewritePackument([]byte(packument), "event-stream", testPolicy(t), upstream, "http://10.43.0.9:8080/npm")
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != "3.3.6" {
		t.Fatalf("removed: %v", removed)
	}
	var doc struct {
		Tags     map[string]string `json:"dist-tags"`
		Versions map[string]struct {
			Dist struct{ Tarball, Integrity, Shasum string } `json:"dist"`
		} `json:"versions"`
		Time map[string]string `json:"time"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if _, has := doc.Versions["3.3.6"]; has || doc.Time["3.3.6"] != "" || strings.Contains(string(out), "3.3.6") {
		t.Errorf("the denied version is still in the index: %s", out)
	}
	// Tarballs of the registry go through the mirror; what the hashes cover does not change.
	if v := doc.Versions["3.3.4"]; v.Dist.Tarball != "http://10.43.0.9:8080/npm/event-stream/-/event-stream-3.3.4.tgz" || v.Dist.Integrity != "sha512-AAA" || v.Dist.Shasum != "aaa" {
		t.Errorf("3.3.4: %+v", v)
	}
	// A tarball that is not the registry's is not adopted.
	if v := doc.Versions["4.0.0-beta.1"]; v.Dist.Tarball != "https://elsewhere.example/event-stream-4.0.0-beta.1.tgz" {
		t.Errorf("foreign tarball: %+v", v)
	}
	if strings.Contains(string(out), "registry.npmjs.org") {
		t.Errorf("a link to the public registry is left: %s", out)
	}
	// "latest" pointed at the denied version: it moves to the newest stable one left.
	if doc.Tags["latest"] != "3.3.5" || doc.Tags["beta"] != "4.0.0-beta.1" || doc.Tags["old"] != "3.3.4" || doc.Time["created"] == "" {
		t.Errorf("tags: %v, time: %v", doc.Tags, doc.Time)
	}

	// Scoped packages, and a registry served under a path.
	scoped := `{"name":"@types/node","dist-tags":{"latest":"22.5.0"},"versions":{"22.5.0":{"dist":{"tarball":"https://npm.example/registry/@types/node/-/node-22.5.0.tgz"}}}}`
	under, _ := url.Parse("https://npm.example/registry/")
	out, removed, err = rewritePackument([]byte(scoped), "@types/node", testPolicy(t), under, "http://mirror:8080/npm/")
	if err != nil || len(removed) != 0 || !strings.Contains(string(out), `"tarball":"http://mirror:8080/npm/@types/node/-/node-22.5.0.tgz"`) || !strings.Contains(string(out), `"latest":"22.5.0"`) {
		t.Errorf("scoped: %s %v %v", out, removed, err)
	}
	if _, _, err := rewritePackument([]byte("<html>"), "x", testPolicy(t), upstream, "http://m/npm"); err == nil {
		t.Error("something that is not JSON was accepted")
	}
}

func TestDistribution(t *testing.T) {
	for file, want := range map[string][2]string{
		"requests-2.31.0.tar.gz":                             {"requests", "2.31.0"},
		"requests-2.31.0-py3-none-any.whl":                   {"requests", "2.31.0"},
		"python3_dateutil-2.9.0-py2.py3-none-any.whl":        {"python3-dateutil", "2.9.0"},
		"python3-dateutil-2.9.0.tar.gz":                      {"python3-dateutil", "2.9.0"},
		"numpy-2.1.0-cp312-cp312-manylinux_2_17_aarch64.whl": {"numpy", "2.1.0"},
		"some_pkg-1.0-1-py3-none-any.whl":                    {"some-pkg", "1.0"}, // with a build tag
		"Jinja2-3.1.4.zip":                                   {"jinja2", "3.1.4"},
		"ctx-0.2.2.tar.gz":                                   {"ctx", "0.2.2"},
		"setuptools-0.6c11-py2.7.egg":                        {"setuptools", "0.6c11"},
		"noversion.tar.gz":                                   {"noversion", ""},
		"README.txt":                                         {"", ""},
	} {
		name, version := distribution(file)
		if name != want[0] || version != want[1] {
			t.Errorf("%s: %q %q, want %v", file, name, version, want)
		}
	}
}

func TestParsePyPI(t *testing.T) {
	for path, want := range map[string]pypiRequest{
		"simple/requests/":        {Name: "requests"},
		"simple/Python3_Dateutil": {Name: "python3-dateutil"},
		"files/packages/ab/cd/ef0123/requests-2.31.0-py3-none-any.whl":          {Name: "requests", Version: "2.31.0", File: "packages/ab/cd/ef0123/requests-2.31.0-py3-none-any.whl"},
		"files/packages/ab/cd/ef0123/requests-2.31.0-py3-none-any.whl.metadata": {Name: "requests", Version: "2.31.0", File: "packages/ab/cd/ef0123/requests-2.31.0-py3-none-any.whl.metadata", Metadata: true},
		"files/packages/source/c/ctx/ctx-0.2.2.tar.gz":                          {Name: "ctx", Version: "0.2.2", File: "packages/source/c/ctx/ctx-0.2.2.tar.gz"},
	} {
		got, err := parsePyPI(path)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", path, got, err, want)
		}
	}
	for _, path := range []string{
		"", "simple/", "simple", "simple/a/b", "simple/-bad-", "files/packages/x.whl", "files/other/a/b/requests-1.0.tar.gz",
		"files/packages/../../etc/passwd", "files/packages/a/.hidden/requests-1.0.tar.gz", "files/packages/a/b/README.txt", "pypi/requests/json", "files/packages/a//requests-1.0.tar.gz",
	} {
		if got, err := parsePyPI(path); err == nil {
			t.Errorf("%q accepted as %+v", path, got)
		}
	}
}

const simpleIndex = `{
  "meta": {"api-version": "1.1"},
  "name": "ctx",
  "versions": ["0.1.2", "0.2.2", "0.2.6"],
  "files": [
    {"filename": "ctx-0.1.2.tar.gz", "url": "https://files.pythonhosted.org/packages/aa/bb/cc/ctx-0.1.2.tar.gz", "hashes": {"sha256": "1111"}, "requires-python": ">=3.6", "yanked": false},
    {"filename": "ctx-0.1.2-py3-none-any.whl", "url": "https://files.pythonhosted.org/packages/aa/bb/dd/ctx-0.1.2-py3-none-any.whl", "hashes": {"sha256": "2222"}, "core-metadata": {"sha256": "3333"}, "yanked": "broken <build>"},
    {"filename": "ctx-0.2.2.tar.gz", "url": "https://files.pythonhosted.org/packages/aa/bb/ee/ctx-0.2.2.tar.gz", "hashes": {"sha256": "4444"}},
    {"filename": "ctx-0.2.6.tar.gz", "url": "https://files.pythonhosted.org/packages/aa/bb/ff/ctx-0.2.6.tar.gz", "hashes": {"sha256": "5555"}},
    {"filename": "ctx-0.1.2.zip", "url": "https://evil.example/ctx-0.1.2.zip", "hashes": {}}
  ]
}`

func TestRewriteIndex(t *testing.T) {
	files, _ := url.Parse("https://files.pythonhosted.org")
	doc, removed, err := rewriteIndex([]byte(simpleIndex), "ctx", testPolicy(t), files, "http://10.43.0.9:8080/pypi")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "0.2.2,0.2.6" {
		t.Errorf("removed: %v", removed)
	}
	raw, _ := json.Marshal(doc)
	text := string(raw)
	for _, gone := range []string{"0.2.2", "0.2.6", "files.pythonhosted.org", "evil.example", "4444", "5555"} {
		if strings.Contains(text, gone) {
			t.Errorf("%q is still in the index: %s", gone, text)
		}
	}
	for _, kept := range []string{
		`"url":"http://10.43.0.9:8080/pypi/files/packages/aa/bb/cc/ctx-0.1.2.tar.gz"`,
		`"url":"http://10.43.0.9:8080/pypi/files/packages/aa/bb/dd/ctx-0.1.2-py3-none-any.whl"`,
		`"sha256":"1111"`, `"versions":["0.1.2"]`, `"api-version":"1.1"`,
	} {
		if !strings.Contains(text, kept) {
			t.Errorf("%s is missing from the index: %s", kept, text)
		}
	}
	// The same index as the HTML page older clients ask for.
	page := string(indexHTML(doc))
	for _, want := range []string{
		`<a href="http://10.43.0.9:8080/pypi/files/packages/aa/bb/cc/ctx-0.1.2.tar.gz#sha256=1111" data-requires-python="&gt;=3.6">ctx-0.1.2.tar.gz</a>`,
		`<a href="http://10.43.0.9:8080/pypi/files/packages/aa/bb/dd/ctx-0.1.2-py3-none-any.whl#sha256=2222" data-yanked="broken &lt;build&gt;" data-core-metadata="sha256=3333">ctx-0.1.2-py3-none-any.whl</a>`,
		`<meta name="pypi:repository-version" content="1.0">`, `<h1>Links for ctx</h1>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s:\n%s", want, page)
		}
	}
	if strings.Contains(page, "0.2.2") {
		t.Errorf("a denied version is on the page:\n%s", page)
	}
}

// registry is a public registry for the tests: npm and PyPI on one server.
type registry struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
}

func newRegistry(t *testing.T) *registry {
	t.Helper()
	reg := &registry{}
	reg.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reg.mu.Lock()
		reg.requests = append(reg.requests, r.Clone(context.Background()))
		reg.mu.Unlock()
		host := "http://" + r.Host
		switch r.URL.EscapedPath() {
		case "/event-stream":
			w.Header().Set("Content-Type", "application/vnd.npm.install-v1+json")
			_, _ = io.WriteString(w, strings.ReplaceAll(packument, "https://registry.npmjs.org", host))
		case "/event-stream/3.3.5":
			_, _ = io.WriteString(w, `{"name":"event-stream","version":"3.3.5","dist":{"tarball":"`+host+`/event-stream/-/event-stream-3.3.5.tgz"}}`)
		case "/event-stream/-/event-stream-3.3.5.tgz", "/event-stream/-/event-stream-3.3.6.tgz", "/@types/node/-/node-22.5.0.tgz":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "TARBALL "+r.URL.Path)
		case "/simple/ctx/":
			if !strings.Contains(r.Header.Get("Accept"), pypiJSON) {
				t.Errorf("the index was not asked for in JSON: %q", r.Header.Get("Accept"))
			}
			w.Header().Set("Content-Type", pypiJSON)
			_, _ = io.WriteString(w, strings.ReplaceAll(simpleIndex, "https://files.pythonhosted.org", host))
		case "/packages/aa/bb/cc/ctx-0.1.2.tar.gz", "/packages/aa/bb/ee/ctx-0.2.2.tar.gz":
			_, _ = io.WriteString(w, "SDIST "+r.URL.Path)
		case "/redirect/-/redirect-1.0.0.tgz":
			http.Redirect(w, r, "http://elsewhere.example/x.tgz", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(reg.Close)
	return reg
}

type mirror struct {
	*httptest.Server
	registry *registry
	trail    *audit.Memory
	server   *Server
	caller   identity.Caller
	identify error
	metrics  *prometheus.Registry
}

func newMirror(t *testing.T) *mirror {
	t.Helper()
	m := &mirror{registry: newRegistry(t), trail: &audit.Memory{}, metrics: prometheus.NewRegistry(),
		caller: identity.Caller{Namespace: "team-sre", Pod: "sbx-1", Agent: "sre-agent", Session: "s1"}}
	upstream, _ := url.Parse(m.registry.URL)
	index, _ := url.Parse(m.registry.URL + "/simple")
	policy := testPolicy(t)
	m.server = &Server{
		Ready:       func() bool { return true },
		Identify:    func(context.Context, netip.Addr) (identity.Caller, error) { return m.caller, m.identify },
		Policy:      func() *Policy { return policy },
		Audit:       m.trail,
		NPMRegistry: upstream, PyPIIndex: index, PyPIFiles: upstream,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics: NewMetrics(m.metrics),
	}
	m.Server = httptest.NewServer(m.server)
	t.Cleanup(m.Close)
	return m
}

func (m *mirror) get(t *testing.T, path string, headers ...string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, m.URL+path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := m.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body), res.Header
}

func (m *mirror) last(t *testing.T) audit.Event {
	t.Helper()
	events := m.trail.Events()
	if len(events) == 0 {
		t.Fatal("nothing was recorded")
	}
	return events[len(events)-1]
}

func TestMirrorServesNPM(t *testing.T) {
	m := newMirror(t)
	// The index: the denied version is gone and the tarballs point at the mirror.
	status, body, header := m.get(t, "/npm/event-stream", "Accept", "application/vnd.npm.install-v1+json", "Authorization", "Bearer agent-token", "Cookie", "a=b")
	if status != 200 || strings.Contains(body, "3.3.6") || !strings.Contains(body, m.URL+"/npm/event-stream/-/event-stream-3.3.5.tgz") || strings.Contains(body, m.registry.URL) {
		t.Fatalf("index: %d %s", status, body)
	}
	if header.Get("Content-Type") != "application/vnd.npm.install-v1+json" {
		t.Errorf("content type: %s", header.Get("Content-Type"))
	}
	// Nothing of the sandbox's request reaches the registry but the path and what it accepts.
	up := m.registry.requests[0]
	if up.Header.Get("Authorization") != "" || up.Header.Get("Cookie") != "" || up.Header.Get("X-Forwarded-For") != "" || up.Header.Get("Accept") != "application/vnd.npm.install-v1+json" || up.Header.Get("User-Agent") != "atalaya-package-mirror" {
		t.Errorf("headers sent to the registry: %v", up.Header)
	}
	if e := m.last(t); e.Action != ActionIndex || e.Decision != audit.Allow || e.Session != "s1" || e.Agent != "sre-agent" || e.Attributes["package.name"] != "event-stream" || e.Attributes["package.ecosystem"] != NPM {
		t.Errorf("record of the index: %+v", e)
	}

	// A tarball that is allowed: its bytes, as they are, and a record with the session.
	status, body, _ = m.get(t, "/npm/event-stream/-/event-stream-3.3.5.tgz")
	if status != 200 || body != "TARBALL /event-stream/-/event-stream-3.3.5.tgz" {
		t.Fatalf("tarball: %d %s", status, body)
	}
	if e := m.last(t); e.Action != ActionDownload || e.Decision != audit.Allow || e.Session != "s1" || e.Namespace != "team-sre" || e.Pod != "sbx-1" ||
		e.PolicyID != RuleDefaultAllow || e.Attributes["package.version"] != "3.3.5" || e.Attributes["package.file"] != "event-stream-3.3.5.tgz" {
		t.Errorf("record of the download: %+v", e)
	}

	// The malicious version, asked for directly (a lockfile, or a URL the agent was given).
	before := len(m.registry.requests)
	status, body, header = m.get(t, "/npm/event-stream/-/event-stream-3.3.6.tgz")
	if status != 403 || header.Get(ReasonHeader) != ReasonDenied || !strings.Contains(body, "deny-list") || strings.Contains(body, "TARBALL") {
		t.Fatalf("denied tarball: %d %s", status, body)
	}
	if len(m.registry.requests) != before {
		t.Error("a denied download was fetched from the registry")
	}
	if e := m.last(t); e.Action != ActionDownload || e.Decision != audit.Deny || e.Reason != ReasonDenied || e.PolicyID != "package-mirror/deny/npm/event-stream" || e.Session != "s1" {
		t.Errorf("record of the denial: %+v", e)
	}
	// A package that is denied whole: not even its index.
	if status, _, header := m.get(t, "/npm/flatmap-stream"); status != 403 || header.Get(ReasonHeader) != ReasonDenied {
		t.Errorf("index of a denied package: %d", status)
	}
	// The manifest of one version, a scoped tarball, and what the registry does not have.
	if status, body, _ := m.get(t, "/npm/event-stream/3.3.5"); status != 200 || !strings.Contains(body, m.URL+"/npm/event-stream/-/event-stream-3.3.5.tgz") {
		t.Errorf("manifest: %d %s", status, body)
	}
	if status, _, _ := m.get(t, "/npm/event-stream/3.3.6"); status != 403 {
		t.Errorf("manifest of a denied version: %d", status)
	}
	if status, body, _ := m.get(t, "/npm/@types%2fnode/-/node-22.5.0.tgz"); status != 200 || body != "TARBALL /@types/node/-/node-22.5.0.tgz" {
		t.Errorf("scoped tarball: %d %s", status, body)
	}
	if status, _, header := m.get(t, "/npm/no-such-package"); status != 404 || header.Get(ReasonHeader) != ReasonUpstream {
		t.Errorf("unknown package: %d", status)
	}
	// A registry that redirects is not followed to another host.
	if status, _, _ := m.get(t, "/npm/redirect/-/redirect-1.0.0.tgz"); status != 502 {
		t.Errorf("redirect: %d", status)
	}
	if status, body, _ := m.get(t, "/npm/-/ping"); status != 200 || body != "{}" {
		t.Errorf("ping: %d %s", status, body)
	}
	// The metrics tell denials apart, per agent.
	if got := testutil.ToFloat64(m.server.Metrics.Requests.WithLabelValues("team-sre", "sre-agent", NPM, "file", "deny", ReasonDenied)); got != 1 {
		t.Errorf("denied downloads counted: %v", got)
	}
}

func TestMirrorServesPyPI(t *testing.T) {
	m := newMirror(t)
	// pip and uv ask for JSON first; older clients get the HTML page. Either way without the denied versions.
	status, body, header := m.get(t, "/pypi/simple/ctx/", "Accept", pypiJSON+", "+pypiHTML+";q=0.1")
	if status != 200 || header.Get("Content-Type") != pypiJSON || strings.Contains(body, "0.2.2") || !strings.Contains(body, m.URL+"/pypi/files/packages/aa/bb/cc/ctx-0.1.2.tar.gz") {
		t.Fatalf("JSON index: %d %s %s", status, header.Get("Content-Type"), body)
	}
	status, body, header = m.get(t, "/pypi/simple/ctx/", "Accept", "text/html")
	if status != 200 || !strings.HasPrefix(header.Get("Content-Type"), "text/html") || strings.Contains(body, "0.2.2") ||
		!strings.Contains(body, `<a href="`+m.URL+`/pypi/files/packages/aa/bb/cc/ctx-0.1.2.tar.gz#sha256=1111"`) {
		t.Fatalf("HTML index: %d %s", status, body)
	}
	status, body, _ = m.get(t, "/pypi/files/packages/aa/bb/cc/ctx-0.1.2.tar.gz")
	if status != 200 || body != "SDIST /packages/aa/bb/cc/ctx-0.1.2.tar.gz" {
		t.Fatalf("file: %d %s", status, body)
	}
	if e := m.last(t); e.Action != ActionDownload || e.Decision != audit.Allow || e.Attributes["package.ecosystem"] != PyPI || e.Attributes["package.name"] != "ctx" || e.Attributes["package.version"] != "0.1.2" || e.Session != "s1" {
		t.Errorf("record: %+v", e)
	}
	before := len(m.registry.requests)
	status, body, header = m.get(t, "/pypi/files/packages/aa/bb/ee/ctx-0.2.2.tar.gz")
	if status != 403 || header.Get(ReasonHeader) != ReasonDenied || strings.Contains(body, "SDIST") || len(m.registry.requests) != before {
		t.Fatalf("denied file: %d %s", status, body)
	}
	if status, _, _ := m.get(t, "/pypi/simple/python3-dateutil/"); status != 403 {
		t.Errorf("index of a denied project: %d", status)
	}
	// Not an open proxy to the files host.
	for _, path := range []string{"/pypi/files/other/x/y/ctx-0.1.2.tar.gz", "/pypi/files/packages/..%2f..%2fadmin/ctx-0.1.2.tar.gz", "/pypi/simple/", "/other/thing", "/"} {
		if status, _, header := m.get(t, path); status != 404 || header.Get(ReasonHeader) != ReasonBadRequest {
			t.Errorf("%s: %d %s", path, status, header.Get(ReasonHeader))
		}
	}
}

func TestMirrorFailsClosed(t *testing.T) {
	m := newMirror(t)
	// The audit trail is down: what policy allows is refused, and nothing is fetched.
	m.trail.Err = errors.New("the database is down")
	before := len(m.registry.requests)
	status, body, header := m.get(t, "/npm/event-stream/-/event-stream-3.3.5.tgz")
	if status != 503 || header.Get(ReasonHeader) != ReasonAuditDown || strings.Contains(body, "TARBALL") || len(m.registry.requests) != before {
		t.Fatalf("download without an audit trail: %d %s", status, body)
	}
	if status, _, _ := m.get(t, "/pypi/simple/ctx/"); status != 503 {
		t.Errorf("index without an audit trail: %d", status)
	}
	// A denial stays a denial.
	if status, _, header := m.get(t, "/npm/event-stream/-/event-stream-3.3.6.tgz"); status != 403 || header.Get(ReasonHeader) != ReasonDenied {
		t.Errorf("denial without an audit trail: %d", status)
	}
	m.trail.Err = nil

	// Only the sandbox of a session is served: not a warm sandbox, not another pod.
	m.identify = &identity.Error{Reason: "not-claimed", Detail: "the sandbox has not been claimed by a session"}
	if status, _, header := m.get(t, "/npm/event-stream/-/event-stream-3.3.5.tgz"); status != 403 || header.Get(ReasonHeader) != "not-claimed" {
		t.Errorf("unclaimed sandbox: %d %s", status, header.Get(ReasonHeader))
	}
	m.identify = errors.New("no pod has that address")
	if status, _, header := m.get(t, "/pypi/simple/ctx/"); status != 403 || header.Get(ReasonHeader) != ReasonUnknownCaller {
		t.Errorf("unknown caller: %d %s", status, header.Get(ReasonHeader))
	}
	if e := m.last(t); e.Decision != audit.Deny || e.Reason != ReasonUnknownCaller {
		t.Errorf("record of the unknown caller: %+v", e)
	}
	m.identify = nil
	// Before the sessions are loaded, nothing.
	m.server.Ready = func() bool { return false }
	if status, _, header := m.get(t, "/npm/event-stream"); status != 503 || header.Get(ReasonHeader) != ReasonNotReady {
		t.Errorf("not ready: %d", status)
	}
	m.server.Ready = func() bool { return true }
	// Downloads only: no publishing, no audit endpoint.
	req, _ := http.NewRequest(http.MethodPut, m.URL+"/npm/my-package", strings.NewReader("{}"))
	res, err := m.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 404 || res.Header.Get(ReasonHeader) != ReasonBadRequest {
		t.Errorf("PUT: %d", res.StatusCode)
	}
	// The registry is down.
	m.registry.Close()
	if status, _, header := m.get(t, "/npm/event-stream/-/event-stream-3.3.5.tgz"); status != 502 || header.Get(ReasonHeader) != ReasonUpstream {
		t.Errorf("registry down: %d", status)
	}
}

func TestSandboxEnv(t *testing.T) {
	got := map[string]string{}
	for _, e := range SandboxEnv("http://10.43.0.9:8080/") {
		if _, twice := got[e.Name]; twice {
			t.Errorf("%s is set twice", e.Name)
		}
		got[e.Name] = e.Value
	}
	for name, want := range map[string]string{
		"NPM_CONFIG_REGISTRY": "http://10.43.0.9:8080/npm/", "npm_config_registry": "http://10.43.0.9:8080/npm/",
		"YARN_NPM_REGISTRY_SERVER": "http://10.43.0.9:8080/npm", "YARN_UNSAFE_HTTP_WHITELIST": "10.43.0.9",
		"PIP_INDEX_URL": "http://10.43.0.9:8080/pypi/simple/", "PIP_TRUSTED_HOST": "10.43.0.9:8080",
		"UV_DEFAULT_INDEX": "http://10.43.0.9:8080/pypi/simple/", "PIP_DISABLE_PIP_VERSION_CHECK": "1",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	// The paths the variables name are paths the mirror serves.
	for _, name := range []string{"NPM_CONFIG_REGISTRY", "PIP_INDEX_URL"} {
		u, err := url.Parse(got[name])
		if err != nil || (!strings.HasPrefix(u.Path, "/npm/") && !strings.HasPrefix(u.Path, "/pypi/simple/")) {
			t.Errorf("%s = %q", name, got[name])
		}
	}
}
