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

// Package sshexec runs allow-listed commands over SSH for the connectors of
// type "ssh". It has two halves: this file decides whether a
// request may run and builds exactly what will run; run.go runs it.
//
// What an agent sends is a host, a binary and an argument vector. Nothing of
// it is ever interpreted:
//
//   - the host and the binary must be on the connector's lists, as written;
//   - the arguments must fit one of the binary's entries: a fixed vector whose
//     parameters match their (anchored) regular expressions, or flags allowed
//     one by one;
//   - no argument may hold a control character (newlines included), and a
//     value may not start with "-", so it can never pass for an option;
//   - the SSH protocol hands the server one string, which the account's shell
//     splits again. Every element is therefore single-quoted, so the shell
//     can only rebuild the same vector: ";", "&&", "|", "$()" and the like
//     stay ordinary characters inside one argument. The line starts with
//     "exec env", so the shell is replaced by the binary, looked up in PATH:
//     never a shell builtin, function or alias.
package sshexec

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Reasons a request is refused. They are stable: audit events and tests use them.
const (
	ReasonBadRequest          = "bad-request"
	ReasonHostNotAllowed      = "host-not-allowed"
	ReasonCommandNotAllowed   = "command-not-allowed"
	ReasonArgumentsNotAllowed = "arguments-not-allowed"
)

// Limits on what a request may carry, whatever the connector allows.
const (
	MaxArguments      = 64
	MaxArgumentLength = 4096
)

// DefaultTTL of a certificate when the connector sets none.
const DefaultTTL = 5 * time.Minute

// Refusal is a request that will not run.
type Refusal struct{ Reason, Message string }

func (r *Refusal) Error() string { return r.Reason + ": " + r.Message }

func refuse(reason, format string, args ...any) error {
	return &Refusal{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// defaultEnv switches pagers off and tells programs there is no terminal.
// The connector's own env is applied on top.
var defaultEnv = map[string]string{
	"PAGER":         "cat",
	"SYSTEMD_PAGER": "cat",
	"GIT_PAGER":     "cat",
	"MANPAGER":      "cat",
	"LESSSECURE":    "1",
	"TERM":          "dumb",
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type flagSpec struct {
	value *regexp.Regexp // nil: the flag takes no value
}

// command is one entry of the allow-list.
type command struct {
	// fixed mode: the vector, where a nil literal means a parameter.
	fixed  bool
	args   []string
	params []*regexp.Regexp // same length as args; nil for a literal
	// flags mode.
	flags map[string]flagSpec
}

// Policy is a compiled SSHConnector.
type Policy struct {
	User      string
	Port      int
	Principal string
	TTL       time.Duration
	// SignPath is the signing endpoint of the certificate authority.
	SignPath string

	hosts    map[string]bool
	commands map[string][]command
	env      []string // "NAME=value", sorted
	hostKeys map[string][]ssh.PublicKey
}

func anchored(expr string) (*regexp.Regexp, error) {
	return regexp.Compile(`^(?:` + expr + `)$`)
}

// Compile checks a connector and prepares it. An error means the connector
// can never be served as written.
func Compile(spec *atalayav1.SSHConnector) (*Policy, error) {
	if spec == nil {
		return nil, errors.New("no ssh block")
	}
	p := &Policy{
		User: spec.User, Port: int(spec.Port), Principal: spec.Auth.Principal, TTL: DefaultTTL,
		SignPath: spec.Auth.SecretRef.Path,
		hosts:    map[string]bool{}, commands: map[string][]command{}, hostKeys: map[string][]ssh.PublicKey{},
	}
	if p.Port == 0 {
		p.Port = 22
	}
	if spec.Auth.TTL != nil && spec.Auth.TTL.Duration > 0 {
		p.TTL = spec.Auth.TTL.Duration
	}
	if p.TTL < 10*time.Second || p.TTL > time.Hour {
		return nil, fmt.Errorf("auth.ttl %s: certificates last between 10s and 1h", p.TTL)
	}
	if p.User == "" || p.Principal == "" {
		return nil, errors.New("user and auth.principal are required")
	}
	if store := spec.Auth.SecretRef.Store; store != "" && store != atalayav1.SecretStoreOpenBao {
		return nil, fmt.Errorf("auth.secretRef.store %q: the SSH certificate authority lives in OpenBao", store)
	}
	if parts := strings.Split(p.SignPath, "/"); len(parts) != 3 || parts[1] != "sign" || parts[0] == "" || parts[2] == "" {
		return nil, fmt.Errorf("auth.secretRef.path %q: want <mount>/sign/<role>, the signing endpoint of the SSH certificate authority", p.SignPath)
	}

	// Host keys: every host needs at least one, or nobody could tell it from
	// an impostor.
	for i, line := range spec.KnownHosts {
		_, names, key, _, _, err := ssh.ParseKnownHosts([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("knownHosts[%d]: %v", i, err)
		}
		for _, name := range names {
			if strings.HasPrefix(name, "|") {
				return nil, fmt.Errorf("knownHosts[%d]: hashed host names are not supported", i)
			}
			p.hostKeys[name] = append(p.hostKeys[name], key)
		}
	}
	for _, h := range spec.Hosts {
		p.hosts[h] = true
		if len(p.keysOf(h)) == 0 {
			return nil, fmt.Errorf("host %s has no key in knownHosts", h)
		}
	}
	if len(p.hosts) == 0 {
		return nil, errors.New("no hosts")
	}

	for i, c := range spec.Commands {
		if c.Binary == "" || strings.ContainsAny(c.Binary, "= \t'\"\\") {
			return nil, fmt.Errorf("commands[%d]: invalid binary %q", i, c.Binary)
		}
		if len(c.Args) > 0 && len(c.AllowedFlags) > 0 {
			return nil, fmt.Errorf("commands[%d] (%s): args and allowedFlags are mutually exclusive", i, c.Binary)
		}
		entry := command{fixed: len(c.AllowedFlags) == 0}
		used := map[string]bool{}
		for j, a := range c.Args {
			if err := checkText(a); err != nil {
				return nil, fmt.Errorf("commands[%d] (%s): args[%d]: %v", i, c.Binary, j, err)
			}
			var param *regexp.Regexp
			if name, ok := placeholder(a); ok {
				expr, defined := c.Params[name]
				if !defined {
					return nil, fmt.Errorf("commands[%d] (%s): parameter {%s} has no entry in params", i, c.Binary, name)
				}
				re, err := anchored(expr)
				if err != nil {
					return nil, fmt.Errorf("commands[%d] (%s): params.%s: %v", i, c.Binary, name, err)
				}
				param, used[name] = re, true
			}
			entry.args, entry.params = append(entry.args, a), append(entry.params, param)
		}
		for name := range c.Params {
			if !used[name] {
				return nil, fmt.Errorf("commands[%d] (%s): params.%s is not used in args", i, c.Binary, name)
			}
		}
		if len(c.AllowedFlags) > 0 {
			entry.flags = map[string]flagSpec{}
			for _, f := range c.AllowedFlags {
				if !strings.HasPrefix(f.Flag, "-") || f.Flag == "-" || f.Flag == "--" || strings.Contains(f.Flag, "=") {
					return nil, fmt.Errorf("commands[%d] (%s): invalid flag %q", i, c.Binary, f.Flag)
				}
				spec := flagSpec{}
				if f.Value != "" {
					re, err := anchored(f.Value)
					if err != nil {
						return nil, fmt.Errorf("commands[%d] (%s): flag %s: %v", i, c.Binary, f.Flag, err)
					}
					spec.value = re
				}
				entry.flags[f.Flag] = spec
			}
		}
		p.commands[c.Binary] = append(p.commands[c.Binary], entry)
	}
	if len(p.commands) == 0 {
		return nil, errors.New("no commands")
	}

	env := map[string]string{}
	for k, v := range defaultEnv {
		env[k] = v
	}
	for k, v := range spec.Env {
		if !envName.MatchString(k) {
			return nil, fmt.Errorf("env: invalid variable name %q", k)
		}
		if err := checkText(v); err != nil {
			return nil, fmt.Errorf("env.%s: %v", k, err)
		}
		env[k] = v
	}
	for k, v := range env {
		p.env = append(p.env, k+"="+v)
	}
	sort.Strings(p.env)
	return p, nil
}

// placeholder tells whether an element of a fixed vector is "{name}".
func placeholder(arg string) (string, bool) {
	if len(arg) > 2 && strings.HasPrefix(arg, "{") && strings.HasSuffix(arg, "}") {
		if name := arg[1 : len(arg)-1]; envName.MatchString(name) {
			return name, true
		}
	}
	return "", false
}

// checkText refuses what must never reach a command line: invalid UTF-8 and
// control characters (NUL, newlines, escapes).
func checkText(s string) error {
	if len(s) > MaxArgumentLength {
		return fmt.Errorf("longer than %d bytes", MaxArgumentLength)
	}
	if !utf8.ValidString(s) {
		return errors.New("not valid UTF-8")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == ' ' || r == ' ' {
			return errors.New("control characters (newlines included) are not allowed")
		}
	}
	return nil
}

// Request is what an agent asks to run.
type Request struct {
	Host    string
	Command string
	Args    []string
}

// Validate decides whether the request may run and returns the argument
// vector that will: the binary followed by the arguments, exactly as given.
func (p *Policy) Validate(req Request) ([]string, error) {
	if req.Host == "" || req.Command == "" {
		return nil, refuse(ReasonBadRequest, "host and command are required")
	}
	if !p.hosts[req.Host] {
		return nil, refuse(ReasonHostNotAllowed, "host %q is not one of the connector's hosts", clip(req.Host))
	}
	entries, ok := p.commands[req.Command]
	if !ok {
		return nil, refuse(ReasonCommandNotAllowed, "command %q is not on the connector's allow-list", clip(req.Command))
	}
	if len(req.Args) > MaxArguments {
		return nil, refuse(ReasonArgumentsNotAllowed, "more than %d arguments", MaxArguments)
	}
	for i, a := range req.Args {
		if err := checkText(a); err != nil {
			return nil, refuse(ReasonArgumentsNotAllowed, "argument %d: %v", i+1, err)
		}
	}
	var why []string
	for _, entry := range entries {
		err := entry.accepts(req.Args)
		if err == nil {
			return append([]string{req.Command}, req.Args...), nil
		}
		why = append(why, err.Error())
	}
	return nil, refuse(ReasonArgumentsNotAllowed, "%s: %s", req.Command, strings.Join(why, "; or "))
}

func (c command) accepts(args []string) error {
	if c.fixed {
		if len(args) != len(c.args) {
			return fmt.Errorf("takes exactly %d argument(s) (%s)", len(c.args), strings.Join(c.args, " "))
		}
		for i, a := range args {
			if c.params[i] == nil {
				if a != c.args[i] {
					return fmt.Errorf("argument %d must be %q", i+1, c.args[i])
				}
				continue
			}
			if err := value(a, c.params[i]); err != nil {
				return fmt.Errorf("argument %d (%s) %v", i+1, c.args[i], err)
			}
		}
		return nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if spec, ok := c.flags[a]; ok {
			if spec.value == nil {
				continue
			}
			if i+1 >= len(args) {
				return fmt.Errorf("flag %s needs a value", a)
			}
			i++
			if err := value(args[i], spec.value); err != nil {
				return fmt.Errorf("the value of %s %v", a, err)
			}
			continue
		}
		// "--flag=value", for long flags that take a value.
		if name, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(name, "--") {
			if spec, known := c.flags[name]; known && spec.value != nil {
				if v == "" || !spec.value.MatchString(v) {
					return fmt.Errorf("the value of %s is not allowed", name)
				}
				continue
			}
		}
		if strings.HasPrefix(a, "-") {
			return fmt.Errorf("flag %q is not allowed", clip(a))
		}
		return fmt.Errorf("positional arguments are not allowed (%q)", clip(a))
	}
	return nil
}

// value checks a parameter or the value of a flag given as its own argument.
func value(v string, re *regexp.Regexp) error {
	switch {
	case v == "":
		return errors.New("is empty")
	case strings.HasPrefix(v, "-"):
		return errors.New("may not start with \"-\": it would pass for an option")
	case !re.MatchString(v):
		return errors.New("is not allowed")
	}
	return nil
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

// Quote writes one argument so that a POSIX shell reads it back unchanged:
// in single quotes, where no character is special, with each single quote of
// the argument itself written as '\” (close, escaped quote, reopen).
func Quote(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// CommandLine is the string sent to the host for an argument vector.
func (p *Policy) CommandLine(argv []string) string {
	var b strings.Builder
	b.WriteString("exec env")
	for _, kv := range p.env {
		name, v, _ := strings.Cut(kv, "=")
		b.WriteString(" " + name + "=" + Quote(v))
	}
	for _, a := range argv {
		b.WriteString(" " + Quote(a))
	}
	return b.String()
}

// Address of a host of the connector.
func (p *Policy) Address(host string) string {
	return net.JoinHostPort(host, strconv.Itoa(p.Port))
}

// keysOf returns the known keys of a host, written in knownHosts either as
// the bare name or as "[name]:port".
func (p *Policy) keysOf(host string) []ssh.PublicKey {
	keys := append([]ssh.PublicKey(nil), p.hostKeys[host]...)
	return append(keys, p.hostKeys["["+host+"]:"+strconv.Itoa(p.Port)]...)
}

// HostKeyCallback accepts only the keys the connector lists for the host.
func (p *Policy) HostKeyCallback(host string) ssh.HostKeyCallback {
	known := p.keysOf(host)
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		for _, k := range known {
			if k.Type() == key.Type() && bytes.Equal(k.Marshal(), key.Marshal()) {
				return nil
			}
		}
		return &HostKeyError{Host: host, Fingerprint: ssh.FingerprintSHA256(key)}
	}
}

// HostKeyAlgorithms are the key types known for the host, so that the server
// is asked for a key that can be checked.
func (p *Policy) HostKeyAlgorithms(host string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range p.keysOf(host) {
		algos := []string{k.Type()}
		if k.Type() == ssh.KeyAlgoRSA {
			algos = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
		}
		for _, a := range algos {
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out
}

// HostKeyError says the host presented a key the connector does not list.
type HostKeyError struct{ Host, Fingerprint string }

func (e *HostKeyError) Error() string {
	return fmt.Sprintf("host %s presented a key that is not in knownHosts (%s)", e.Host, e.Fingerprint)
}
