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
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/prometheus/client_golang/prometheus"
)

// Modes of Open.
const (
	// ModeLog keeps the trail in the process's output only.
	ModeLog = "log"
	// ModePostgres keeps it in PostgreSQL, with a copy in the output.
	ModePostgres = "postgres"
)

// DSNEnvVar is the environment variable with the DSN of the audit database.
// It comes from a Secret, never from a flag: command lines are visible.
const DSNEnvVar = "ATALAYA_AUDIT_DSN"

// TestDSNEnvVar names the variable with the DSN of a PostgreSQL the tests may
// use, as a role that can create databases (the owner of the lab's
// database). `make test-postgres` sets it against the lab. Without it the
// tests that need a database are skipped: what they check is the database.
const TestDSNEnvVar = "ATALAYA_TEST_POSTGRES_DSN"

// Open builds the audit trail of a component.
//
// In ModePostgres every record must reach the database: the returned sink
// fails when it does not, and whoever asked for the record denies. A
// database that is not configured, or whose DSN is unusable, is no reason
// not to start: the sink then fails every record (Unavailable), which is the
// same answer, and the error says why. out receives a copy of each record as
// a JSON line, for whoever collects the process's output (telemetry).
func Open(ctx context.Context, mode, source string, out io.Writer, reg prometheus.Registerer) (Sink, *Postgres, error) {
	log := NewJSONLog(out)
	switch mode {
	case ModeLog:
		return log, nil, nil
	case ModePostgres:
		// Failed writes are counted whatever the reason, a trail that could
		// not be opened included.
		count := func(s Sink) Sink {
			if reg == nil {
				return s
			}
			return Counted(s, reg, source)
		}
		dsn := os.Getenv(DSNEnvVar)
		if dsn == "" {
			err := fmt.Errorf("the audit trail is set to %s but %s is empty: every action that needs a record will be denied", ModePostgres, DSNEnvVar)
			return Tee(count(Unavailable{Err: err}), log), nil, err
		}
		db, err := OpenPostgres(ctx, dsn, source)
		if err != nil {
			return Tee(count(Unavailable{Err: err}), log), nil, err
		}
		if reg != nil {
			db.WriteDuration = NewWriteDuration(reg, source)
		}
		return Tee(count(db), log), db, nil
	}
	err := fmt.Errorf("unknown audit mode %q (want %q or %q)", mode, ModeLog, ModePostgres)
	return Unavailable{Err: err}, nil, err
}

// ErrUnavailable marks the failure of a trail that could not be opened.
var ErrUnavailable = errors.New("audit trail unavailable")
