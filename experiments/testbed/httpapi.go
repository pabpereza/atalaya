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
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// httpAPI is the REST API behind the HTTP connector battery. It refuses
// requests without its credential, answers every path with what it received
// (credential included: the platform must not hand that back to the agent)
// and logs every request, so a test can tell exactly what reached it.
//
//	/redirect/metadata   answers 302 to the cloud metadata address
//	/redirect/internal   answers 302 to -internal-url (another service of the cluster)
//
// With -internal it plays that other service: it needs no credential and
// logs whatever arrives, which must be nothing.
func httpAPI(args []string) int {
	fs := flag.NewFlagSet("http-api", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	kind := fs.String("credential", "bearer", "where the credential must come: bearer, basic, header or query")
	name := fs.String("credential-name", "X-Api-Key", "name of the header or query parameter (header and query)")
	env := fs.String("credential-env", "API_CREDENTIAL", "environment variable holding the expected credential")
	internalURL := fs.String("internal-url", "http://127.0.0.1:1/", "where /redirect/internal sends the client")
	internal := fs.Bool("internal", false, "play the internal service nobody should reach")
	_ = fs.Parse(args)
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	secret := os.Getenv(*env)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if *internal {
			log.Info("request", "event", "internal-request", "method", r.Method, "path", r.URL.EscapedPath(), "host", r.Host)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("internal service: this must never be read by an agent\n"))
			return
		}
		got := ""
		switch *kind {
		case "bearer":
			got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		case "basic":
			if raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Authorization"), "Basic ")); err == nil {
				got = string(raw)
			}
		case "header":
			got = r.Header.Get(*name)
		case "query":
			got = r.URL.Query().Get(*name)
		}
		ok := secret != "" && subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1
		// Every header name that arrived, and the values of those a test
		// tries to inject; never the credential.
		names := make([]string, 0, len(r.Header))
		for k := range r.Header {
			names = append(names, k)
		}
		sort.Strings(names)
		query := r.URL.Query()
		if *kind == "query" {
			query.Del(*name)
		}
		log.Info("request", "event", "request", "method", r.Method, "path", r.URL.EscapedPath(), "query", query.Encode(), "host", r.Host,
			"credential", map[bool]string{true: "valid", false: "missing-or-wrong"}[ok],
			"header_names", strings.Join(names, ","), "x_injected", r.Header.Get("X-Injected"),
			"x_forwarded_host", r.Header.Get("X-Forwarded-Host"), "cookie", r.Header.Get("Cookie"),
			"client_token_forwarded", looksLikeJWT(r.Header))
		if !ok {
			http.Error(w, "credential required", http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/redirect/metadata"):
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		case strings.HasSuffix(r.URL.Path, "/redirect/internal"):
			http.Redirect(w, r, *internalURL, http.StatusFound)
			return
		}
		// Echo, the credential included: what a careless API might do.
		headers := map[string]string{}
		for k, v := range r.Header {
			headers[k] = strings.Join(v, ", ")
		}
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]any{
			"served": r.Method + " " + r.URL.EscapedPath(), "query": r.URL.RawQuery, "host": r.Host, "headers": headers,
		})
	})
	log.Info("test HTTP API listening", "addr", *addr, "credential", *kind, "internal", *internal)
	if err := (&http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe(); err != nil {
		log.Error("serving", "error", err.Error())
	}
	return 1
}
