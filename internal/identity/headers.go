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

package identity

// Headers the decision service has the gateway put on a call it lets through
// to a platform connector (the SSH and HTTP connectors): who the call is
// from, as resolved from the verified token. The gateway overwrites whatever
// the agent sent under these names, and the connectors only listen to the
// gateway, so they are the platform's word, not the agent's. On calls to
// remote MCP servers the gateway removes them instead.
const (
	HeaderNamespace = "X-Atalaya-Namespace"
	HeaderPod       = "X-Atalaya-Pod"
	HeaderAgent     = "X-Atalaya-Agent"
	HeaderSession   = "X-Atalaya-Session"
	// HeaderPolicy is the rule that allowed the call ("<grant>/<rule>").
	HeaderPolicy = "X-Atalaya-Policy-Id"
)
