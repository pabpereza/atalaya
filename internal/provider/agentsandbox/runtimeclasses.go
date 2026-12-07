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
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// ParseRuntimeClasses reads the operator's --runtime-classes flag: the
// RuntimeClass of each isolation level of the API, as
// "level=class,level=class", for clusters that name their RuntimeClasses
// differently ("container=,userspace-kernel=gvisor,microvm=kata-qemu"). An
// empty class means the cluster's default runtime, and only the "container"
// level may have it: an empty class for a stronger level would give an agent
// that asks for gVisor or a microVM the default runtime without a word. A
// level that is not listed keeps the class of DefaultRuntimeClasses; an
// empty flag is that mapping. An unknown level, a repeated one, a stronger
// level without a class or a name that cannot be a RuntimeClass is an error:
// the operator must not start with half a mapping, or with a weaker one than
// the API promises.
func ParseRuntimeClasses(flag string) (map[atalayav1.IsolationLevel]string, error) {
	classes := DefaultRuntimeClasses()
	seen := map[atalayav1.IsolationLevel]bool{}
	for _, pair := range strings.Split(flag, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		level, class, found := strings.Cut(pair, "=")
		if !found {
			return nil, fmt.Errorf("runtime classes: %q is not level=class", pair)
		}
		l := atalayav1.IsolationLevel(strings.TrimSpace(level))
		class = strings.TrimSpace(class)
		if _, known := classes[l]; !known {
			return nil, fmt.Errorf("runtime classes: unknown isolation level %q (the levels are %s, %s and %s)", level,
				atalayav1.IsolationContainer, atalayav1.IsolationUserspaceKernel, atalayav1.IsolationMicroVM)
		}
		if seen[l] {
			return nil, fmt.Errorf("runtime classes: the level %q is listed twice", l)
		}
		seen[l] = true
		if class == "" && l != atalayav1.IsolationContainer {
			return nil, fmt.Errorf("runtime classes: the level %q needs a RuntimeClass: without one its agents would run on the cluster's default runtime, "+
				"which is what the level %q is for (name the RuntimeClass, even if it is the cluster's default)", l, atalayav1.IsolationContainer)
		}
		if class != "" {
			if problems := validation.IsDNS1123Subdomain(class); len(problems) > 0 {
				return nil, fmt.Errorf("runtime classes: %q is not a RuntimeClass name: %s", class, strings.Join(problems, "; "))
			}
		}
		classes[l] = class
	}
	return classes, nil
}
