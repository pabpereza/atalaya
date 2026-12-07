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
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// pypiName is what a project name looks like (PEP 508).
var pypiName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

// pypiRequest is what a path of the mirror's PyPI side asks for.
type pypiRequest struct {
	// Name of the project, normalized.
	Name string
	// File is the path of a distribution file on the files host
	// ("packages/…/requests-2.31.0.tar.gz"); empty for the index of a project.
	File string
	// Version of the file, when its name says it.
	Version string
	// Metadata: the request is for the file's metadata (PEP 658), not the file.
	Metadata bool
}

var errNotPyPI = errors.New("not a request of the Python package index that the mirror serves")

// sdistSuffixes are the endings of source distributions.
var sdistSuffixes = []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tgz", ".zip"}

// distribution reads the project and the version off a distribution's file
// name: wheels are "<name>-<version>[-<build>]-<python>-<abi>-<platform>.whl"
// (PEP 427: no dash inside the name), eggs start the same way, and source
// distributions are "<name>-<version>.<ext>". The version is empty when
// the name does not follow any of them.
func distribution(file string) (name, version string) {
	switch {
	case strings.HasSuffix(file, ".whl"), strings.HasSuffix(file, ".egg"):
		parts := strings.Split(file[:len(file)-4], "-")
		if len(parts) < 2 {
			return "", ""
		}
		return Normalize(PyPI, parts[0]), parts[1]
	}
	for _, suffix := range sdistSuffixes {
		if strings.HasSuffix(file, suffix) {
			stem := strings.TrimSuffix(file, suffix)
			i := strings.LastIndex(stem, "-")
			if i <= 0 || i == len(stem)-1 {
				return Normalize(PyPI, stem), ""
			}
			return Normalize(PyPI, stem[:i]), stem[i+1:]
		}
	}
	return "", ""
}

// parsePyPI reads the path of a request, without the mirror's prefix:
//
//	simple/<project>/           the index of a project (PEP 503 and 691)
//	files/packages/<…>/<file>   a distribution file, or "<file>.metadata"
func parsePyPI(escapedPath string) (pypiRequest, error) {
	path, err := url.PathUnescape(strings.Trim(escapedPath, "/"))
	if err != nil || strings.Contains(path, "..") || strings.ContainsAny(path, "\\?#%") {
		return pypiRequest{}, errNotPyPI
	}
	parts := strings.Split(path, "/")
	switch {
	case len(parts) == 2 && parts[0] == "simple" && pypiName.MatchString(parts[1]):
		return pypiRequest{Name: Normalize(PyPI, parts[1])}, nil
	case len(parts) >= 4 && parts[0] == "files" && parts[1] == "packages":
		for _, p := range parts {
			if p == "" || strings.HasPrefix(p, ".") {
				return pypiRequest{}, errNotPyPI
			}
		}
		req := pypiRequest{File: strings.Join(parts[1:], "/")}
		file := parts[len(parts)-1]
		if strings.HasSuffix(file, ".metadata") {
			req.Metadata, file = true, strings.TrimSuffix(file, ".metadata")
		}
		req.Name, req.Version = distribution(file)
		if req.Name == "" {
			return pypiRequest{}, errNotPyPI
		}
		return req, nil
	}
	return pypiRequest{}, errNotPyPI
}

// PyPI's media types (PEP 691).
const (
	pypiJSON = "application/vnd.pypi.simple.v1+json"
	pypiHTML = "application/vnd.pypi.simple.v1+html"
)

// rewriteIndex prepares the index of a project, as the upstream gives it
// in JSON (PEP 691): the files are downloaded through the mirror, and those
// of versions the policy refuses are gone. Files on a host other than the
// index's files host are dropped too: the sandbox could not fetch them, and
// the mirror only speaks for the hosts it is configured with. It returns
// the index as a document and the versions it removed.
func rewriteIndex(body []byte, name string, policy *Policy, files *url.URL, mirrorBase string) (map[string]any, []string, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, nil, err
	}
	list, _ := doc["files"].([]any)
	kept := make([]any, 0, len(list))
	removed := map[string]bool{}
	for _, raw := range list {
		file, _ := raw.(map[string]any)
		filename, _ := file["filename"].(string)
		href, _ := file["url"].(string)
		u, err := url.Parse(href)
		if file == nil || filename == "" || err != nil || !strings.EqualFold(u.Host, files.Host) {
			continue
		}
		_, version := distribution(filename)
		if !policy.Decide(PyPI, name, version).Allowed {
			if version != "" {
				removed[version] = true
			}
			continue
		}
		file["url"] = strings.TrimSuffix(mirrorBase, "/") + "/files" + u.EscapedPath()
		kept = append(kept, file)
	}
	doc["files"] = kept
	if versions, ok := doc["versions"].([]any); ok {
		left := make([]any, 0, len(versions))
		for _, v := range versions {
			if s, _ := v.(string); !removed[s] && policy.Decide(PyPI, name, s).Allowed {
				left = append(left, v)
			} else if s != "" {
				removed[s] = true
			}
		}
		doc["versions"] = left
	}
	out := make([]string, 0, len(removed))
	for v := range removed {
		out = append(out, v)
	}
	sort.Strings(out)
	return doc, out, nil
}

// indexHTML renders an index as the HTML page of PEP 503, for the clients
// that do not take JSON.
func indexHTML(doc map[string]any) []byte {
	name, _ := doc["name"].(string)
	var b strings.Builder
	fmt.Fprintf(&b, "<!DOCTYPE html>\n<html>\n  <head>\n    <meta name=\"pypi:repository-version\" content=\"1.0\">\n    <title>Links for %[1]s</title>\n  </head>\n  <body>\n    <h1>Links for %[1]s</h1>\n", html.EscapeString(name))
	files, _ := doc["files"].([]any)
	for _, raw := range files {
		file, _ := raw.(map[string]any)
		href, _ := file["url"].(string)
		// One hash goes in the fragment; sha256 if there is one.
		hashes, _ := file["hashes"].(map[string]any)
		if digest, _ := hashes["sha256"].(string); digest != "" {
			href += "#sha256=" + digest
		} else {
			for algorithm, v := range hashes {
				if digest, _ := v.(string); digest != "" {
					href += "#" + algorithm + "=" + digest
					break
				}
			}
		}
		attrs := ""
		if requires, _ := file["requires-python"].(string); requires != "" {
			attrs += fmt.Sprintf(` data-requires-python="%s"`, html.EscapeString(requires))
		}
		switch yanked := file["yanked"].(type) {
		case string:
			attrs += fmt.Sprintf(` data-yanked="%s"`, html.EscapeString(yanked))
		case bool:
			if yanked {
				attrs += ` data-yanked=""`
			}
		}
		for _, key := range []string{"core-metadata", "dist-info-metadata"} {
			switch meta := file[key].(type) {
			case bool:
				if meta {
					attrs += fmt.Sprintf(` data-%s="true"`, key)
				}
			case map[string]any:
				value := "true"
				if digest, _ := meta["sha256"].(string); digest != "" {
					value = "sha256=" + digest
				}
				attrs += fmt.Sprintf(` data-%s="%s"`, key, html.EscapeString(value))
			}
		}
		filename, _ := file["filename"].(string)
		fmt.Fprintf(&b, "    <a href=\"%s\"%s>%s</a><br />\n", html.EscapeString(href), attrs, html.EscapeString(filename))
	}
	b.WriteString("  </body>\n</html>\n")
	return []byte(b.String())
}
