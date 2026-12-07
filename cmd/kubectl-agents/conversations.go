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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"
)

// consoleAPI is where the API server serves the consoles' backend (the BFF)
// as an aggregated API (docs/bff-api.md). Going through the API
// server, the user's credentials never reach the backend.
const consoleAPI = "/apis/console.atalaya.dev/v1alpha1"

// event is one entry of a session's conversation (docs/bff-api.md).
type event struct {
	ID         string `json:"id"`
	Time       string `json:"time"`
	Type       string `json:"type"` // message | tool | status
	Role       string `json:"role,omitempty"`
	Text       string `json:"text,omitempty"`
	Connector  string `json:"connector,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Arguments  string `json:"arguments,omitempty"`
	Status     string `json:"status,omitempty"`
	Approval   string `json:"approval,omitempty"`
	DurationMs *int64 `json:"durationMs,omitempty"`
	PolicyID   string `json:"policyId,omitempty"`
	Message    string `json:"message,omitempty"`
	Phase      string `json:"phase,omitempty"`
}

// conversations is the part of the consoles' backend the plugin uses.
type conversations interface {
	// Events returns the conversation of a session so far, oldest first.
	Events(ctx context.Context, namespace, session string) ([]event, error)
	// Send gives the session's agent a message from the user.
	Send(ctx context.Context, namespace, session, text string) error
	// Follow calls handle for every new entry after the one with the given
	// identifier (from now on, if empty) until the context ends or the stream does.
	Follow(ctx context.Context, namespace, session, after string, handle func(event)) error
}

// aggregatedConversations talks to the backend through the API server.
type aggregatedConversations struct{ rest rest.Interface }

func sessionPath(namespace, session, what string) string {
	return consoleAPI + "/namespaces/" + namespace + "/sessions/" + session + "/" + what
}

func (a *aggregatedConversations) Events(ctx context.Context, namespace, session string) ([]event, error) {
	raw, err := a.rest.Get().AbsPath(sessionPath(namespace, session, "events")).DoRaw(ctx)
	if err != nil {
		return nil, explain(err, raw)
	}
	var list struct {
		Items []event `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("unexpected answer from the consoles' backend: %w", err)
	}
	return list.Items, nil
}

func (a *aggregatedConversations) Send(ctx context.Context, namespace, session, text string) error {
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return err
	}
	raw, err := a.rest.Post().AbsPath(sessionPath(namespace, session, "messages")).
		SetHeader("Content-Type", "application/json").Body(body).DoRaw(ctx)
	if err != nil {
		return explain(err, raw)
	}
	return nil
}

// Follow reads the conversation as the API server can carry it: a watch on
// "sessionevents" whose body is a stream of Server-Sent Events.
func (a *aggregatedConversations) Follow(ctx context.Context, namespace, session, after string, handle func(event)) error {
	req := a.rest.Get().AbsPath(consoleAPI+"/namespaces/"+namespace+"/sessionevents").
		Param("watch", "true").Param("session", session)
	if after != "" {
		req = req.Param("after", after)
	}
	stream, err := req.Stream(ctx)
	if err != nil {
		return explain(err, nil)
	}
	defer stream.Close()
	err = readEvents(stream, handle)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// readEvents parses Server-Sent Events: "data:" lines up to an empty line are
// one event; comment lines (keep-alives) and other fields are skipped.
func readEvents(r io.Reader, handle func(event)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if len(data) > 0 {
				var ev event
				if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &ev); err == nil {
					handle(ev)
				}
				data = nil
			}
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	return scanner.Err()
}

// explain turns an error of the backend into something a person can act on.
// The backend answers {"message": "..."} with the HTTP status.
func explain(err error, body []byte) error {
	var status apierrors.APIStatus
	code := 0
	if ok := asStatus(err, &status); ok {
		code = int(status.Status().Code)
	}
	message := ""
	var parsed struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		message = parsed.Message
	}
	if message == "" && status != nil {
		message = status.Status().Message
	}
	switch code {
	case http.StatusNotFound, http.StatusNotImplemented, http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout:
		return fmt.Errorf("the consoles' backend (BFF) does not serve this (HTTP %d: %s); conversations need it deployed and registered as the API console.atalaya.dev", code, message)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("not allowed (HTTP %d: %s); talking to a session needs \"update\" on it, reading its conversation \"get\"", code, message)
	case http.StatusConflict:
		return fmt.Errorf("the session does not take this now (HTTP 409: %s)", message)
	case 0:
		return err
	}
	return fmt.Errorf("HTTP %d: %s", code, message)
}

func asStatus(err error, target *apierrors.APIStatus) bool {
	for err != nil {
		if s, ok := err.(apierrors.APIStatus); ok {
			*target = s
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
