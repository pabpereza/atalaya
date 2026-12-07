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

package audit

import (
	"strings"
	"testing"
	"time"
)

// Each writer of the trail has a pool of its own: its size is the default,
// or what the installation says in the DSN, so that the database can be
// sized for the sum of them.
func TestPoolSize(t *testing.T) {
	for dsn, want := range map[string]int32{
		"postgres://app:secret@db.example:5432/atalaya?sslmode=disable":                  DefaultPoolSize,
		"postgres://app:secret@db.example:5432/atalaya?sslmode=disable&pool_max_conns=3": 3,
		"host=db.example user=app password=secret dbname=atalaya":                        DefaultPoolSize,
		"host=db.example user=app password=secret dbname=atalaya pool_max_conns=12":      12,
	} {
		cfg, err := poolConfig(dsn)
		if err != nil {
			t.Fatalf("%s: %v", strings.ReplaceAll(dsn, "secret", "***"), err)
		}
		if cfg.MaxConns != want {
			t.Errorf("pool of %d connections, want %d (%s)", cfg.MaxConns, want, strings.ReplaceAll(dsn, "secret", "***"))
		}
		if cfg.MaxConnIdleTime != 5*time.Minute {
			t.Errorf("idle connections are kept for %s", cfg.MaxConnIdleTime)
		}
	}
	// A DSN that cannot be parsed is reported without quoting it: it holds a password.
	if _, err := poolConfig("postgres://app:secret@db.example:port/atalaya"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("error of a bad DSN: %v", err)
	}
}
