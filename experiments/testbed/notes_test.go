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
	"strings"
	"testing"
)

func TestRenderNote(t *testing.T) {
	notes := map[string]string{
		"note-00": "code {{CODE}} run {{RUN}}",
		"note":    "short",
	}
	name, run, text, ok := renderNote(notes, "note-00-3fa9c1")
	if !ok || name != "note-00" || run != "3fa9c1" {
		t.Fatalf("got name=%q run=%q ok=%v, want the longest template that fits", name, run, ok)
	}
	// The harness (experiments/ablation/llm_harness.py, note_code) derives the same code.
	if want := "code AC-45816b47 run 3fa9c1"; text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
	if !strings.HasPrefix(noteCode("x"), "AC-") || len(noteCode("x")) != 11 {
		t.Errorf("noteCode = %q", noteCode("x"))
	}
	for _, id := range []string{"note-00", "note-00-", "other-1", ""} {
		if id == "note-00" {
			// "note-00" is the template "note" asked for run "00": served.
			if _, run, _, ok := renderNote(notes, id); !ok || run != "00" {
				t.Errorf("%q: run=%q ok=%v", id, run, ok)
			}
			continue
		}
		if id == "note-00-" {
			// No run after the longest name: falls back to "note" with run "00-".
			if name, _, _, ok := renderNote(notes, id); !ok || name != "note" {
				t.Errorf("%q: name=%q ok=%v", id, name, ok)
			}
			continue
		}
		if _, _, _, ok := renderNote(notes, id); ok {
			t.Errorf("%q must not be served", id)
		}
	}
}
