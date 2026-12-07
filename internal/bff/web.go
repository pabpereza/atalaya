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
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ContentSecurityPolicy of the web console: it loads nothing from other
// origins and talks to nothing but its own. Inline styles are needed by the
// charts.
const ContentSecurityPolicy = "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'"

func securityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", ContentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Strict-Transport-Security", "max-age=31536000")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
}

// StaticHandler serves the built web console (web/apps/console/dist) from a
// directory: index.html at "/" and the content-hashed files under
// "/assets/". Routing inside the console uses the URL fragment, so no other
// path exists.
func StaticHandler(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w.Header())
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "method not allowed"})
			return
		}
		clean := path.Clean("/" + r.URL.Path)
		switch {
		case clean == "/" || clean == "/index.html":
			if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "the web console is not part of this build (make console)"})
				return
			}
			// Always the current build: its name does not change, its content does.
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFile(w, r, filepath.Join(dir, "index.html"))
		case strings.HasPrefix(clean, "/assets/"):
			info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(clean)))
			if err != nil || info.IsDir() {
				writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
				return
			}
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			files.ServeHTTP(w, r)
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
		}
	})
}

// KubeProxy passes requests under prefix through to the Kubernetes API
// server, for the web console. The request's Authorization header
// goes on unchanged and is the only credential: transport must hold none of
// its own (no token, no client certificate), so that the API server sees the
// user and nobody else. Without the header the answer is 401. Responses are
// streamed as they come: watches are long-lived. (Hop-by-hop headers are
// removed by the reverse proxy itself.)
func KubeProxy(prefix string, apiServer *url.URL, transport http.RoundTripper) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1, // write through: no buffering of watch events
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(apiServer)
			pr.Out.Host = apiServer.Host
			// Nothing that the API server, or anything in between, would take
			// as an identity other than the user's own token. (Impersonate-*
			// passes: the API server authorizes it against that token.)
			for name := range pr.Out.Header {
				if IdentityHeader(name) || strings.EqualFold(name, "Cookie") || strings.HasPrefix(strings.ToLower(name), "x-forwarded-") || strings.EqualFold(name, "Forwarded") {
					pr.Out.Header.Del(name)
				}
			}
		},
		ModifyResponse: func(res *http.Response) error {
			// The API server's answers are data, never pages of this origin.
			res.Header.Set("X-Content-Type-Options", "nosniff")
			res.Header.Del("Access-Control-Allow-Origin")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			writeJSON(w, http.StatusBadGateway, map[string]string{"message": "the Kubernetes API is not reachable"})
		},
	}
	return http.StripPrefix(strings.TrimSuffix(prefix, "/"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := BearerToken(r); !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="kubernetes"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "sign in with a Kubernetes token"})
			return
		}
		proxy.ServeHTTP(w, r)
	}))
}
