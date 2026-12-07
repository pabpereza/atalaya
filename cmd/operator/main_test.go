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

import "testing"

func TestControllerConfig(t *testing.T) {
	for _, n := range []int{1, defaultMaxConcurrentReconciles, 16} {
		c, err := controllerConfig(n)
		if err != nil {
			t.Fatalf("%d workers: %v", n, err)
		}
		if c.MaxConcurrentReconciles != n {
			t.Errorf("%d workers asked, the controllers get %d", n, c.MaxConcurrentReconciles)
		}
	}
	for _, n := range []int{0, -1} {
		if _, err := controllerConfig(n); err == nil {
			t.Errorf("%d workers was accepted: the controllers would reconcile nothing, or default silently", n)
		}
	}
	if defaultMaxConcurrentReconciles < 2 {
		t.Error("the default is one worker: sessions wait in the queue under a burst (experiments/scale)")
	}
}
