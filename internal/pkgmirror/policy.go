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

// Package pkgmirror is the platform's package mirror: the one place an
// agent installs packages from (npm and PyPI), so that the public
// registries never have to be opened in an AgentPolicy.
//
// It forwards each request to the public registry, on behalf of a sandbox
// it has identified, after checking the package and its version against a
// deny-list (known malicious releases) and, optionally, an allow-list. The
// index of a package is rewritten so that its files are downloaded through
// the mirror too, and the versions that are denied are taken out of it, so
// that a resolver does not pick them. Every decision is recorded in the
// audit trail with the session; a download that cannot be recorded is
// refused.
//
// It is not a cache and it does not scan packages: it applies a list.
package pkgmirror

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

// Ecosystems.
const (
	NPM  = "npm"
	PyPI = "pypi"
)

// Reasons of a decision, as the audit trail and the metrics name them.
const (
	ReasonAllowed        = "allowed"
	ReasonDenied         = "package-denied"       // on the deny-list
	ReasonNotAllowed     = "package-not-allowed"  // an allow-list is in force and does not name it
	ReasonUnknownVersion = "unknown-version"      // some versions are restricted and the file does not say which it is
	ReasonBadRequest     = "bad-request"          // not something a package manager asks for
	ReasonUnknownCaller  = "caller-unknown"       // not a sandbox of a session
	ReasonNotReady       = "not-ready"            // the mirror has not loaded sessions yet
	ReasonAuditDown      = "audit-unavailable"    // allowed, and it could not be recorded
	ReasonUpstream       = "upstream-unavailable" // the public registry did not answer
)

// Rules, as policy.id names them.
const (
	RuleDefaultAllow = "builtin/package-mirror-default-allow"
	RuleDefaultDeny  = "builtin/package-mirror-default-deny"
	RuleInput        = "builtin/package-mirror-input"
)

// Entry names a package and, optionally, some of its versions.
type Entry struct {
	// Name of the package, as its registry names it ("event-stream",
	// "@scope/name", "python3-dateutil").
	Name string `json:"name"`
	// Versions the entry is about, exactly as published. Empty, or "*":
	// every version.
	Versions []string `json:"versions,omitempty"`
	// Reason says why, for whoever reads the denial (an advisory, a date).
	Reason string `json:"reason,omitempty"`
}

// Lists are the rules of one ecosystem.
type Lists struct {
	// Deny: these are refused. A denial wins over the allow-list.
	Deny []Entry `json:"deny,omitempty"`
	// Allow: when it has entries, only these may be installed.
	Allow []Entry `json:"allow,omitempty"`
}

// File is the mirror's configuration, as its ConfigMap holds it.
type File struct {
	NPM  Lists `json:"npm,omitempty"`
	PyPI Lists `json:"pypi,omitempty"`
}

// Decision is the verdict on a package.
type Decision struct {
	Allowed bool
	// Reason is a stable code; Message explains it to a person; Rule is the
	// entry behind it.
	Reason, Message, Rule string
}

type rule struct {
	// all: the entry is about every version.
	all      bool
	versions map[string]bool
	why      string
}

func (r *rule) matches(version string) bool { return r != nil && (r.all || r.versions[version]) }

type compiled struct {
	deny, allow map[string]*rule
	// allowList tells whether an allow-list is in force.
	allowList bool
}

// Policy is the compiled configuration.
type Policy struct {
	by map[string]*compiled
}

var separators = regexp.MustCompile(`[-_.]+`)

// Normalize gives a package name the form its registry compares names in:
// lower case for npm; lower case with runs of "-", "_" and "." as one "-"
// for PyPI (PEP 503).
func Normalize(ecosystem, name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if ecosystem == PyPI {
		name = separators.ReplaceAllString(name, "-")
	}
	return name
}

func compile(ecosystem string, entries []Entry) (map[string]*rule, error) {
	out := map[string]*rule{}
	for _, e := range entries {
		name := Normalize(ecosystem, e.Name)
		if name == "" {
			return nil, fmt.Errorf("%s: an entry has no name", ecosystem)
		}
		r := out[name]
		if r == nil {
			r = &rule{versions: map[string]bool{}}
			out[name] = r
		}
		if r.why == "" {
			r.why = e.Reason
		}
		if len(e.Versions) == 0 {
			r.all = true
		}
		for _, v := range e.Versions {
			v = strings.TrimSpace(v)
			switch v {
			case "":
				return nil, fmt.Errorf("%s: %s has an empty version", ecosystem, e.Name)
			case "*":
				r.all = true
			default:
				r.versions[v] = true
			}
		}
	}
	return out, nil
}

// Compile checks a configuration and prepares it.
func Compile(f File) (*Policy, error) {
	p := &Policy{by: map[string]*compiled{}}
	for ecosystem, lists := range map[string]Lists{NPM: f.NPM, PyPI: f.PyPI} {
		deny, err := compile(ecosystem, lists.Deny)
		if err != nil {
			return nil, err
		}
		allow, err := compile(ecosystem, lists.Allow)
		if err != nil {
			return nil, err
		}
		p.by[ecosystem] = &compiled{deny: deny, allow: allow, allowList: len(lists.Allow) > 0}
	}
	return p, nil
}

// Load reads a configuration file (YAML or JSON). Unknown fields are an
// error: a misspelt "deny" must not become an empty list.
func Load(path string) (*Policy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f File
	if err := yaml.UnmarshalStrict(raw, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return Compile(f)
}

func (p *Policy) lists(ecosystem string) *compiled {
	if p == nil || p.by[ecosystem] == nil {
		return &compiled{}
	}
	return p.by[ecosystem]
}

func ruleID(list, ecosystem, name string) string {
	return "package-mirror/" + list + "/" + ecosystem + "/" + name
}

// Decide judges one version of a package. An empty version means the file
// asked for does not say which version it is: it passes only if no rule
// about the package depends on the version.
func (p *Policy) Decide(ecosystem, name, version string) Decision {
	l := p.lists(ecosystem)
	name = Normalize(ecosystem, name)
	if d := l.deny[name]; d != nil {
		if d.matches(version) {
			msg := fmt.Sprintf("%s %s@%s is on the platform's deny-list", ecosystem, name, version)
			if d.all {
				msg = fmt.Sprintf("%s package %s is on the platform's deny-list", ecosystem, name)
			}
			if d.why != "" {
				msg += ": " + d.why
			}
			return Decision{Reason: ReasonDenied, Message: msg, Rule: ruleID("deny", ecosystem, name)}
		}
		if version == "" {
			return Decision{Reason: ReasonUnknownVersion, Rule: ruleID("deny", ecosystem, name),
				Message: fmt.Sprintf("some versions of %s package %s are denied and this file does not say which version it is", ecosystem, name)}
		}
	}
	if l.allowList {
		a := l.allow[name]
		switch {
		case a == nil:
			return Decision{Reason: ReasonNotAllowed, Rule: RuleDefaultDeny, Message: fmt.Sprintf("%s package %s is not on the platform's allow-list", ecosystem, name)}
		case version == "" && !a.all:
			return Decision{Reason: ReasonUnknownVersion, Rule: ruleID("allow", ecosystem, name),
				Message: fmt.Sprintf("only some versions of %s package %s are allowed and this file does not say which version it is", ecosystem, name)}
		case !a.matches(version) && !a.all:
			return Decision{Reason: ReasonNotAllowed, Rule: ruleID("allow", ecosystem, name), Message: fmt.Sprintf("%s %s@%s is not on the platform's allow-list", ecosystem, name, version)}
		}
		return Decision{Allowed: true, Reason: ReasonAllowed, Rule: ruleID("allow", ecosystem, name)}
	}
	return Decision{Allowed: true, Reason: ReasonAllowed, Rule: RuleDefaultAllow}
}

// DecideIndex judges a request for the index of a package (the list of its
// versions). It is refused when no version could be installed anyway: the
// whole package is denied, or an allow-list does not name it. Otherwise the
// index is served without the versions Decide refuses.
func (p *Policy) DecideIndex(ecosystem, name string) Decision {
	l := p.lists(ecosystem)
	name = Normalize(ecosystem, name)
	if d := l.deny[name]; d != nil && d.all {
		return p.Decide(ecosystem, name, "*")
	}
	if l.allowList && l.allow[name] == nil {
		return p.Decide(ecosystem, name, "*")
	}
	rule := RuleDefaultAllow
	if l.allowList {
		rule = ruleID("allow", ecosystem, name)
	}
	return Decision{Allowed: true, Reason: ReasonAllowed, Rule: rule}
}
