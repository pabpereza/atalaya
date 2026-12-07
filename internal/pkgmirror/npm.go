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
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// npmName is what an npm package name looks like, scope included. Old
// packages have upper-case names; they are compared in lower case.
var npmName = regexp.MustCompile(`^(@[A-Za-z0-9~-][A-Za-z0-9._~-]*/)?[A-Za-z0-9~-][A-Za-z0-9._~-]*$`)

// npmVersion is what a version in a path looks like (semver, loosely).
var npmVersion = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]*$`)

// npmRequest is what a path of the npm registry asks for.
type npmRequest struct {
	// Name of the package, scope included.
	Name string
	// Version, for a tarball or the manifest of one version; empty for the
	// index of the package (its "packument").
	Version string
	// File is the tarball's file name; empty for metadata.
	File string
}

var errNotNPM = errors.New("not a request of the npm registry that the mirror serves")

// parseNPM reads the path of a request, without the mirror's prefix:
//
//	<name>                      the index of a package
//	<name>/<version>            the manifest of one version
//	<name>/-/<file>.tgz         a tarball
//
// where <name> is "name" or "@scope/name" (a client may send the slash of a
// scope escaped).
func parseNPM(escapedPath string) (npmRequest, error) {
	path, err := url.PathUnescape(strings.Trim(escapedPath, "/"))
	if err != nil || path == "" || strings.Contains(path, "..") || strings.ContainsAny(path, "\\?#%") {
		return npmRequest{}, errNotNPM
	}
	parts := strings.Split(path, "/")
	var req npmRequest
	if strings.HasPrefix(parts[0], "@") {
		if len(parts) < 2 {
			return npmRequest{}, errNotNPM
		}
		req.Name, parts = parts[0]+"/"+parts[1], parts[2:]
	} else {
		req.Name, parts = parts[0], parts[1:]
	}
	if !npmName.MatchString(req.Name) || strings.HasPrefix(req.Name, "-") {
		// "-/..." are the registry's own endpoints (search, audits, login): not served.
		return npmRequest{}, errNotNPM
	}
	switch {
	case len(parts) == 0:
		return req, nil
	case len(parts) == 1 && npmVersion.MatchString(parts[0]):
		req.Version = parts[0]
		return req, nil
	case len(parts) == 2 && parts[0] == "-" && strings.HasSuffix(parts[1], ".tgz"):
		// "<name without scope>-<version>.tgz".
		base := req.Name[strings.LastIndex(req.Name, "/")+1:]
		version := strings.TrimSuffix(parts[1], ".tgz")
		if !strings.HasPrefix(version, base+"-") {
			return npmRequest{}, errNotNPM
		}
		version = strings.TrimPrefix(version, base+"-")
		if !npmVersion.MatchString(version) {
			return npmRequest{}, errNotNPM
		}
		req.Version, req.File = version, parts[1]
		return req, nil
	}
	return npmRequest{}, errNotNPM
}

// npmUpstreamPath is the path of the request on the public registry.
func (r npmRequest) upstreamPath() string {
	name := url.PathEscape(r.Name) // "@scope%2Fname", as the registry wants it
	switch {
	case r.File != "":
		// The tarball's path keeps the slash of the scope.
		return "/" + strings.Replace(name, "%2F", "/", 1) + "/-/" + url.PathEscape(r.File)
	case r.Version != "":
		return "/" + name + "/" + url.PathEscape(r.Version)
	}
	return "/" + name
}

// rewriteTarball points the tarball of a version at the mirror. Only a URL
// of the upstream registry is rewritten; anything else is left as it is
// (the sandbox cannot reach it, and that is the right outcome).
func rewriteTarball(manifest map[string]any, upstream *url.URL, mirrorBase string) {
	dist, _ := manifest["dist"].(map[string]any)
	tarball, _ := dist["tarball"].(string)
	if tarball == "" {
		return
	}
	u, err := url.Parse(tarball)
	if err != nil || !strings.EqualFold(u.Host, upstream.Host) {
		return
	}
	path := u.EscapedPath()
	if base := strings.TrimSuffix(upstream.EscapedPath(), "/"); base != "" {
		path = strings.TrimPrefix(path, base)
	}
	dist["tarball"] = strings.TrimSuffix(mirrorBase, "/") + path
}

// rewritePackument prepares the index of an npm package for a sandbox: the
// tarballs go through the mirror, and the versions the policy refuses are
// gone, with the tags that pointed at them. It returns the versions it
// removed. When "latest" pointed at a removed version it moves to the
// newest version left that is not a pre-release.
func rewritePackument(body []byte, name string, policy *Policy, upstream *url.URL, mirrorBase string) ([]byte, []string, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, nil, err
	}
	versions, _ := doc["versions"].(map[string]any)
	times, _ := doc["time"].(map[string]any)
	var removed []string
	for version, raw := range versions {
		if !policy.Decide(NPM, name, version).Allowed {
			removed = append(removed, version)
			delete(versions, version)
			delete(times, version)
			continue
		}
		if manifest, ok := raw.(map[string]any); ok {
			rewriteTarball(manifest, upstream, mirrorBase)
		}
	}
	sort.Strings(removed)
	if tags, ok := doc["dist-tags"].(map[string]any); ok {
		for tag, v := range tags {
			if version, _ := v.(string); version != "" {
				if _, left := versions[version]; !left {
					delete(tags, tag)
				}
			}
		}
		if _, has := tags["latest"]; !has && len(removed) > 0 {
			if newest := newestVersion(versions, times); newest != "" {
				tags["latest"] = newest
			}
		}
	}
	out, err := json.Marshal(doc)
	return out, removed, err
}

// newestVersion picks the most recently published version that is not a
// pre-release, by the index's own publication times; without times, none.
func newestVersion(versions, times map[string]any) string {
	best, bestTime := "", ""
	for version := range versions {
		if strings.Contains(version, "-") {
			continue
		}
		if at, _ := times[version].(string); at > bestTime {
			best, bestTime = version, at
		}
	}
	return best
}

// rewriteManifest prepares the manifest of one version.
func rewriteManifest(body []byte, upstream *url.URL, mirrorBase string) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	rewriteTarball(doc, upstream, mirrorBase)
	return json.Marshal(doc)
}
