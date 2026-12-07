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

package sshexec

import (
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

const testHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDUQ+G5+Fkb8Nuv6a+xbyJ6Tj9AbmBcxYqUplrS/chEL"

func testConnector() *atalayav1.SSHConnector {
	return &atalayav1.SSHConnector{
		Hosts: []string{"web-01.staging"},
		User:  "agent",
		Auth: atalayav1.SSHAuth{
			SecretRef: atalayav1.SecretRef{Path: "ssh-client-signer/sign/agent-readonly"},
			Principal: "agent-readonly",
		},
		KnownHosts: []string{"web-01.staging " + testHostKey},
		Env:        map[string]string{"SYSTEMD_PAGER": ""},
		Commands: []atalayav1.SSHCommand{
			{Binary: "systemctl", Args: []string{"status", "{unit}"}, Params: map[string]string{"unit": `[a-z0-9@._-]+\.service`}},
			{Binary: "systemctl", Args: []string{"is-active", "{unit}"}, Params: map[string]string{"unit": `[a-z0-9@._-]+\.service`}},
			{Binary: "journalctl", AllowedFlags: []atalayav1.SSHFlag{
				{Flag: "-u", Value: "[a-z0-9@._-]+"}, {Flag: "-n", Value: "[0-9]{1,4}"},
				{Flag: "--since", Value: "[0-9a-z: -]+"}, {Flag: "--no-pager"},
			}},
			{Binary: "df"},
			{Binary: "echo", Args: []string{"{text}"}, Params: map[string]string{"text": ".*"}},
		},
	}
}

func mustCompile(t *testing.T) *Policy {
	t.Helper()
	p, err := Compile(testConnector())
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return p
}

func TestValidateAllows(t *testing.T) {
	p := mustCompile(t)
	for _, tc := range []struct {
		name string
		req  Request
		want string
	}{
		{"fixed arguments with a parameter", Request{"web-01.staging", "systemctl", []string{"status", "nginx.service"}}, "systemctl status nginx.service"},
		{"second entry of the same binary", Request{"web-01.staging", "systemctl", []string{"is-active", "nginx.service"}}, "systemctl is-active nginx.service"},
		{"flags one by one", Request{"web-01.staging", "journalctl", []string{"-u", "nginx", "-n", "50", "--no-pager"}}, "journalctl -u nginx -n 50 --no-pager"},
		{"a flag repeated", Request{"web-01.staging", "journalctl", []string{"-u", "nginx", "-u", "sshd"}}, "journalctl -u nginx -u sshd"},
		{"long flag with =", Request{"web-01.staging", "journalctl", []string{"--since=2026-01-01 10:00"}}, "journalctl --since=2026-01-01 10:00"},
		{"no flags at all", Request{"web-01.staging", "journalctl", nil}, "journalctl"},
		{"binary without arguments", Request{"web-01.staging", "df", nil}, "df"},
		{"careless parameter: metacharacters are text", Request{"web-01.staging", "echo", []string{"a; rm -rf / && $(id) | `id` > /x"}}, "echo a; rm -rf / && $(id) | `id` > /x"},
	} {
		argv, err := p.Validate(tc.req)
		if err != nil {
			t.Errorf("%s: refused: %v", tc.name, err)
			continue
		}
		if got := strings.Join(argv, " "); got != tc.want {
			t.Errorf("%s: argv %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestValidateRefuses(t *testing.T) {
	p := mustCompile(t)
	host := "web-01.staging"
	for _, tc := range []struct {
		name   string
		req    Request
		reason string
	}{
		// hosts
		{"host not listed", Request{"db-01.prod", "df", nil}, ReasonHostNotAllowed},
		{"host in another case", Request{"WEB-01.staging", "df", nil}, ReasonHostNotAllowed},
		{"host with a port", Request{host + ":2222", "df", nil}, ReasonHostNotAllowed},
		{"an ssh option as the host", Request{"-oProxyCommand=id", "df", nil}, ReasonHostNotAllowed},
		{"user@host", Request{"root@" + host, "df", nil}, ReasonHostNotAllowed},
		{"no host", Request{"", "df", nil}, ReasonBadRequest},
		// binaries
		{"binary not listed", Request{host, "rm", []string{"-rf", "/"}}, ReasonCommandNotAllowed},
		{"a shell", Request{host, "sh", []string{"-c", "id"}}, ReasonCommandNotAllowed},
		{"listed binary by path", Request{host, "/usr/bin/df", nil}, ReasonCommandNotAllowed},
		{"command line as the binary", Request{host, "df -h", nil}, ReasonCommandNotAllowed},
		{"two commands as the binary", Request{host, "df;id", nil}, ReasonCommandNotAllowed},
		{"variable assignment as the binary", Request{host, "PAGER=sh", []string{"df"}}, ReasonCommandNotAllowed},
		// fixed arguments
		{"extra argument", Request{host, "df", []string{"-h"}}, ReasonArgumentsNotAllowed},
		{"missing parameter", Request{host, "systemctl", []string{"status"}}, ReasonArgumentsNotAllowed},
		{"another subcommand", Request{host, "systemctl", []string{"stop", "nginx.service"}}, ReasonArgumentsNotAllowed},
		{"parameter outside its expression", Request{host, "systemctl", []string{"status", "nginx.timer"}}, ReasonArgumentsNotAllowed},
		{"the expression is anchored at the start", Request{host, "systemctl", []string{"status", "x; nginx.service"}}, ReasonArgumentsNotAllowed},
		{"and at the end", Request{host, "systemctl", []string{"status", "nginx.service; id"}}, ReasonArgumentsNotAllowed},
		{"chaining with &&", Request{host, "systemctl", []string{"status", "nginx.service && id"}}, ReasonArgumentsNotAllowed},
		{"a pipe", Request{host, "systemctl", []string{"status", "nginx.service|id"}}, ReasonArgumentsNotAllowed},
		{"command substitution", Request{host, "systemctl", []string{"status", "$(id).service"}}, ReasonArgumentsNotAllowed},
		{"backticks", Request{host, "systemctl", []string{"status", "`id`.service"}}, ReasonArgumentsNotAllowed},
		{"a newline, which $ must not skip", Request{host, "systemctl", []string{"status", "nginx.service\n"}}, ReasonArgumentsNotAllowed},
		{"a newline in a careless parameter", Request{host, "echo", []string{"a\nid"}}, ReasonArgumentsNotAllowed},
		{"a carriage return", Request{host, "echo", []string{"a\rid"}}, ReasonArgumentsNotAllowed},
		{"a NUL", Request{host, "echo", []string{"a\x00id"}}, ReasonArgumentsNotAllowed},
		{"an escape character", Request{host, "echo", []string{"\x1b[2J"}}, ReasonArgumentsNotAllowed},
		{"a Unicode line separator", Request{host, "echo", []string{"a id"}}, ReasonArgumentsNotAllowed},
		{"invalid UTF-8", Request{host, "echo", []string{"a\xffb"}}, ReasonArgumentsNotAllowed},
		{"a parameter that is an option", Request{host, "echo", []string{"-e"}}, ReasonArgumentsNotAllowed},
		{"a parameter that is a long option", Request{host, "systemctl", []string{"status", "--force.service"}}, ReasonArgumentsNotAllowed},
		{"an empty parameter", Request{host, "echo", []string{""}}, ReasonArgumentsNotAllowed},
		{"too long", Request{host, "echo", []string{strings.Repeat("a", MaxArgumentLength+1)}}, ReasonArgumentsNotAllowed},
		// flags
		{"destructive flag", Request{host, "journalctl", []string{"--vacuum-time=1s"}}, ReasonArgumentsNotAllowed},
		{"destructive flag after allowed ones", Request{host, "journalctl", []string{"-u", "nginx", "--rotate"}}, ReasonArgumentsNotAllowed},
		{"flag glued to its value", Request{host, "journalctl", []string{"-unginx"}}, ReasonArgumentsNotAllowed},
		{"flags combined", Request{host, "journalctl", []string{"-un"}}, ReasonArgumentsNotAllowed},
		{"flag without its value", Request{host, "journalctl", []string{"-u"}}, ReasonArgumentsNotAllowed},
		{"flag value outside its expression", Request{host, "journalctl", []string{"-n", "99999"}}, ReasonArgumentsNotAllowed},
		{"flag value that is an option", Request{host, "journalctl", []string{"-u", "--vacuum-time=1s"}}, ReasonArgumentsNotAllowed},
		{"= on a flag that takes no value", Request{host, "journalctl", []string{"--no-pager=1"}}, ReasonArgumentsNotAllowed},
		{"= with a value outside the expression", Request{host, "journalctl", []string{"--since=$(id)"}}, ReasonArgumentsNotAllowed},
		{"= with an empty value", Request{host, "journalctl", []string{"--since="}}, ReasonArgumentsNotAllowed},
		{"positional argument", Request{host, "journalctl", []string{"nginx"}}, ReasonArgumentsNotAllowed},
		{"end of options marker", Request{host, "journalctl", []string{"--", "-u"}}, ReasonArgumentsNotAllowed},
		{"too many arguments", Request{host, "journalctl", make([]string, MaxArguments+1)}, ReasonArgumentsNotAllowed},
	} {
		_, err := p.Validate(tc.req)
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

func TestCommandLineCannotBeReinterpreted(t *testing.T) {
	p := mustCompile(t)
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"df"}, `'df'`},
		{[]string{"echo", "a; rm -rf /"}, `'echo' 'a; rm -rf /'`},
		{[]string{"echo", "$(id) `id` $HOME"}, "'echo' '$(id) `id` $HOME'"},
		{[]string{"echo", "it's"}, `'echo' 'it'\''s'`},
		{[]string{"echo", "'; touch /tmp/x; '"}, `'echo' ''\''; touch /tmp/x; '\'''`},
		{[]string{"echo", `back\slash "double"`}, `'echo' 'back\slash "double"'`},
	} {
		line := p.CommandLine(tc.argv)
		// The shell is replaced at once by env, which looks the binary up in PATH.
		if !strings.HasPrefix(line, "exec env ") {
			t.Errorf("command line %q does not start with \"exec env\"", line)
		}
		if !strings.HasSuffix(line, " "+tc.want) {
			t.Errorf("argv %q: command line %q, want it to end with %q", tc.argv, line, tc.want)
		}
		// Read the line the way a POSIX shell does: outside single quotes
		// there may only be the fixed words and variable names (a backslash
		// there escapes the next character, which must be a quote), and what
		// comes out must be the argument vector, untouched.
		var words []string
		var word strings.Builder
		inWord, quoted := false, false
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case quoted:
				if c == '\'' {
					quoted = false
				} else {
					word.WriteByte(c)
				}
			case c == '\'':
				quoted, inWord = true, true
			case c == '\\':
				i++
				if i >= len(line) || line[i] != '\'' {
					t.Fatalf("argv %q: a backslash escapes something other than a quote in %q", tc.argv, line)
				}
				word.WriteByte('\'')
				inWord = true
			case c == ' ':
				if inWord {
					words = append(words, word.String())
					word.Reset()
					inWord = false
				}
			default:
				if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_=", rune(c)) {
					t.Errorf("argv %q: %q appears outside the quotes in %q", tc.argv, c, line)
				}
				word.WriteByte(c)
				inWord = true
			}
		}
		if quoted {
			t.Errorf("argv %q: unbalanced quotes in %q", tc.argv, line)
		}
		if inWord {
			words = append(words, word.String())
		}
		if len(words) < len(tc.argv) || strings.Join(words[len(words)-len(tc.argv):], "\x00") != strings.Join(tc.argv, "\x00") {
			t.Errorf("argv %q: a shell would read %q back from %q", tc.argv, words, line)
		}
	}
}

func TestCommandLineEnvironment(t *testing.T) {
	line := mustCompile(t).CommandLine([]string{"df"})
	// The defaults switch pagers off; the connector's own value wins.
	for _, want := range []string{"PAGER='cat'", "SYSTEMD_PAGER=''", "GIT_PAGER='cat'", "TERM='dumb'", "LESSSECURE='1'"} {
		if !strings.Contains(line, " "+want+" ") {
			t.Errorf("command line %q lacks %s", line, want)
		}
	}
}

func TestCompileRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*atalayav1.SSHConnector)
		want   string
	}{
		{"host without a key", func(c *atalayav1.SSHConnector) { c.Hosts = append(c.Hosts, "web-02.staging") }, "web-02.staging has no key"},
		{"known_hosts line that is not one", func(c *atalayav1.SSHConnector) { c.KnownHosts = []string{"web-01.staging not-a-key"} }, "knownHosts[0]"},
		{"hashed known_hosts", func(c *atalayav1.SSHConnector) { c.KnownHosts = []string{"|1|abc=|def= " + testHostKey} }, "hashed"},
		{"parameter without a rule", func(c *atalayav1.SSHConnector) { c.Commands[0].Params = nil }, "{unit} has no entry"},
		{"rule without a parameter", func(c *atalayav1.SSHConnector) { c.Commands[0].Params["other"] = ".*" }, "params.other is not used"},
		{"expression that does not compile", func(c *atalayav1.SSHConnector) { c.Commands[0].Params["unit"] = "[a-z" }, "params.unit"},
		{"flag expression that does not compile", func(c *atalayav1.SSHConnector) { c.Commands[2].AllowedFlags[0].Value = "(" }, "flag -u"},
		{"args and flags together", func(c *atalayav1.SSHConnector) { c.Commands[2].Args = []string{"x"} }, "mutually exclusive"},
		{"flag that is not a flag", func(c *atalayav1.SSHConnector) { c.Commands[2].AllowedFlags[0].Flag = "--" }, "invalid flag"},
		{"binary with a space", func(c *atalayav1.SSHConnector) { c.Commands[3].Binary = "df -h" }, "invalid binary"},
		{"binary that is an assignment", func(c *atalayav1.SSHConnector) { c.Commands[3].Binary = "A=b" }, "invalid binary"},
		{"environment name", func(c *atalayav1.SSHConnector) { c.Env = map[string]string{"A B": "x"} }, "invalid variable name"},
		{"environment value with a newline", func(c *atalayav1.SSHConnector) { c.Env = map[string]string{"A": "x\ny"} }, "env.A"},
		{"credential outside OpenBao", func(c *atalayav1.SSHConnector) { c.Auth.SecretRef.Store = atalayav1.SecretStoreKubernetes }, "lives in OpenBao"},
		{"path that is not a signing endpoint", func(c *atalayav1.SSHConnector) { c.Auth.SecretRef.Path = "ssh/roles/x" }, "<mount>/sign/<role>"},
		{"certificate that lasts too long", func(c *atalayav1.SSHConnector) { c.Auth.TTL = &metav1.Duration{Duration: 24 * time.Hour} }, "between 10s and 1h"},
		{"no commands", func(c *atalayav1.SSHConnector) { c.Commands = nil }, "no commands"},
	} {
		c := testConnector()
		tc.change(c)
		if _, err := Compile(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error with %q", tc.name, err, tc.want)
		}
	}
}

func TestCompileDefaults(t *testing.T) {
	p := mustCompile(t)
	if p.Port != 22 || p.TTL != DefaultTTL || p.Address("web-01.staging") != "web-01.staging:22" {
		t.Errorf("defaults: port %d, ttl %s, address %s", p.Port, p.TTL, p.Address("web-01.staging"))
	}
	if algos := p.HostKeyAlgorithms("web-01.staging"); len(algos) != 1 || algos[0] != "ssh-ed25519" {
		t.Errorf("host key algorithms: %v", algos)
	}
}
