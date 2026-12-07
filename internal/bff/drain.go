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

package bff

import (
	"io"
	"net/http"
	"sync"
	"time"
)

// What is left of a request body is read after the handler, up to this much
// and for this long. It covers every body the console API takes (1 MiB) and
// the Kubernetes API accepts (3 MiB); a larger one still ends with the
// connection closed, which is the right answer to it.
const (
	drainLimit   = 4 << 20
	drainTimeout = 5 * time.Second
)

// drainUnread reads what a handler left unread of the request body.
//
// A request that is refused before its body is looked at (401, 403: the user
// may not, whatever the body says; or the Kubernetes API answering 403 to a
// request passed through) leaves the body on the wire. net/http reads up to
// 256 KiB of it by itself; past that it closes the connection with data still
// arriving, and the kernel answers the client with a TCP reset. A browser
// retries; "kubectl port-forward" does not: one reset ends the whole
// forwarding session, for every connection through it. Reading the rest
// first lets the client finish sending, read the answer and keep its
// connection.
//
// The pass-through to the Kubernetes API closes the body it is given when
// the API server answers early, so the body is handed on without its Close:
// the server closes the real one when the request is over. It also sends its
// answer on at once (it carries watches), and net/http decides whether the
// connection survives when the header is written: so a refusal (a status of
// 400 or more) reads the rest of the body before its header goes out, and
// every request once more when its handler is done.
func drainUnread(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := r.Body
		if body == nil || body == http.NoBody || r.Header.Get("Upgrade") != "" {
			next.ServeHTTP(w, r)
			return
		}
		r.Body = io.NopCloser(body)
		d := &drainer{ResponseWriter: w, body: body}
		defer d.drain()
		next.ServeHTTP(d, r)
	})
}

// drainer is the ResponseWriter of a request whose body may be left unread.
type drainer struct {
	http.ResponseWriter
	body io.Reader
	once sync.Once
}

// drain reads what is left of the body, once. Best effort, and bounded in
// size and in time: a client that trickles its body does not keep the
// request open.
func (d *drainer) drain() {
	d.once.Do(func() {
		control := http.NewResponseController(d.ResponseWriter)
		_ = control.SetReadDeadline(time.Now().Add(drainTimeout))
		_, _ = io.CopyN(io.Discard, d.body, drainLimit)
		_ = control.SetReadDeadline(time.Time{})
	})
}

func (d *drainer) WriteHeader(status int) {
	if status >= http.StatusBadRequest {
		d.drain()
	}
	d.ResponseWriter.WriteHeader(status)
}

func (d *drainer) Flush() {
	if f, ok := d.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (d *drainer) Unwrap() http.ResponseWriter { return d.ResponseWriter }
