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

package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/httpconn"
	"github.com/pabpereza/atalaya/internal/policy"
	"github.com/pabpereza/atalaya/internal/secrets"
)

// HTTP sends the requests of the http connectors. The agent chooses a method
// and a path the grants allow; the host is the connector's, the credential is
// read from the secret store for each request and added here, redirects are
// not followed, and the credential is blanked out of whatever comes back.
type HTTP struct {
	// Secrets reads the credentials (OpenBao).
	Secrets secrets.Reader
	Audit   audit.Sink
	// Timeout of one request; MaxResponse is how many bytes of the answer are kept.
	Timeout     time.Duration
	MaxResponse int64
	// Transport is replaceable in tests.
	Transport http.RoundTripper
}

var _ Backend = (*HTTP)(nil)

func (b *HTTP) Type() atalayav1.ConnectorType { return atalayav1.ConnectorHTTP }

func (b *HTTP) check(c *atalayav1.Connector) error {
	if err := httpconn.Validate(c.Spec.HTTP); err != nil {
		return err
	}
	if auth := c.Spec.HTTP.Auth; auth != nil && secrets.StoreOf(auth.SecretRef) != atalayav1.SecretStoreOpenBao {
		return fmt.Errorf("auth.secretRef.store %q: http connectors read their credential from OpenBao", auth.SecretRef.Store)
	}
	return nil
}

func (b *HTTP) Tools(c *atalayav1.Connector) ([]Tool, error) {
	if err := b.check(c); err != nil {
		return nil, err
	}
	var out []Tool
	for _, t := range httpconn.Tools(c.Spec.HTTP) {
		out = append(out, Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out, nil
}

// responseHeaders are the headers of the answer the agent gets to see.
var responseHeaders = []string{"Content-Type", "Location", "Etag", "Last-Modified", "Retry-After", "Link"}

func (b *HTTP) client() *http.Client {
	transport := b.Transport
	if transport == nil {
		base := http.DefaultTransport.(*http.Transport).Clone()
		base.Proxy = nil // the connector goes straight to the API it was given
		transport = base
	}
	timeout := b.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{
		Transport: transport, Timeout: timeout,
		// A redirect is an answer for the agent to read, not an order to
		// follow: the API does not get to choose where the credential goes.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (b *HTTP) Call(ctx context.Context, c *atalayav1.Connector, caller Caller, tool string, arguments json.RawMessage) Result {
	start := time.Now()
	e := event(c, caller, tool, start)
	e.Attributes = map[string]any{}
	refuse := func(reason, message string) Result {
		e.Decision, e.Reason, e.Message = audit.Deny, reason, message
		e.Duration = time.Since(start)
		if err := b.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
			return Refused(b.Type(), ReasonAuditUnavailable, "the refusal could not be recorded")
		}
		return Refused(b.Type(), reason, message)
	}

	if err := b.check(c); err != nil {
		return refuse(ReasonInvalidConnector, err.Error())
	}
	spec := c.Spec.HTTP
	args, err := policy.ParseArguments(arguments)
	if err != nil {
		return refuse(httpconn.ReasonBadRequest, err.Error())
	}
	// The same resolution the decision service judged.
	req, err := httpconn.Resolve(spec, tool, args)
	if err != nil {
		var refusal *httpconn.Refusal
		if errors.As(err, &refusal) {
			return refuse(refusal.Reason, refusal.Message)
		}
		return refuse(httpconn.ReasonBadRequest, err.Error())
	}
	base, err := httpconn.BaseURL(spec)
	if err != nil {
		return refuse(ReasonInvalidConnector, err.Error())
	}
	target := httpconn.URL(base, req)
	e.Attributes["http.request.method"] = req.Method
	e.Attributes["server.address"] = base.Host
	e.Attributes["url.path"] = target.EscapedPath()

	var body io.Reader
	if req.Body != nil {
		body = bytes.NewReader(req.Body)
	}
	out, err := http.NewRequestWithContext(ctx, req.Method, target.String(), body)
	if err != nil {
		return refuse(httpconn.ReasonBadRequest, "the request could not be built")
	}
	for name, values := range req.Headers {
		out.Header[name] = values
	}
	out.Header.Set("User-Agent", "atalaya-http-connector")

	// The credential: read for this request, added here, never handed back.
	var redact []string
	if auth := spec.Auth; auth != nil {
		credential, err := b.Secrets.Read(ctx, auth.SecretRef)
		if err != nil {
			return refuse(ReasonCredential, "the credential of the connector could not be read")
		}
		e.CredentialRef = secrets.Describe(auth.SecretRef)
		redact = append(redact, credential)
		switch auth.Type {
		case "", atalayav1.InjectBearer:
			out.Header.Set("Authorization", "Bearer "+credential)
		case atalayav1.InjectBasic:
			encoded := base64.StdEncoding.EncodeToString([]byte(credential))
			redact = append(redact, encoded)
			out.Header.Set("Authorization", "Basic "+encoded)
		case atalayav1.InjectHeader:
			out.Header.Set(auth.Name, credential)
		case atalayav1.InjectQuery:
			q := out.URL.Query()
			q.Set(auth.Name, credential)
			out.URL.RawQuery = q.Encode()
		default:
			return refuse(ReasonInvalidConnector, "unknown credential injection type")
		}
	}

	// Recorded before anything is sent: the API does not hear of a request
	// the trail does not already know of.
	if !announce(ctx, b.Audit, e, fmt.Sprintf("about to send %s %s%s", req.Method, base.Host, target.EscapedPath())) {
		return Refused(b.Type(), ReasonAuditUnavailable, "the request could not be recorded: nothing was sent")
	}
	resp, err := b.client().Do(out)
	if err != nil {
		// net/http quotes the URL in its errors, and the URL may carry the credential.
		return refuse(ReasonUpstream, scrub(strings.ReplaceAll(err.Error(), out.URL.String(), target.String()), redact))
	}
	defer resp.Body.Close()
	limit := b.MaxResponse
	if limit <= 0 {
		limit = 256 << 10
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	truncated := int64(len(raw)) > limit
	if truncated {
		raw = raw[:limit]
	}
	sum := sha256.Sum256(raw)

	reply := map[string]any{"status": resp.StatusCode, "truncated": truncated}
	headers := map[string]string{}
	for _, name := range responseHeaders {
		if v := resp.Header.Get(name); v != "" {
			headers[name] = scrub(v, redact)
		}
	}
	reply["headers"] = headers
	if utf8.Valid(raw) {
		reply["body"] = scrub(string(raw), redact)
	} else {
		// A body that is not text goes back in base64: the credential is taken
		// out of the bytes first, or the encoding would carry it past scrub.
		reply["body"], reply["bodyEncoding"] = base64.StdEncoding.EncodeToString(scrubBytes(raw, redact)), "base64"
	}

	e.Decision, e.Reason = audit.Allow, ReasonAllowed
	e.Duration = time.Since(start)
	e.Attributes["http.response.status_code"] = resp.StatusCode
	e.Attributes["output.bytes"] = len(raw)
	e.Attributes["output.sha256"] = hex.EncodeToString(sum[:])
	e.Attributes["output.truncated"] = truncated
	e.Message = fmt.Sprintf("%s %s%s: status %d, %d bytes (sha256 %s)", req.Method, base.Host, target.EscapedPath(), resp.StatusCode, len(raw), hex.EncodeToString(sum[:]))
	if readErr != nil {
		e.Message += "; the answer was cut short: " + scrub(readErr.Error(), redact)
	}
	if err := b.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
		return Refused(b.Type(), ReasonAuditUnavailable, "the request was sent, but it could not be recorded; its answer is withheld")
	}
	return Result{Text: answer(reply)}
}

const removed = "[credential removed]"

// scrub blanks the credential out of text on its way to the agent or the
// logs: as it is, and in the encodings an API is likely to echo it in
// (percent-encoded, as in a URL or a form; base64, standard and URL-safe,
// with and without padding, at any alignment; hexadecimal). An API that
// transforms the credential in some other way before returning it is not
// covered: the connector cannot know every transformation.
func scrub(text string, secrets []string) string {
	return string(scrubBytes([]byte(text), secrets))
}

func scrubBytes(data []byte, secrets []string) []byte {
	for _, form := range forms(secrets) {
		data = bytes.ReplaceAll(data, form, []byte(removed))
	}
	return data
}

// forms lists what to look for, longest first so that a longer form is not
// broken by the replacement of a shorter one it contains.
func forms(secrets []string) [][]byte {
	seen := map[string]bool{}
	var out [][]byte
	add := func(s string) {
		// Very short fragments would blank out ordinary text.
		if len(s) >= 4 && !seen[s] {
			seen[s] = true
			out = append(out, []byte(s))
		}
	}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		add(s)
		add(url.QueryEscape(s))
		add(url.PathEscape(s))
		add(strings.ToLower(url.QueryEscape(s))) // %2f for %2F
		add(hex.EncodeToString([]byte(s)))
		add(strings.ToUpper(hex.EncodeToString([]byte(s))))
		// Base64 of a text that contains the credential depends on where the
		// credential starts (three alignments). For each, the characters that
		// depend only on the credential's own bytes are always the same.
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			add(enc.EncodeToString([]byte(s)))
			for offset := 1; offset <= 2; offset++ {
				padded := append(make([]byte, offset), s...)
				encoded := enc.EncodeToString(padded)
				// Drop the characters that mix in the bytes before (offset 1:
				// two characters; offset 2: three) and the last one if it
				// mixes in the bytes after.
				start, end := offset+1, len(encoded)
				if len(padded)%3 != 0 {
					end--
				}
				if start < end {
					add(encoded[start:end])
				}
			}
			if len(s)%3 != 0 {
				whole := enc.EncodeToString([]byte(s))
				add(whole[:len(whole)-1])
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}
