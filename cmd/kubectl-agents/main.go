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

// Command kubectl-agents is the kubectl plugin of Atalaya: what is
// interactive about agents, from a terminal.
//
//	kubectl agents sessions list|create|cancel
//	kubectl agents approvals list|approve|reject
//	kubectl agents chat SESSION [MESSAGE]
//	kubectl agents permissions AGENT
//
// It acts with the user's own kubeconfig and credentials: sessions, approvals
// and agents are plain Kubernetes objects, and the conversation of a session
// is served by the consoles' backend through the API server, so
// Kubernetes RBAC decides everything it can do.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

const usage = `kubectl agents: sessions, approvals and conversations of Atalaya agents.

Usage:
  kubectl agents sessions list [-A]
  kubectl agents sessions create --agent AGENT [--name NAME] [--input TEXT] [--max-duration 30m] [--wait]
  kubectl agents sessions cancel SESSION
  kubectl agents approvals list [-A] [--all]
  kubectl agents approvals approve APPROVAL [--comment TEXT]
  kubectl agents approvals reject APPROVAL [--comment TEXT]
  kubectl agents chat SESSION [MESSAGE] [--follow=false]
  kubectl agents permissions AGENT

Flags of every command:
  -n, --namespace NS     namespace (default: the one of the kubeconfig context)
  -A, --all-namespaces   list across namespaces
      --kubeconfig FILE  kubeconfig to use (default: $KUBECONFIG, then ~/.kube/config)
      --context NAME     kubeconfig context to use
      --as USER, --as-group GROUP   impersonate, as in kubectl

What each command may do is decided by Kubernetes RBAC for the current user.
`

// options are the flags every command takes.
type options struct {
	kubeconfig, context, namespace string
	allNamespaces                  bool
	// as and asGroups impersonate, as kubectl's --as and --as-group do: the
	// API server allows it only to those who may impersonate.
	as       string
	asGroups groups
}

// groups is a flag that may be given several times.
type groups []string

func (g *groups) String() string     { return fmt.Sprint([]string(*g)) }
func (g *groups) Set(v string) error { *g = append(*g, v); return nil }

func (o *options) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.kubeconfig, "kubeconfig", o.kubeconfig, "kubeconfig file")
	fs.StringVar(&o.context, "context", o.context, "kubeconfig context")
	fs.StringVar(&o.namespace, "namespace", o.namespace, "namespace")
	fs.StringVar(&o.namespace, "n", o.namespace, "namespace")
	fs.BoolVar(&o.allNamespaces, "all-namespaces", o.allNamespaces, "every namespace")
	fs.BoolVar(&o.allNamespaces, "A", o.allNamespaces, "every namespace")
	fs.StringVar(&o.as, "as", o.as, "user to impersonate")
	fs.Var(&o.asGroups, "as-group", "group to impersonate (may be repeated)")
}

// env is what a command works with; tests replace all of it.
type env struct {
	// connect returns the Kubernetes client, the client of the consoles'
	// backend and the namespace to use, for the given flags.
	connect func(o options) (client.Client, conversations, string, error)
	in      io.Reader
	out     io.Writer
	errOut  io.Writer
}

// usageError is a mistake in the command line.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	e := &env{connect: connect, in: os.Stdin, out: os.Stdout, errOut: os.Stderr}
	err := run(ctx, e, os.Args[1:])
	var ue usageError
	switch {
	case err == nil || errors.Is(err, context.Canceled):
	case errors.As(err, &ue):
		fmt.Fprintf(os.Stderr, "error: %v\n\n%s", err, usage)
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// run dispatches a command line (without the program name).
func run(ctx context.Context, e *env, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(e.out, usage)
		return nil
	}
	group, rest := args[0], args[1:]
	verb := func() (string, []string, error) {
		if len(rest) == 0 || len(rest[0]) == 0 || rest[0][0] == '-' {
			return "", nil, usagef("%s needs a subcommand", group)
		}
		return rest[0], rest[1:], nil
	}
	switch group {
	case "sessions", "session":
		v, a, err := verb()
		if err != nil {
			return err
		}
		switch v {
		case "list", "ls":
			return sessionsList(ctx, e, a)
		case "create":
			return sessionsCreate(ctx, e, a)
		case "cancel":
			return sessionsCancel(ctx, e, a)
		}
		return usagef("unknown subcommand %q of sessions", v)
	case "approvals", "approval":
		v, a, err := verb()
		if err != nil {
			return err
		}
		switch v {
		case "list", "ls":
			return approvalsList(ctx, e, a)
		case "approve":
			return approvalsDecide(ctx, e, a, atalayav1.ApprovalApproved)
		case "reject":
			return approvalsDecide(ctx, e, a, atalayav1.ApprovalRejected)
		}
		return usagef("unknown subcommand %q of approvals", v)
	case "chat":
		return chat(ctx, e, rest)
	case "permissions":
		return permissions(ctx, e, rest)
	}
	return usagef("unknown command %q", group)
}

// parse reads the flags of a command wherever they are among its arguments
// (kubectl users write "cancel NAME -n team"), and returns the arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, usageError{err.Error()}
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional, args = append(positional, args[0]), args[1:]
	}
}

// connect builds the clients from the user's kubeconfig, as kubectl does.
func connect(o options) (client.Client, conversations, string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = o.kubeconfig
	overrides := &clientcmd.ConfigOverrides{CurrentContext: o.context}
	overrides.AuthInfo.Impersonate, overrides.AuthInfo.ImpersonateGroups = o.as, o.asGroups
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)
	cfg, err := loader.ClientConfig()
	if err != nil {
		return nil, nil, "", fmt.Errorf("loading the kubeconfig: %w", err)
	}
	cfg.UserAgent = "kubectl-agents"
	namespace := o.namespace
	if namespace == "" {
		if namespace, _, err = loader.Namespace(); err != nil {
			return nil, nil, "", fmt.Errorf("loading the kubeconfig: %w", err)
		}
	}
	scheme := runtime.NewScheme()
	if err := atalayav1.AddToScheme(scheme); err != nil {
		return nil, nil, "", err
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, "", err
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, "", err
	}
	return c, &aggregatedConversations{rest: clientset.Discovery().RESTClient()}, namespace, nil
}
