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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Client calls one agent over the JSON-RPC binding.
type Client struct {
	// URL of the agent's JSON-RPC endpoint.
	URL string
	// HTTP is the client to use; it must not time out streams.
	HTTP *http.Client
	// Prepare, if set, completes each request: credentials, trace context.
	Prepare func(ctx context.Context, r *http.Request) error
}

func (c *Client) do(ctx context.Context, method string, params any, accept string) (*http.Response, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": NewID(), "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	req.Header.Set(VersionHeader, Version)
	if c.Prepare != nil {
		if err := c.Prepare(ctx, req); err != nil {
			return nil, err
		}
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		res.Body.Close()
		return nil, &HTTPError{Status: res.StatusCode, Body: strings.TrimSpace(string(text))}
	}
	return res, nil
}

// HTTPError is an answer that is not a JSON-RPC answer: something between
// the client and the agent refused the request, or the agent is not there.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("a2a: HTTP %d: %s", e.Status, e.Body) }

type rpcResult struct {
	Result json.RawMessage `json:"result"`
	Error  *Error          `json:"error"`
}

func (c *Client) call(ctx context.Context, method string, params, out any) error {
	res, err := c.do(ctx, method, params, "application/json")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var r rpcResult
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&r); err != nil {
		return fmt.Errorf("a2a: reading the answer to %s: %w", method, err)
	}
	if r.Error != nil {
		return r.Error
	}
	return json.Unmarshal(r.Result, out)
}

// Send sends a message and waits until the task is over or needs input.
func (c *Client) Send(ctx context.Context, req SendMessageRequest) (SendMessageResponse, error) {
	var out SendMessageResponse
	return out, c.call(ctx, MethodSendMessage, req, &out)
}

// GetTask returns the current state of a task.
func (c *Client) GetTask(ctx context.Context, id string) (Task, error) {
	var out Task
	return out, c.call(ctx, MethodGetTask, TaskRequest{ID: id}, &out)
}

// CancelTask asks the agent to stop a task.
func (c *Client) CancelTask(ctx context.Context, id string) (Task, error) {
	var out Task
	return out, c.call(ctx, MethodCancelTask, TaskRequest{ID: id}, &out)
}

// SendStreaming sends a message and calls each for every event, in order,
// until the agent closes the stream (the task is over, or needs input).
func (c *Client) SendStreaming(ctx context.Context, req SendMessageRequest, each func(StreamResponse) error) error {
	return c.streamCall(ctx, MethodSendStreamingMessage, req, each)
}

// Subscribe follows a task that is not over.
func (c *Client) Subscribe(ctx context.Context, id string, each func(StreamResponse) error) error {
	return c.streamCall(ctx, MethodSubscribeToTask, TaskRequest{ID: id}, each)
}

func (c *Client) streamCall(ctx context.Context, method string, params any, each func(StreamResponse) error) error {
	res, err := c.do(ctx, method, params, "text/event-stream")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		// An error is answered as plain JSON-RPC.
		var r rpcResult
		if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&r); err != nil {
			return fmt.Errorf("a2a: %s was answered with neither a stream nor JSON-RPC: %w", method, err)
		}
		if r.Error != nil {
			return r.Error
		}
		return fmt.Errorf("a2a: %s was not answered with a stream", method)
	}
	reader := bufio.NewReaderSize(res.Body, 64<<10)
	var data []byte
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimRight(line, "\r\n")
			switch {
			case len(line) == 0:
				if len(data) > 0 {
					var r rpcResult
					if jerr := json.Unmarshal(data, &r); jerr != nil {
						return fmt.Errorf("a2a: malformed event: %w", jerr)
					}
					data = nil
					if r.Error != nil {
						return r.Error
					}
					var ev StreamResponse
					if jerr := json.Unmarshal(r.Result, &ev); jerr != nil {
						return fmt.Errorf("a2a: malformed event: %w", jerr)
					}
					if cerr := each(ev); cerr != nil {
						return cerr
					}
				}
			case bytes.HasPrefix(line, []byte("data:")):
				data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))...)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
