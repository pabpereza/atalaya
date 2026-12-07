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

package agentsandbox

import (
	"reflect"
	"strings"
	"testing"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func TestParseRuntimeClasses(t *testing.T) {
	type classes = map[atalayav1.IsolationLevel]string
	for flag, want := range map[string]classes{
		// Nothing, or nothing but separators, is the built-in mapping.
		"":    DefaultRuntimeClasses(),
		" , ": DefaultRuntimeClasses(),
		// The whole mapping, as the flag's help writes it.
		"container=,userspace-kernel=gvisor,microvm=kata": {
			atalayav1.IsolationContainer: "", atalayav1.IsolationUserspaceKernel: "gvisor", atalayav1.IsolationMicroVM: "kata"},
		// Only what differs: the other levels keep their class.
		"microvm=kata-qemu": {
			atalayav1.IsolationContainer: "", atalayav1.IsolationUserspaceKernel: "gvisor", atalayav1.IsolationMicroVM: "kata-qemu"},
		// A class for the plain containers, and the spaces a shell or a
		// values file may leave.
		" container = runc , userspace-kernel= runsc ": {
			atalayav1.IsolationContainer: "runc", atalayav1.IsolationUserspaceKernel: "runsc", atalayav1.IsolationMicroVM: "kata"},
		// What the chart's helper renders (sorted by level).
		"container=,userspace-kernel=gvisor": DefaultRuntimeClasses(),
	} {
		got, err := ParseRuntimeClasses(flag)
		if err != nil {
			t.Errorf("%q: %v", flag, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %v, want %v", flag, got, want)
		}
	}

	for flag, want := range map[string]string{
		"gvisor":                         "not level=class",
		"sandboxed=gvisor":               "unknown isolation level",
		"microvm=kata,microvm=kata-qemu": "listed twice",
		"userspace-kernel=Not A Class":   "not a RuntimeClass name",
		// A stronger level without a class would silently run on the default
		// runtime: an agent that asks for gVisor must get it or nothing.
		"userspace-kernel=":                    "needs a RuntimeClass",
		" container = runc , microvm= ":        "needs a RuntimeClass",
		"container=,userspace-kernel=gvisor;x": "not a RuntimeClass name",
	} {
		if got, err := ParseRuntimeClasses(flag); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, %v; want an error with %q", flag, got, err, want)
		}
	}

	// The result is the caller's: changing it does not change the defaults.
	got, _ := ParseRuntimeClasses("")
	got[atalayav1.IsolationMicroVM] = "changed"
	if DefaultRuntimeClasses()[atalayav1.IsolationMicroVM] != "kata" {
		t.Error("the parsed mapping shares its map with the defaults")
	}
}
