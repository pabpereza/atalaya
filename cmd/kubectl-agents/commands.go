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

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/duration"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// command parses the flags of a command and connects.
func command(e *env, name string, args []string, more func(fs *flag.FlagSet)) (client.Client, conversations, string, options, []string, error) {
	var o options
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	o.bind(fs)
	if more != nil {
		more(fs)
	}
	positional, err := parse(fs, args)
	if err != nil {
		return nil, nil, "", o, nil, err
	}
	c, bff, namespace, err := e.connect(o)
	return c, bff, namespace, o, positional, err
}

func one(positional []string, what string) (string, error) {
	if len(positional) != 1 {
		return "", usagef("expected exactly one %s, got %d argument(s)", what, len(positional))
	}
	return positional[0], nil
}

func table(out io.Writer, header string, rows func(row func(cells ...string))) error {
	w := tabwriter.NewWriter(out, 0, 8, 3, ' ', 0)
	fmt.Fprintln(w, header)
	rows(func(cells ...string) { fmt.Fprintln(w, strings.Join(cells, "\t")) })
	return w.Flush()
}

func age(t metav1.Time) string {
	if t.IsZero() {
		return ""
	}
	return duration.HumanDuration(time.Since(t.Time))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// scope is the namespace to list in: empty for all of them.
func scope(o options, namespace string) string {
	if o.allNamespaces {
		return ""
	}
	return namespace
}

func sessionsList(ctx context.Context, e *env, args []string) error {
	c, _, namespace, o, positional, err := command(e, "sessions list", args, nil)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usagef("sessions list takes no arguments")
	}
	var list atalayav1.AgentSessionList
	if err := c.List(ctx, &list, client.InNamespace(scope(o, namespace))); err != nil {
		return err
	}
	if len(list.Items) == 0 {
		fmt.Fprintln(e.errOut, "No sessions found.")
		return nil
	}
	sort.Slice(list.Items, func(i, j int) bool {
		a, b := &list.Items[i], &list.Items[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})
	return table(e.out, "NAMESPACE\tNAME\tAGENT\tPHASE\tSANDBOX\tAPPROVALS\tAGE", func(row func(...string)) {
		for _, s := range list.Items {
			phase := string(s.Status.Phase)
			if s.Spec.CancelRequested && s.Status.Phase != atalayav1.SessionCancelled {
				phase += " (cancelling)"
			}
			row(s.Namespace, s.Name, s.Spec.Agent, orDash(phase), orDash(s.Status.Sandbox),
				fmt.Sprint(len(s.Status.PendingApprovals)), age(s.CreationTimestamp))
		}
	})
}

func sessionsCreate(ctx context.Context, e *env, args []string) error {
	var agent, name, input string
	var maxDuration, timeout time.Duration
	var wait bool
	c, _, namespace, _, positional, err := command(e, "sessions create", args, func(fs *flag.FlagSet) {
		fs.StringVar(&agent, "agent", "", "agent that runs the session")
		fs.StringVar(&name, "name", "", "name of the session (default: generated from the agent's)")
		fs.StringVar(&input, "input", "", "first message for the agent")
		fs.DurationVar(&maxDuration, "max-duration", 0, "end the session after this long (default: the platform's)")
		fs.BoolVar(&wait, "wait", false, "wait until the session has its sandbox")
		fs.DurationVar(&timeout, "timeout", 2*time.Minute, "how long --wait waits")
	})
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usagef("sessions create takes no arguments (the name is --name)")
	}
	if agent == "" {
		return usagef("sessions create needs --agent")
	}
	s := &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       atalayav1.AgentSessionSpec{Agent: agent, Input: input},
	}
	if name == "" {
		s.GenerateName = agent + "-"
	}
	if maxDuration > 0 {
		s.Spec.Limits.MaxDuration = &metav1.Duration{Duration: maxDuration}
	}
	if err := c.Create(ctx, s); err != nil {
		return err
	}
	fmt.Fprintf(e.out, "agentsession.agents.tfg.dev/%s created\n", s.Name)
	if !wait {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for {
		if err := c.Get(ctx, client.ObjectKeyFromObject(s), s); err != nil {
			return err
		}
		if s.Status.Phase != "" && s.Status.Phase != atalayav1.SessionPending {
			fmt.Fprintf(e.out, "agentsession.agents.tfg.dev/%s is %s (sandbox %s)\n", s.Name, s.Status.Phase, orDash(s.Status.Sandbox))
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("session %s is still %s after %s: %s", s.Name, orDash(string(s.Status.Phase)), timeout, readyMessage(s))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func readyMessage(s *atalayav1.AgentSession) string {
	for _, c := range s.Status.Conditions {
		if c.Type == atalayav1.ConditionReady {
			return c.Reason + ": " + c.Message
		}
	}
	return "the operator has not reported on it yet"
}

// sessionsCancel uses the declarative way (spec.cancelRequested): the
// operator ends the session and frees its sandbox, with or without the
// consoles' backend, and whoever may update the session may cancel it.
func sessionsCancel(ctx context.Context, e *env, args []string) error {
	c, _, namespace, _, positional, err := command(e, "sessions cancel", args, nil)
	if err != nil {
		return err
	}
	name, err := one(positional, "session")
	if err != nil {
		return err
	}
	var s atalayav1.AgentSession
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &s); err != nil {
		return err
	}
	switch s.Status.Phase {
	case atalayav1.SessionCompleted, atalayav1.SessionFailed, atalayav1.SessionCancelled:
		return fmt.Errorf("session %s already ended (%s)", name, s.Status.Phase)
	}
	if s.Spec.CancelRequested {
		fmt.Fprintf(e.out, "agentsession.agents.tfg.dev/%s: cancellation already requested\n", name)
		return nil
	}
	patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"cancelRequested":true}}`))
	if err := c.Patch(ctx, &s, patch); err != nil {
		return err
	}
	fmt.Fprintf(e.out, "agentsession.agents.tfg.dev/%s cancellation requested\n", name)
	return nil
}

func approvalPhase(a *atalayav1.ToolApproval) string {
	if a.Status.Phase != "" {
		return string(a.Status.Phase)
	}
	if a.Spec.Decision != "" {
		return string(a.Spec.Decision) // decided; the operator has not caught up yet
	}
	return string(atalayav1.ApprovalPhasePending)
}

func approvalsList(ctx context.Context, e *env, args []string) error {
	var all bool
	var session string
	c, _, namespace, o, positional, err := command(e, "approvals list", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&all, "all", false, "also those already decided or expired")
		fs.StringVar(&session, "session", "", "only those of this session")
	})
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usagef("approvals list takes no arguments")
	}
	var list atalayav1.ToolApprovalList
	if err := c.List(ctx, &list, client.InNamespace(scope(o, namespace))); err != nil {
		return err
	}
	var shown []atalayav1.ToolApproval
	for _, a := range list.Items {
		if session != "" && a.Spec.Session != session {
			continue
		}
		if !all && approvalPhase(&a) != string(atalayav1.ApprovalPhasePending) {
			continue
		}
		shown = append(shown, a)
	}
	if len(shown) == 0 {
		if all {
			fmt.Fprintln(e.errOut, "No approvals found.")
		} else {
			fmt.Fprintln(e.errOut, "No pending approvals (--all shows the decided ones).")
		}
		return nil
	}
	sort.Slice(shown, func(i, j int) bool {
		if !shown[i].CreationTimestamp.Equal(&shown[j].CreationTimestamp) {
			return shown[i].CreationTimestamp.Before(&shown[j].CreationTimestamp)
		}
		return shown[i].Name < shown[j].Name
	})
	return table(e.out, "NAMESPACE\tNAME\tSESSION\tCONNECTOR\tTOOL\tARGUMENTS\tRULE\tPHASE\tEXPIRES", func(row func(...string)) {
		for _, a := range shown {
			expires := "expired"
			if left := time.Until(a.Spec.ExpiresAt.Time); left > 0 {
				expires = duration.HumanDuration(left)
			}
			row(a.Namespace, a.Name, a.Spec.Session, a.Spec.Connector, a.Spec.Tool, shorten(a.Spec.Arguments, 60),
				a.Spec.Rule.Grant+"/"+a.Spec.Rule.Name, approvalPhase(&a), expires)
		}
	})
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// approvalsDecide sets spec.decision. The API server refuses a
// second decision, so the first one stands.
func approvalsDecide(ctx context.Context, e *env, args []string, decision atalayav1.ApprovalDecision) error {
	var comment string
	verb := strings.ToLower(string(decision))
	c, _, namespace, _, positional, err := command(e, "approvals "+verb, args, func(fs *flag.FlagSet) {
		fs.StringVar(&comment, "comment", "", "why (kept with the decision)")
	})
	if err != nil {
		return err
	}
	name, err := one(positional, "approval")
	if err != nil {
		return err
	}
	var a atalayav1.ToolApproval
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &a); err != nil {
		return err
	}
	if phase := approvalPhase(&a); phase != string(atalayav1.ApprovalPhasePending) {
		return fmt.Errorf("approval %s is already %s", name, strings.ToLower(phase))
	}
	if !a.Spec.ExpiresAt.IsZero() && !time.Now().Before(a.Spec.ExpiresAt.Time) {
		return fmt.Errorf("approval %s expired at %s: the call was rejected", name, a.Spec.ExpiresAt.Format(time.RFC3339))
	}
	base := a.DeepCopy()
	a.Spec.Decision, a.Spec.Comment = decision, comment
	// The resource version goes with the patch: if somebody else decided in
	// between, this fails instead of looking as if it had decided.
	if err := c.Patch(ctx, &a, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return err
	}
	fmt.Fprintf(e.out, "toolapproval.agents.tfg.dev/%s %s: %s %s/%s %s\n", name, verb, a.Spec.Session, a.Spec.Connector, a.Spec.Tool, shorten(a.Spec.Arguments, 80))
	return nil
}

func permissions(ctx context.Context, e *env, args []string) error {
	c, _, namespace, _, positional, err := command(e, "permissions", args, nil)
	if err != nil {
		return err
	}
	name, err := one(positional, "agent")
	if err != nil {
		return err
	}
	var agent atalayav1.Agent
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &agent); err != nil {
		return err
	}
	if agent.Status.ObservedGeneration == 0 {
		fmt.Fprintf(e.errOut, "The operator has not reconciled agent %s yet: its permissions are not known.\n", name)
		return nil
	}
	if len(agent.Status.EffectivePermissions) == 0 {
		fmt.Fprintf(e.errOut, "Agent %s has no permissions: no ConnectorGrant selects it.\n", name)
		return nil
	}
	return table(e.out, "CONNECTOR\tTOOLS\tAPPROVAL REQUIRED\tGRANTS", func(row func(...string)) {
		for _, p := range agent.Status.EffectivePermissions {
			row(p.Connector, orDash(strings.Join(p.Tools, ", ")), orDash(strings.Join(p.ApprovalRequired, ", ")), orDash(strings.Join(p.Grants, ", ")))
		}
	})
}

func ended(phase string) bool {
	switch atalayav1.SessionPhase(phase) {
	case atalayav1.SessionCompleted, atalayav1.SessionFailed, atalayav1.SessionCancelled:
		return true
	}
	return false
}

// printEvent writes one entry of a conversation as one line (or more, for
// messages of several lines).
func printEvent(out io.Writer, ev event) {
	at := ev.Time
	if t, err := time.Parse(time.RFC3339Nano, ev.Time); err == nil {
		at = t.Local().Format("15:04:05")
	}
	switch ev.Type {
	case "message":
		fmt.Fprintf(out, "[%s] %s> %s\n", at, orDash(ev.Role), ev.Text)
	case "tool":
		line := fmt.Sprintf("[%s] tool %s/%s %s", at, ev.Connector, ev.Tool, ev.Status)
		if ev.Arguments != "" && (ev.Status == "started" || ev.Status == "awaiting-approval") {
			line += " " + shorten(ev.Arguments, 120)
		}
		if ev.DurationMs != nil {
			line += fmt.Sprintf(" (%d ms)", *ev.DurationMs)
		}
		if ev.PolicyID != "" {
			line += " [" + ev.PolicyID + "]"
		}
		if ev.Message != "" {
			line += ": " + ev.Message
		}
		fmt.Fprintln(out, line)
		if ev.Status == "awaiting-approval" && ev.Approval != "" {
			fmt.Fprintf(out, "           decide with: kubectl agents approvals approve|reject %s\n", ev.Approval)
		}
	case "status":
		line := fmt.Sprintf("[%s] -- session is %s", at, ev.Phase)
		if ev.Message != "" {
			line += ": " + ev.Message
		}
		fmt.Fprintln(out, line)
	}
}

// chat shows the conversation of a session, optionally sends a message, and
// follows what happens until the session ends or the user interrupts. While
// following, each line typed is sent as a new message.
func chat(ctx context.Context, e *env, args []string) error {
	var message string
	follow, history := true, true
	c, bff, namespace, _, positional, err := command(e, "chat", args, func(fs *flag.FlagSet) {
		fs.StringVar(&message, "m", "", "message to send (instead of the words after the session)")
		fs.BoolVar(&follow, "follow", true, "keep showing what happens until the session ends")
		fs.BoolVar(&history, "history", true, "show the conversation so far first")
	})
	if err != nil {
		return err
	}
	if len(positional) == 0 {
		return usagef("chat needs a session")
	}
	name := positional[0]
	if message == "" {
		message = strings.Join(positional[1:], " ")
	} else if len(positional) > 1 {
		return usagef("give the message either after the session or with -m, not both")
	}

	// The session itself is read from Kubernetes: a clear answer if it does
	// not exist or the user may not see it, before asking the backend.
	var s atalayav1.AgentSession
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &s); err != nil {
		return err
	}

	past, err := bff.Events(ctx, namespace, name)
	if err != nil {
		return err
	}
	last := ""
	for _, ev := range past {
		if history {
			printEvent(e.out, ev)
		}
		last = ev.ID
	}
	if ended(string(s.Status.Phase)) {
		if message != "" {
			return fmt.Errorf("session %s already ended (%s): it takes no more messages", name, s.Status.Phase)
		}
		return nil
	}
	if !follow {
		if message == "" {
			return nil
		}
		return bff.Send(ctx, namespace, name, message)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- bff.Follow(ctx, namespace, name, last, func(ev event) {
			printEvent(e.out, ev)
			if ev.Type == "status" && ended(ev.Phase) {
				cancel()
			}
		})
	}()
	if message != "" {
		if err := bff.Send(ctx, namespace, name, message); err != nil {
			return err
		}
	}
	// Lines typed while following are further messages. A refusal (the agent
	// is busy, say) is shown and the conversation goes on.
	if e.in != nil {
		go func() {
			lines := bufio.NewScanner(e.in)
			for lines.Scan() {
				text := strings.TrimSpace(lines.Text())
				if text == "" {
					continue
				}
				if err := bff.Send(ctx, namespace, name, text); err != nil && ctx.Err() == nil {
					fmt.Fprintf(e.errOut, "not sent: %v\n", err)
				}
			}
		}()
	}
	err = <-done
	if errors.Is(err, context.Canceled) || apierrors.IsTimeout(err) {
		return nil
	}
	return err
}
