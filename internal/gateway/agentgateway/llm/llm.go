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

// Package llm is the decision service's side of what agentgateway asks it
// about model calls. Two protocols, both configured by the operator on the
// route of each ModelProvider:
//
//   - before a call, an HTTP authorization request (agentgateway's extAuth)
//     with the claims of the caller's verified token in headers and the body
//     of the call, which names the model: the decision service allows or
//     refuses it (session, model, budget);
//   - after a call, a rate-limit request (Envoy's RateLimitService, which
//     agentgateway speaks for limits counted in tokens) whose cost is the
//     tokens the provider reported: the decision service adds them to the
//     budgets. It never answers "over limit": refusing is the first protocol's job.
//
// rls.proto holds the few messages of Envoy's protocol that are needed; the
// *.pb.go files are generated from it (make proto).
package llm

// AuthorizePath is where the gateway sends authorization requests.
const AuthorizePath = "/v1/model/authorize"

// Headers the gateway is configured to add to authorization requests: the
// provider of the route and the claims of the caller's verified token.
const (
	HeaderProvider       = "x-atalaya-provider"
	HeaderNamespace      = "x-atalaya-namespace"
	HeaderPod            = "x-atalaya-pod"
	HeaderPodUID         = "x-atalaya-pod-uid"
	HeaderServiceAccount = "x-atalaya-service-account"
)

// Domain of the usage reports, and the entries of their descriptors.
const (
	Domain = "atalaya-model-usage"

	EntryDirection = "direction"
	EntryProvider  = "provider"
	EntryNamespace = "namespace"
	EntryPod       = "pod"
	EntryPodUID    = "podUID"
	EntryModel     = "model"

	DirectionInput  = "input"
	DirectionOutput = "output"
)
