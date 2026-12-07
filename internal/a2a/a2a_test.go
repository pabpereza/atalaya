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

package a2a

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testAgent(t *testing.T) (*Client, func()) {
	t.Helper()
	srv := &Server{Handler: func(ctx context.Context, run *Run) (string, error) {
		switch run.Input.Text() {
		case "ask":
			run.Say("thinking")
			answer, _, err := run.Ask(ctx, "which one?")
			if err != nil {
				return "", err
			}
			run.Artifact("result", TextPart("you said "+answer.Text()))
			return "done", nil
		case "fail":
			return "", errors.New("boom")
		case "wait":
			<-ctx.Done()
			return "", context.Cause(ctx)
		}
		return "echo " + run.Input.Text(), nil
	}}
	ts := httptest.NewServer(srv)
	return &Client{URL: ts.URL, HTTP: ts.Client()}, ts.Close
}

func user(text, taskID string) SendMessageRequest {
	return SendMessageRequest{Message: Message{MessageID: NewID(), TaskID: taskID, Role: RoleUser, Parts: []Part{TextPart(text)}}}
}

func states(t *testing.T, c *Client, req SendMessageRequest) (string, []TaskState) {
	t.Helper()
	var id string
	var seen []TaskState
	err := c.SendStreaming(context.Background(), req, func(ev StreamResponse) error {
		if ev.Task != nil {
			id = ev.Task.ID
		}
		if st, ok := ev.State(); ok && (len(seen) == 0 || seen[len(seen)-1] != st) {
			seen = append(seen, st)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return id, seen
}

func equal(a []TaskState, b ...TaskState) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestStreamingTaskLifecycle(t *testing.T) {
	c, stop := testAgent(t)
	defer stop()

	// The stream begins with the task and ends when it is over.
	_, seen := states(t, c, user("hello", ""))
	if !equal(seen, StateSubmitted, StateWorking, StateCompleted) {
		t.Fatalf("states of a simple task: %v", seen)
	}

	// A task that needs input closes its stream there and goes on with the next message.
	id, seen := states(t, c, user("ask", ""))
	if !equal(seen, StateSubmitted, StateWorking, StateInputRequired) {
		t.Fatalf("states up to the question: %v", seen)
	}
	_, seen = states(t, c, user("the blue one", id))
	if !equal(seen, StateInputRequired, StateWorking, StateCompleted) {
		t.Fatalf("states after the answer: %v", seen)
	}
	task, err := c.GetTask(context.Background(), id)
	if err != nil || len(task.Artifacts) != 1 || task.Artifacts[0].Parts[0].Text != "you said the blue one" {
		t.Fatalf("task after the answer: %+v, %v", task, err)
	}

	// A finished task takes no more messages.
	var rerr *Error
	if _, err := c.Send(context.Background(), user("more", id)); !errors.As(err, &rerr) || rerr.Code != CodeUnsupportedOperation {
		t.Fatalf("message to a finished task: %v", err)
	}

	_, seen = states(t, c, user("fail", ""))
	if !equal(seen, StateSubmitted, StateWorking, StateFailed) {
		t.Fatalf("states of a failing task: %v", seen)
	}
}

func TestCancelTask(t *testing.T) {
	c, stop := testAgent(t)
	defer stop()
	req := user("wait", "")
	req.Configuration = &SendMessageConfiguration{ReturnImmediately: true}
	res, err := c.Send(context.Background(), req)
	if err != nil || res.Task == nil {
		t.Fatal(err)
	}
	done := make(chan []TaskState, 1)
	go func() {
		var seen []TaskState
		_ = c.Subscribe(context.Background(), res.Task.ID, func(ev StreamResponse) error {
			if st, ok := ev.State(); ok {
				seen = append(seen, st)
			}
			return nil
		})
		done <- seen
	}()
	time.Sleep(50 * time.Millisecond)
	task, err := c.CancelTask(context.Background(), res.Task.ID)
	if err != nil || task.Status.State != StateCanceled {
		t.Fatalf("cancel: %+v, %v", task.Status, err)
	}
	select {
	case seen := <-done:
		if len(seen) == 0 || seen[len(seen)-1] != StateCanceled {
			t.Fatalf("the subscriber did not see the cancellation: %v", seen)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the subscription did not end with the task")
	}
	var rerr *Error
	if _, err := c.CancelTask(context.Background(), res.Task.ID); !errors.As(err, &rerr) || rerr.Code != CodeTaskNotCancelable {
		t.Fatalf("cancelling twice: %v", err)
	}
	if _, err := c.GetTask(context.Background(), "nope"); !errors.As(err, &rerr) || rerr.Code != CodeTaskNotFound {
		t.Fatalf("unknown task: %v", err)
	}
}

func TestVersionIsRequired(t *testing.T) {
	c, stop := testAgent(t)
	defer stop()
	c.Prepare = func(_ context.Context, r *http.Request) error { r.Header.Set(VersionHeader, "0.3"); return nil }
	var rerr *Error
	if _, err := c.Send(context.Background(), user("hello", "")); !errors.As(err, &rerr) || rerr.Code != CodeVersionNotSupported {
		t.Fatalf("version 0.3 must be refused: %v", err)
	}
}
