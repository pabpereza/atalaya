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

// Command measure creates AgentSessions one after another and reports how long
// each takes to reach the Working phase, as seen by a client watching the API.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func main() {
	agent := flag.String("agent", "warm-agent", "agent to start sessions for")
	ns := flag.String("namespace", "team-sre", "namespace")
	n := flag.Int("n", 3, "number of sessions, created sequentially")
	gap := flag.Duration("gap", 0, "pause between sessions")
	flag.Parse()

	scheme := runtime.NewScheme()
	if err := atalayav1.AddToScheme(scheme); err != nil {
		log.Fatal(err)
	}
	c, err := client.NewWithWatch(ctrl.GetConfigOrDie(), client.Options{Scheme: scheme})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < *n; i++ {
		s := &atalayav1.AgentSession{
			ObjectMeta: metav1.ObjectMeta{GenerateName: *agent + "-s-", Namespace: *ns},
			Spec:       atalayav1.AgentSessionSpec{Agent: *agent},
		}
		start := time.Now()
		if err := c.Create(ctx, s); err != nil {
			log.Fatal(err)
		}
		w, err := c.Watch(ctx, &atalayav1.AgentSessionList{}, client.InNamespace(*ns), client.MatchingFields{"metadata.name": s.Name})
		if err != nil {
			log.Fatal(err)
		}
		deadline := time.After(3 * time.Minute)
	wait:
		for {
			select {
			case ev := <-w.ResultChan():
				if ev.Type == watch.Error {
					continue
				}
				if got, ok := ev.Object.(*atalayav1.AgentSession); ok && got.Status.Phase == atalayav1.SessionWorking {
					fmt.Printf("RESULT agent=%s session=%s sandbox=%s working_after=%s\n", *agent, got.Name, got.Status.Sandbox, time.Since(start).Round(time.Millisecond))
					break wait
				}
			case <-deadline:
				fmt.Printf("RESULT agent=%s session=%s TIMEOUT\n", *agent, s.Name)
				break wait
			}
		}
		w.Stop()
		time.Sleep(*gap)
	}
}
