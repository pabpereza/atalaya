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

	"github.com/prometheus/client_golang/prometheus"
)

// Counted counts the records that next could not write, by source, in the
// counter atalaya_audit_write_failures_total. Every failed record is a
// decision that was denied, or an answer that was withheld, because the
// trail was not there: the platform's alerts watch this counter.
// The counter is published at zero from the start, so that a rate over it
// exists before the first failure.
func Counted(next Sink, reg prometheus.Registerer, source string) Sink {
	failures := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "atalaya_audit_write_failures_total", Help: "Audit events that could not be written to the audit trail. Whatever needed the record was denied.",
	}, []string{"source"})
	reg.MustRegister(failures)
	return counted{next: next, failures: failures.WithLabelValues(source)}
}

type counted struct {
	next     Sink
	failures prometheus.Counter
}

func (c counted) Record(ctx context.Context, e Event) error {
	err := c.next.Record(ctx, e)
	if err != nil {
		c.failures.Inc()
	}
	return err
}
