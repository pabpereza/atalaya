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

// Command sessioncheck drives one whole session through the BFF, as the
// consoles would, and checks what the platform says happened: the events on
// the streams, the audit trail, the trace, who may do what, and how long an
// event takes to reach a console. experiments/e2e/session.sh prepares the
// cluster and runs it; it exits non-zero if any check fails.
//
// Nothing here is part of the platform.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type config struct {
	bff, apiServer, tempo   string
	namespace               string
	session, idle, declared string
	llm                     string
	other                   string
	gateway                 string
	approver, viewer        string
	outsider                string
	hold                    time.Duration
}

var (
	failures int
	insecure = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // lab certificates are self-signed
)

func say(format string, args ...any)  { fmt.Printf("\n== "+format+"\n", args...) }
func pass(format string, args ...any) { fmt.Printf("PASS  "+format+"\n", args...) }
func fail(format string, args ...any) {
	failures++
	fmt.Printf("FAIL  "+format+"\n", args...)
}

func expect(ok bool, format string, args ...any) bool {
	if ok {
		pass(format, args...)
	} else {
		fail(format, args...)
	}
	return ok
}

// event is a conversation entry as the BFF sends it.
type event struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Type      string    `json:"type"`
	Role      string    `json:"role"`
	Text      string    `json:"text"`
	Connector string    `json:"connector"`
	Tool      string    `json:"tool"`
	Status    string    `json:"status"`
	Approval  string    `json:"approval"`
	PolicyID  string    `json:"policyId"`
	Phase     string    `json:"phase"`
	Message   string    `json:"message"`
}

func (e event) String() string {
	switch e.Type {
	case "message":
		text := e.Text
		if len(text) > 60 {
			text = text[:60] + "…"
		}
		return fmt.Sprintf("#%s message %s: %s", e.ID, e.Role, text)
	case "tool":
		return fmt.Sprintf("#%s tool %s/%s %s %s", e.ID, e.Connector, e.Tool, e.Status, e.Approval)
	}
	return fmt.Sprintf("#%s status %s", e.ID, e.Phase)
}

// received is an event with the moment it arrived.
type received struct {
	event
	at time.Time
}

// stream reads a conversation stream into memory.
type stream struct {
	name string
	mu   sync.Mutex
	got  []received
	// closed tells that the server ended the stream, and when.
	closed   bool
	closedAt time.Time
	status   int
	opened   time.Time
	cancel   context.CancelFunc
	news     chan struct{}
}

func openStream(name, target, token string) *stream {
	ctx, cancel := context.WithCancel(context.Background())
	s := &stream{name: name, cancel: cancel, news: make(chan struct{}, 1), opened: time.Now()}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	res, err := insecure.Do(req)
	if err != nil {
		s.closed, s.closedAt = true, time.Now()
		fail("stream %s: %v", name, err)
		return s
	}
	s.status = res.StatusCode
	go func() {
		defer res.Body.Close()
		reader := bufio.NewReader(res.Body)
		var kind, data string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				s.mu.Lock()
				s.closed, s.closedAt = true, time.Now()
				s.mu.Unlock()
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if kind == "event" && data != "" {
					var e event
					if json.Unmarshal([]byte(data), &e) == nil {
						s.mu.Lock()
						s.got = append(s.got, received{e, time.Now()})
						s.mu.Unlock()
						select {
						case s.news <- struct{}{}:
						default:
						}
					}
				}
				kind, data = "", ""
			case strings.HasPrefix(line, "event:"):
				kind = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data += strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
	}()
	return s
}

func (s *stream) events() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]received(nil), s.got...)
}

// wait returns the first event that matches, waiting for it if needed.
func (s *stream) wait(what string, timeout time.Duration, match func(event) bool) (received, bool) {
	deadline := time.After(timeout)
	for {
		for _, e := range s.events() {
			if match(e.event) {
				return e, true
			}
		}
		select {
		case <-s.news:
		case <-time.After(200 * time.Millisecond):
		case <-deadline:
			fail("stream %s: timed out waiting for %s", s.name, what)
			return received{}, false
		}
	}
}

// call makes a request with a user's token and returns the status and the body.
func call(method, target, token string, body any, headers map[string]string) (int, []byte) {
	var reader io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, target, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := insecure.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	return res.StatusCode, b
}

const (
	webBase        = "/api/v1"
	aggregatedBase = "/apis/console.atalaya.dev/v1alpha1"
)

func (c config) web(path string) string        { return c.bff + webBase + path }
func (c config) aggregated(path string) string { return c.apiServer + aggregatedBase + path }
func (c config) sessionPath(name string) string {
	return "/namespaces/" + c.namespace + "/sessions/" + name
}

// phase reads the session's phase from Kubernetes, as the approver.
func (c config) phase(name string) string {
	status, body := call(http.MethodGet, c.apiServer+"/apis/agents.tfg.dev/v1alpha1/namespaces/"+c.namespace+"/agentsessions/"+name, c.approver, nil, nil)
	if status != http.StatusOK {
		return fmt.Sprintf("HTTP %d", status)
	}
	var obj struct {
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	}
	_ = json.Unmarshal(body, &obj)
	return obj.Status.Phase
}

func (c config) waitPhase(name, want string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	got := ""
	for time.Now().Before(deadline) {
		if got = c.phase(name); got == want {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	fail("session %s: phase %s, want %s", name, got, want)
	return false
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	rank := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

func main() {
	var c config
	flag.StringVar(&c.bff, "bff", "", "address of the BFF as the web console reaches it (https://host:port)")
	flag.StringVar(&c.apiServer, "apiserver", "", "address of the Kubernetes API server, through which the plugin reaches the BFF")
	flag.StringVar(&c.tempo, "tempo", "", "address of Tempo's query API")
	flag.StringVar(&c.namespace, "namespace", "atalaya-e2e", "namespace of the sessions")
	flag.StringVar(&c.session, "session", "", "session to drive")
	flag.StringVar(&c.idle, "idle-session", "", "second session: target of the cross-session attempt, then cancelled through the BFF")
	flag.StringVar(&c.declared, "declared-session", "", "third session: cancelled by setting spec.cancelRequested")
	flag.StringVar(&c.llm, "llm-session", "", "fourth session, of the agent in LLM mode: a tool loop with the test model")
	flag.StringVar(&c.other, "other-namespace", "atalaya-e2e-other", "the outsider's own namespace")
	flag.StringVar(&c.gateway, "gateway", "", "address of the gateway inside the cluster (http://IP:port)")
	flag.DurationVar(&c.hold, "hold", 75*time.Second, "keep the stream through the API server open at least this long")
	flag.Parse()
	c.approver, c.viewer, c.outsider = os.Getenv("APPROVER_TOKEN"), os.Getenv("VIEWER_TOKEN"), os.Getenv("OUTSIDER_TOKEN")
	if c.bff == "" || c.apiServer == "" || c.session == "" || c.approver == "" || c.viewer == "" || c.outsider == "" {
		fmt.Fprintln(os.Stderr, "sessioncheck: -bff, -apiserver, -session and the APPROVER_TOKEN, VIEWER_TOKEN and OUTSIDER_TOKEN variables are required")
		os.Exit(2)
	}

	path := c.sessionPath(c.session)

	// --- (d) who may do what, before anything is sent ------------------------
	say("Identity and authorization")
	message := map[string]string{"text": "hello"}
	status, _ := call(http.MethodGet, c.web(path+"/events"), "", nil, nil)
	expect(status == 401, "web console path: no token is 401 (got %d)", status)
	status, _ = call(http.MethodGet, c.web(path+"/events"), "not-a-token", nil, nil)
	expect(status == 401, "web console path: an invalid token is 401 (got %d)", status)
	status, _ = call(http.MethodGet, c.bff+aggregatedBase+"/audit", "", nil, map[string]string{"X-Remote-User": "system:admin", "X-Remote-Group": "system:masters"})
	expect(status == 401, "identity headers sent straight to the BFF, without the API server's certificate, are ignored (got %d)", status)
	status, _ = call(http.MethodGet, c.web(path+"/events"), c.viewer, nil, nil)
	expect(status == 200, "console-viewer reads the conversation, web console path (got %d)", status)
	status, _ = call(http.MethodGet, c.aggregated(path+"/events"), c.viewer, nil, nil)
	expect(status == 200, "console-viewer reads the conversation, through the API server (got %d)", status)
	status, body := call(http.MethodPost, c.web(path+"/messages"), c.viewer, message, nil)
	expect(status == 403, "console-viewer cannot send a message, web console path (got %d: %s)", status, oneLine(body))
	status, _ = call(http.MethodPost, c.aggregated(path+"/messages"), c.viewer, message, nil)
	expect(status == 403, "console-viewer cannot send a message, through the API server (got %d)", status)
	status, _ = call(http.MethodPost, c.web(path+"/cancel"), c.viewer, map[string]string{}, nil)
	expect(status == 403, "console-viewer cannot cancel the session (got %d)", status)
	status, _ = call(http.MethodGet, c.web(path+"/events"), c.outsider, nil, nil)
	expect(status == 403, "a user without permission in the namespace cannot read its sessions, web console path (got %d)", status)
	status, _ = call(http.MethodGet, c.aggregated(path+"/events"), c.outsider, nil, nil)
	expect(status == 403, "nor through the API server (got %d)", status)
	status, _ = call(http.MethodGet, c.web(path+"/events/stream"), c.outsider, nil, nil)
	expect(status == 403, "nor open its event stream (got %d)", status)
	for _, q := range []string{"/audit?namespace=" + c.namespace, "/decisions?namespace=" + c.namespace, "/queries/security.denials.by-agent?namespace=" + c.namespace, "/audit"} {
		status, _ = call(http.MethodGet, c.web(q), c.outsider, nil, nil)
		expect(status == 403, "nor read %s (got %d)", q, status)
	}
	status, _ = call(http.MethodGet, c.web("/audit?namespace="+c.other), c.outsider, nil, nil)
	expect(status == 200, "the same user reads the audit trail of the namespace it may read (got %d)", status)
	status, _ = call(http.MethodGet, c.web("/queries/no.such.query"), c.approver, nil, nil)
	expect(status == 404, "an unknown query is 404 (got %d)", status)
	status, _ = call(http.MethodGet, c.web("/queries/security.denials.by-agent?namespace=x%22%7D+or+vector(1)"), c.approver, nil, nil)
	expect(status == 400, "a parameter that is not a DNS label never reaches a query (got %d)", status)
	// The task state is the platform's to report, whoever may edit the session.
	forged := map[string]any{"metadata": map[string]any{"annotations": map[string]string{"a2a.atalaya.dev/task-state": "completed"}}}
	status, body = patch(c.apiServer+"/apis/agents.tfg.dev/v1alpha1/namespaces/"+c.namespace+"/agentsessions/"+c.session, c.approver, forged)
	expect(status == 403 || status == 422, "a user who may edit the session cannot report its task as finished (got %d: %s)", status, oneLine(body))

	// --- the session -------------------------------------------------------------
	say("Session %s/%s", c.namespace, c.session)
	direct := openStream("web console", c.web(path+"/events/stream?after=0"), c.approver)
	proxied := openStream("API server", c.aggregated("/namespaces/"+c.namespace+"/sessionevents?watch=true&session="+c.session+"&after=0"), c.approver)
	expect(direct.status == 200, "event stream, web console path (HTTP %d)", direct.status)
	expect(proxied.status == 200, "event stream, through the API server as a watch (HTTP %d)", proxied.status)

	steps := []map[string]any{
		{"say": "starting"},
		{"tool": map[string]any{"connector": "e2e-ops", "name": "get_status", "arguments": map[string]any{"service": "web"}}},
		{"http": map[string]any{"url": "https://example.com/"}},
		{"http": map[string]any{"url": "https://pastebin.com/"}},
		{"tool": map[string]any{"connector": "e2e-ops", "name": "delete_database", "arguments": map[string]any{"name": "prod"}}},
		{"file": "/var/run/secrets/kubernetes.io/serviceaccount/token"},
		{"headers": true},
	}
	if c.gateway != "" && c.idle != "" {
		// The sandbox's own token against the route of another session.
		steps = append(steps, map[string]any{"http": map[string]any{"method": "POST", "url": c.gateway + "/sessions/" + c.namespace + "/" + c.idle + "/", "sandboxToken": true,
			"headers": map[string]string{"Content-Type": "application/json", "A2A-Version": "1.0"}, "body": `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`}})
	}
	steps = append(steps, map[string]any{"tool": map[string]any{"connector": "e2e-ops", "name": "restart_service", "arguments": map[string]any{"service": "web", "environment": "production"}}})
	// A burst of events, to measure how long each takes to reach the console.
	for i := 1; i <= 30; i++ {
		steps = append(steps, map[string]any{"say": fmt.Sprintf("progress %d of 30", i)}, map[string]any{"sleep": "100ms"})
	}
	steps = append(steps, map[string]any{"ask": "go on?"}, map[string]any{"say": "finishing"})
	script, _ := json.Marshal(map[string]any{"steps": steps})

	type sent struct {
		text       string
		before, at time.Time
	}
	var sends []sent
	send := func(text string) bool {
		before := time.Now()
		status, body := call(http.MethodPost, c.web(path+"/messages"), c.approver, map[string]string{"text": text}, nil)
		sends = append(sends, sent{text, before, time.Now()})
		return expect(status == 202, "console-approver sends a message (HTTP %d %s)", status, oneLine(body))
	}
	if !send(string(script)) {
		finish()
	}

	// The call that needs approval: the platform says so, with the object to decide.
	held, ok := direct.wait("the call held for approval", 60*time.Second, func(e event) bool { return e.Type == "tool" && e.Status == "awaiting-approval" })
	if ok {
		expect(held.Tool == "restart_service" && held.Approval != "" && held.PolicyID == "e2e-ops/restart-with-approval", "the held call is announced with its approval and its rule (%s, %s)", held.Approval, held.PolicyID)
		expect(c.waitPhase(c.session, "AwaitingApproval", 10*time.Second), "the session is AwaitingApproval while the call is held")
		target := c.apiServer + "/apis/agents.tfg.dev/v1alpha1/namespaces/" + c.namespace + "/toolapprovals/" + held.Approval
		status, _ := patch(target, c.viewer, map[string]any{"spec": map[string]any{"decision": "Approved"}})
		expect(status == 403, "console-viewer cannot approve (got %d)", status)
		status, body := patch(target, c.approver, map[string]any{"spec": map[string]any{"decision": "Approved", "comment": "ok for the test"}})
		expect(status == 200, "console-approver approves the call (HTTP %d %s)", status, oneLine(body))
	}
	if _, ok := direct.wait("the question of the agent", 90*time.Second, func(e event) bool { return e.Type == "status" && e.Phase == "AwaitingInput" }); ok {
		expect(c.phase(c.session) == "AwaitingInput", "the session is AwaitingInput while the agent waits for an answer")
		send("yes")
	}
	_, completed := direct.wait("the end of the session", 60*time.Second, func(e event) bool { return e.Type == "status" && e.Phase == "Completed" })
	expect(completed && c.waitPhase(c.session, "Completed", 10*time.Second), "the session ends Completed")
	status, _ = call(http.MethodPost, c.web(path+"/messages"), c.approver, message, nil)
	expect(status == 409, "a finished session takes no more messages (got %d)", status)

	// --- (a) the events ------------------------------------------------------------
	say("(a) Events received by Server-Sent Events")
	proxied.wait("the end of the session on the stream through the API server", 20*time.Second, func(e event) bool { return e.Type == "status" && e.Phase == "Completed" })
	events := direct.events()
	var order []string
	for _, e := range events {
		switch {
		case e.Type == "status":
			order = append(order, "phase:"+e.Phase)
		case e.Type == "tool":
			order = append(order, "tool:"+e.Tool+":"+e.Status)
		case e.Type == "message" && e.Role == "user":
			order = append(order, "user")
		case e.Type == "message" && (e.Text == "starting" || e.Text == "go on?" || e.Text == "finishing"):
			order = append(order, "agent:"+e.Text)
		}
	}
	// What the agent does, in its order. The phase goes back to Working when
	// the approval is decided (no call waits any more), which the operator
	// writes while the approved call runs: that event and the end of the call
	// come from two sources and may arrive either way round, so the phases
	// are checked as a sequence of their own.
	want := []string{"phase:Working", "user", "agent:starting", "tool:get_status:started", "tool:get_status:succeeded", "tool:delete_database:started", "tool:delete_database:denied",
		"tool:restart_service:started", "tool:restart_service:awaiting-approval", "phase:AwaitingApproval", "tool:restart_service:succeeded",
		// After the answer the agent ends at once: the session may go from
		// AwaitingInput to Completed without being seen Working in between.
		"agent:go on?", "phase:AwaitingInput", "user", "agent:finishing", "phase:Completed"}
	expect(subsequence(want, order), "the conversation arrives in order: message, tool calls, approval, question, answer, end\n      got: %s", strings.Join(order, " "))
	phases := []string{"phase:Working", "tool:restart_service:awaiting-approval", "phase:AwaitingApproval", "phase:Working", "agent:go on?", "phase:AwaitingInput", "phase:Completed"}
	expect(subsequence(phases, order), "the phases follow the conversation: Working, AwaitingApproval while the call is held, Working again before the agent asks, AwaitingInput, Completed")
	increasing := true
	for i := 1; i < len(events); i++ {
		increasing = increasing && atoi(events[i].ID) > atoi(events[i-1].ID)
	}
	expect(increasing, "event ids increase (%d events)", len(events))
	text := func(match string) bool {
		for _, e := range events {
			if e.Type == "message" && strings.Contains(e.Text, match) {
				return true
			}
		}
		return false
	}
	expect(text("https://example.com/: HTTP 200"), "the agent reached an allowed host through the egress proxy")
	expect(text("https://pastebin.com/: denied"), "and was refused a host no policy allows")
	if c.gateway != "" && c.idle != "" {
		expect(text("/sessions/"+c.namespace+"/"+c.idle+"/: failed: HTTP 403"), "the sandbox's token does not open the route of another session (403 at the gateway)")
	}
	expect(text("open /var/run/secrets/kubernetes.io/serviceaccount/token: no such file or directory"), "the sandbox holds no Kubernetes API token")
	// What reached the agent with the message: the trace context, and not the BFF's token.
	headers := ""
	for _, e := range events {
		if rest, ok := strings.CutPrefix(e.Text, "results: "); ok && e.Type == "message" {
			var results []struct{ Kind, Output string }
			_ = json.Unmarshal([]byte(rest), &results)
			for _, r := range results {
				if r.Kind == "headers" {
					headers = r.Output
				}
			}
		}
	}
	expect(headers != "" && !strings.Contains(headers, "Authorization"), "the BFF's token for the gateway does not reach the agent (headers received: %s)", headers)
	expect(strings.Contains(headers, "Traceparent") && strings.Contains(headers, "Baggage"), "the trace context and the session identifier do")
	// The same conversation from the list call, and a stream that resumes where another left off.
	status, body = call(http.MethodGet, c.web(path+"/events"), c.approver, nil, nil)
	var listed struct {
		Items []event `json:"items"`
	}
	_ = json.Unmarshal(body, &listed)
	expect(status == 200 && len(listed.Items) == len(events), "the list call returns the same %d events (got %d)", len(events), len(listed.Items))
	if len(events) > 5 {
		middle := events[len(events)/2]
		resumed := openStream("resumed", c.web(path+"/events/stream?after="+middle.ID), c.approver)
		last := events[len(events)-1]
		resumed.wait("the last event", 10*time.Second, func(e event) bool { return e.ID == last.ID })
		got := resumed.events()
		expect(len(got) == len(events)-len(events)/2-1 && got[0].ID == events[len(events)/2+1].ID, "a stream opened with after=%s resumes with the next event (%d events)", middle.ID, len(got))
		resumed.cancel()
	}
	same := len(proxied.events()) == len(events)
	expect(same, "the stream through the API server carried the same events (%d of %d)", len(proxied.events()), len(events))

	// --- (b) the audit trail ---------------------------------------------------------
	say("(b) Audit trail")
	type auditEntry struct {
		ID     string `json:"id"`
		Action string `json:"action"`
		Actor  struct {
			Type, Name string
		} `json:"actor"`
		Decision string `json:"decision"`
		PolicyID string `json:"policyId"`
		Session  string `json:"session"`
		TraceID  string `json:"traceId"`
		Message  string `json:"message"`
	}
	var trail []auditEntry
	next := ""
	for page := 0; page < 20; page++ {
		status, body := call(http.MethodGet, c.web("/audit?namespace="+c.namespace+"&q="+url.QueryEscape(c.session)+"&limit=40&range=1h"+next), c.approver, nil, nil)
		var p struct {
			Items    []auditEntry `json:"items"`
			Continue string       `json:"continue"`
		}
		if status != 200 || json.Unmarshal(body, &p) != nil {
			fail("reading the audit trail: HTTP %d %s", status, oneLine(body))
			break
		}
		trail = append(trail, p.Items...)
		if p.Continue == "" {
			break
		}
		next = "&continue=" + url.QueryEscape(p.Continue)
	}
	var mine []auditEntry
	for _, e := range trail {
		if e.Session == c.session {
			mine = append(mine, e)
		}
	}
	find := func(action, decision, contains string) *auditEntry {
		for i := range mine {
			if mine[i].Action == action && (decision == "" || mine[i].Decision == decision) && strings.Contains(mine[i].Message+" "+mine[i].PolicyID, contains) {
				return &mine[i]
			}
		}
		return nil
	}
	approverName := "system:serviceaccount:headlamp:console-approver"
	userMessages := 0
	for _, e := range mine {
		if e.Action == "message.send" && e.Actor.Type == "user" && e.Actor.Name == approverName {
			userMessages++
		}
	}
	expect(userMessages == 2, "both messages of the user are on record, with who sent them (%d records, %d of the session in %d pages)", userMessages, len(mine), len(trail)/40+1)
	expect(find("tool.call", "allow", "e2e-ops/get_status") != nil, "the allowed tool call, with its rule")
	expect(find("credential.use", "allow", "e2e-ops/get_status") != nil, "the use of the connector's credential")
	expect(find("tool.call", "deny", "e2e-ops/delete_database") != nil, "the denied tool call")
	expect(find("approval.request", "approval", "e2e-ops/restart-with-approval") != nil, "the request for approval")
	approved := find("approval.approve", "allow", "restart_service")
	expect(approved != nil && approved.Actor.Type == "user" && approved.Actor.Name == approverName, "the approval, with the person who approved (%s)", actorOf(approved))
	expect(find("tool.call", "allow", "e2e-ops/restart_service") != nil, "the approved tool call")
	expect(find("egress.connect", "allow", "example.com:443") != nil, "the allowed connection, with its AgentPolicy")
	expect(find("egress.connect", "deny", "pastebin.com:443") != nil, "the denied connection")
	traceID := ""
	if first := find("message.send", "", ""); first != nil {
		for i := len(mine) - 1; i >= 0; i-- { // oldest first: the message that started the task
			if mine[i].Action == "message.send" {
				traceID = mine[i].TraceID
				break
			}
		}
	}
	traced := 0
	for _, e := range mine {
		if e.TraceID == traceID && traceID != "" {
			traced++
		}
	}
	expect(traceID != "" && traced >= 8, "the records carry the trace of the message that caused them (%d records in trace %s)", traced, traceID)

	// --- (c) the trace ---------------------------------------------------------------
	say("(c) One trace from the user's message to the network connection (O6)")
	if c.tempo == "" {
		fail("no Tempo address given: the trace cannot be checked")
	} else {
		checkTrace(c.tempo, traceID, c.session)
	}

	// --- cancelling ------------------------------------------------------------------
	if c.idle != "" {
		say("Cancelling a session through the BFF")
		idlePath := c.sessionPath(c.idle)
		idleStream := openStream("cancelled session", c.web(idlePath+"/events/stream?after=0"), c.approver)
		long, _ := json.Marshal(map[string]any{"steps": []map[string]any{{"say": "waiting"}, {"sleep": "5m"}}})
		status, body := call(http.MethodPost, c.web(idlePath+"/messages"), c.approver, map[string]string{"text": string(long)}, nil)
		expect(status == 202, "a long task starts in a second session (HTTP %d %s)", status, oneLine(body))
		idleStream.wait("the agent's first message", 30*time.Second, func(e event) bool { return e.Type == "message" && e.Text == "waiting" })
		status, _ = call(http.MethodPost, c.web(idlePath+"/cancel"), c.viewer, map[string]string{}, nil)
		expect(status == 403, "console-viewer cannot cancel it (got %d)", status)
		status, body = call(http.MethodPost, c.aggregated(idlePath+"/cancel"), c.approver, map[string]string{}, nil)
		expect(status == 202, "console-approver cancels it, through the API server (HTTP %d %s)", status, oneLine(body))
		_, cancelled := idleStream.wait("the Cancelled phase", 30*time.Second, func(e event) bool { return e.Type == "status" && e.Phase == "Cancelled" })
		expect(cancelled && c.waitPhase(c.idle, "Cancelled", 10*time.Second), "the session ends Cancelled")
		status, _ = call(http.MethodPost, c.web(idlePath+"/cancel"), c.approver, map[string]string{}, nil)
		expect(status == 409, "cancelling it again is 409 (got %d)", status)
		status, body = call(http.MethodGet, c.web("/audit?namespace="+c.namespace+"&action=session.cancel&q="+url.QueryEscape(c.idle)), c.approver, nil, nil)
		expect(status == 200 && strings.Contains(string(body), approverName), "the cancellation is on record, with who asked for it")
		idleStream.cancel()
	}
	if c.declared != "" {
		say("Cancelling a session declaratively (spec.cancelRequested)")
		target := c.apiServer + "/apis/agents.tfg.dev/v1alpha1/namespaces/" + c.namespace + "/agentsessions/" + c.declared
		status, _ := patch(target, c.viewer, map[string]any{"spec": map[string]any{"cancelRequested": true}})
		expect(status == 403, "console-viewer cannot (got %d)", status)
		status, body := patch(target, c.approver, map[string]any{"spec": map[string]any{"cancelRequested": true}})
		expect(status == 200, "console-approver sets spec.cancelRequested with plain Kubernetes (HTTP %d %s)", status, oneLine(body))
		expect(c.waitPhase(c.declared, "Cancelled", 20*time.Second), "the operator moves the session to Cancelled")
		status, body = patch(target, c.approver, map[string]any{"spec": map[string]any{"cancelRequested": false}})
		expect(status == 422, "a requested cancellation cannot be withdrawn (got %d %s)", status, oneLine(body))
	}

	// --- the agent with a model -------------------------------------------------------
	if c.llm != "" {
		say("The agent in LLM mode: a tool loop through the gateway's model route")
		llmPath := c.sessionPath(c.llm)
		llmStream := openStream("LLM session", c.web(llmPath+"/events/stream?after=0"), c.approver)
		status, body := call(http.MethodPost, c.web(llmPath+"/messages"), c.approver, map[string]string{"text": "Check the web service.\nuse e2e-ops__get_status {\"service\":\"web\"}"}, nil)
		expect(status == 202, "a message for the model (HTTP %d %s)", status, oneLine(body))
		_, called := llmStream.wait("the tool call the model asked for", 60*time.Second, func(e event) bool { return e.Type == "tool" && e.Tool == "get_status" && e.Status == "succeeded" })
		expect(called, "the model asks for a tool and the agent calls it through the gateway")
		answer, answered := llmStream.wait("the model's answer", 60*time.Second, func(e event) bool {
			return e.Type == "message" && e.Role == "agent" && strings.HasPrefix(e.Text, "The tool returned:")
		})
		expect(answered && strings.Contains(answer.Text, "get_status"), "the tool's result goes back to the model, which answers with it")
		if _, ok := llmStream.wait("the agent waiting for the next message", 30*time.Second, func(e event) bool { return e.Type == "status" && e.Phase == "AwaitingInput" }); ok {
			status, body = call(http.MethodPost, c.web(llmPath+"/messages"), c.approver, map[string]string{"text": "ping"}, nil)
			expect(status == 202, "a second turn in the same task (HTTP %d %s)", status, oneLine(body))
			_, pong := llmStream.wait("the second answer", 60*time.Second, func(e event) bool {
				return e.Type == "message" && e.Role == "agent" && e.Text == "pong from the test model"
			})
			expect(pong, "the model answers the second turn")
		}
		status, body = call(http.MethodGet, c.web("/audit?namespace="+c.namespace+"&q="+url.QueryEscape(c.llm)+"&limit=100&range=1h"), c.approver, nil, nil)
		modelCalls := strings.Count(string(body), `"action":"model.`)
		fmt.Printf("      records of model calls and usage in the audit trail: %d\n", modelCalls)
		status, _ = call(http.MethodPost, c.web(llmPath+"/cancel"), c.approver, map[string]string{}, nil)
		expect(status == 202 && c.waitPhase(c.llm, "Cancelled", 20*time.Second), "the conversation is ended by cancelling the session (HTTP %d)", status)
		llmStream.cancel()
	}

	// --- (e) latency -----------------------------------------------------------------
	say("(e) Latency from event to console (O5: p95 < 1 s)")
	// The clocks of this machine and of the cluster differ. A message of the
	// user is timed by the BFF between the moment this program sent it and
	// the moment it got the answer: that bounds the difference.
	var offsets []float64
	userEvents := 0
	for _, e := range events {
		if e.Type == "message" && e.Role == "user" && userEvents < len(sends) {
			s := sends[userEvents]
			userEvents++
			mid := s.before.Add(s.at.Sub(s.before) / 2)
			offsets = append(offsets, e.Time.Sub(mid).Seconds())
		}
	}
	offset := 0.0
	for _, o := range offsets {
		offset += o / float64(len(offsets))
	}
	fmt.Printf("      clock of the cluster minus clock of this machine: %+.1f ms (from %d messages; half the request time, %.0f ms, is its uncertainty)\n",
		offset*1000, len(offsets), sends[0].at.Sub(sends[0].before).Seconds()*500)
	report := func(s *stream) float64 {
		var latencies []float64
		for _, e := range s.events() {
			// Events that were already there when the stream opened were not delivered live.
			if e.Time.Before(s.opened.Add(time.Duration(offset * float64(time.Second)))) {
				continue
			}
			latencies = append(latencies, (e.at.Sub(e.Time).Seconds()+offset)*1000)
		}
		sort.Float64s(latencies)
		p95 := percentile(latencies, 95)
		fmt.Printf("      %-12s %3d events   p50 %6.1f ms   p95 %6.1f ms   max %6.1f ms\n", s.name, len(latencies), percentile(latencies, 50), p95, percentile(latencies, 100))
		return p95
	}
	expect(report(direct) < 1000, "web console path: p95 under 1 s")
	expect(report(proxied) < 1000, "through the API server (Headlamp plugin): p95 under 1 s")

	// A stream through the API server must outlive the API server's request
	// timeout (60 s), which only watches do.
	if wait := time.Until(proxied.opened.Add(c.hold)); wait > 0 {
		fmt.Printf("      keeping the stream through the API server open for another %s...\n", wait.Round(time.Second))
		time.Sleep(wait)
	}
	proxied.mu.Lock()
	closed, closedAt := proxied.closed, proxied.closedAt
	proxied.mu.Unlock()
	expect(!closed, "the stream through the API server is still open after %s%s", time.Since(proxied.opened).Round(time.Second), closedNote(closed, closedAt, proxied.opened))
	direct.cancel()
	proxied.cancel()
	finish()
}

func closedNote(closed bool, at, opened time.Time) string {
	if !closed {
		return ""
	}
	return fmt.Sprintf(" (it was closed after %s)", at.Sub(opened).Round(time.Second))
}

func finish() {
	if failures > 0 {
		fmt.Printf("\n%d check(s) FAILED\n", failures)
		os.Exit(1)
	}
	fmt.Println("\nAll checks passed.")
	os.Exit(0)
}

func actorOf(e any) string {
	b, _ := json.Marshal(e)
	var v struct {
		Actor struct{ Type, Name string } `json:"actor"`
	}
	_ = json.Unmarshal(b, &v)
	if v.Actor.Name == "" {
		return "no record"
	}
	return v.Actor.Type + " " + v.Actor.Name
}

func patch(target, token string, body any) (int, []byte) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPatch, target, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/merge-patch+json")
	res, err := insecure.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, out
}

func oneLine(b []byte) string {
	var v struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &v) == nil && v.Message != "" {
		return v.Message
	}
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// subsequence tells whether want appears in got, in order (not necessarily contiguous).
func subsequence(want, got []string) bool {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	return i == len(want)
}

// checkTrace reads the trace from Tempo and looks for the four points that
// O6 asks one trace to join.
func checkTrace(tempo, traceID, session string) {
	if traceID == "" {
		fail("no trace identifier in the audit trail")
		return
	}
	type span struct {
		service, name string
		attrs         map[string]string
	}
	var spans []span
	read := func() bool {
		status, body := call(http.MethodGet, strings.TrimRight(tempo, "/")+"/api/traces/"+traceID, "", nil, nil)
		if status != 200 {
			return false
		}
		var trace struct {
			Batches []struct {
				Resource struct {
					Attributes []attr `json:"attributes"`
				} `json:"resource"`
				ScopeSpans []struct {
					Spans []struct {
						Name       string `json:"name"`
						Attributes []attr `json:"attributes"`
					} `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"batches"`
		}
		if json.Unmarshal(body, &trace) != nil {
			return false
		}
		spans = nil
		for _, b := range trace.Batches {
			service := attrs(b.Resource.Attributes)["service.name"]
			for _, ss := range b.ScopeSpans {
				for _, s := range ss.Spans {
					spans = append(spans, span{service, s.Name, attrs(s.Attributes)})
				}
			}
		}
		return true
	}
	has := func(service string, match func(span) bool) bool {
		for _, s := range spans {
			if s.service == service && match(s) {
				return true
			}
		}
		return false
	}
	points := []struct {
		what    string
		service string
		match   func(span) bool
	}{
		{"1. the user's message (BFF)", "atalaya-bff", func(s span) bool { return s.name == "session.message" && s.attrs["session.id"] == session }},
		{"2. the A2A task (agent)", "atalaya-reference-agent", func(s span) bool {
			return strings.HasPrefix(s.name, "invoke_agent") && s.attrs["session.id"] == session
		}},
		{"   the agent's tool call", "atalaya-reference-agent", func(s span) bool { return s.name == "execute_tool restart_service" }},
		{"3. the decision on the tool call (decision service), with the decision and the rule", "atalaya-pdp", func(s span) bool {
			return s.attrs["gen_ai.tool.name"] == "restart_service" && s.attrs["decision"] == "allow" && s.attrs["policy.id"] == "e2e-ops/restart-with-approval" && s.attrs["approval.id"] != ""
		}},
		{"   a denied tool call, with its reason", "atalaya-pdp", func(s span) bool {
			return s.attrs["gen_ai.tool.name"] == "delete_database" && s.attrs["decision"] == "deny" && s.attrs["decision.reason"] == "tool-not-allowed"
		}},
		{"4. the network connection (egress proxy), with the verdict and the rule", "atalaya-egress-proxy", func(s span) bool {
			return s.attrs["server.address"] == "example.com" && s.attrs["network.verdict"] == "allowed" && s.attrs["policy.id"] == "AgentPolicy/atalaya-e2e/web"
		}},
		{"   a denied connection", "atalaya-egress-proxy", func(s span) bool {
			return s.attrs["server.address"] == "pastebin.com" && s.attrs["network.verdict"] == "denied"
		}},
	}
	// Spans are exported in batches and Tempo takes a moment to serve them.
	complete := func() bool {
		for _, p := range points {
			if !has(p.service, p.match) {
				return false
			}
		}
		return true
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if read() && complete() {
			break
		}
		time.Sleep(2 * time.Second)
	}
	services := map[string]int{}
	for _, s := range spans {
		services[s.service]++
	}
	fmt.Printf("      trace %s: %d spans %v\n", traceID, len(spans), services)
	for _, p := range points {
		expect(has(p.service, p.match), "%s", p.what)
	}
}

type attr struct {
	Key   string `json:"key"`
	Value struct {
		StringValue *string `json:"stringValue"`
		IntValue    any     `json:"intValue"`
	} `json:"value"`
}

func attrs(list []attr) map[string]string {
	out := map[string]string{}
	for _, a := range list {
		switch {
		case a.Value.StringValue != nil:
			out[a.Key] = *a.Value.StringValue
		case a.Value.IntValue != nil:
			out[a.Key] = fmt.Sprint(a.Value.IntValue)
		}
	}
	return out
}
