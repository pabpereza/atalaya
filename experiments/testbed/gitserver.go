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
	"flag"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// gitServer serves the Git repositories under a directory over HTTP, read
// only and without credentials, for the GitOps check (hack/verify-gitops.sh):
// a GitOps tool inside the cluster clones from it, so the check depends on
// no Git hosting and on no secret. It speaks Git's "smart" protocol by
// running Git's own CGI program, git-http-backend, which must be installed
// next to git; pushes are refused (http-backend only takes them from an
// authenticated user, and nobody is).
//
//	http://<addr>/<repository>/.git      a repository with a working tree
//	http://<addr>/<repository>.git       a bare one
func gitServer(args []string) int {
	fs := flag.NewFlagSet("git-server", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	root := fs.String("root", "/srv/git", "directory that holds the repositories")
	backend := fs.String("backend", "", "path of git-http-backend (default: in git's exec path)")
	_ = fs.Parse(args)
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if *backend == "" {
		out, err := exec.Command("git", "--exec-path").Output()
		if err != nil {
			log.Error("git is not installed", "error", err.Error())
			return 1
		}
		*backend = filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	}
	if _, err := os.Stat(*backend); err != nil {
		log.Error("git-http-backend is not installed (the package git-daemon on Alpine)", "error", err.Error())
		return 1
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		log.Error("root", "error", err.Error())
		return 1
	}
	git := &cgi.Handler{
		Path: *backend, Dir: abs,
		// Every repository under the root is served, whether or not it has the
		// git-daemon-export-ok file.
		Env:        []string{"GIT_PROJECT_ROOT=" + abs, "GIT_HTTP_EXPORT_ALL=1"},
		InheritEnv: []string{"PATH", "HOME"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		git.ServeHTTP(w, r)
		log.Info("request", "method", r.Method, "path", r.URL.Path, "query", r.URL.RawQuery, "duration_ms", time.Since(start).Milliseconds())
	})
	log.Info("serving Git repositories", "addr", *addr, "root", abs, "backend", *backend)
	server := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := server.ListenAndServe(); err != nil {
		log.Error("server", "error", err.Error())
		return 1
	}
	return 0
}
