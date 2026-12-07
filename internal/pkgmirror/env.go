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

package pkgmirror

import (
	"net"
	"net/url"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// ComponentLabelValue is the value of the label atalaya.dev/component on
// the mirror's pods: what the NetworkPolicy of a sandbox selects to let it
// reach the mirror.
const ComponentLabelValue = "package-mirror"

// Port the mirror listens on.
const Port = 8080

// SandboxEnv is the environment that points the package managers of a
// sandbox at the mirror. base is the mirror's address as the sandbox
// reaches it, by IP ("http://10.43.0.9:8080"): sandboxes have no DNS with
// the standard network provider.
//
// The network provider adds these to the sandbox (and the mirror's address
// to NO_PROXY, since it is called directly and not through the egress
// proxy). None of them is a secret. They only make the default work: an
// agent that names another registry is stopped by the network, not by these.
func SandboxEnv(base string) []corev1.EnvVar {
	base = strings.TrimSuffix(base, "/")
	npm, pypi := base+"/npm/", base+"/pypi/simple/"
	host := base
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		host = u.Host
	}
	// pip's --trusted-host takes "host" or "host:port"; yarn's whitelist, a host name.
	hostname := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	}
	return []corev1.EnvVar{
		// npm and pnpm (both cases: npm lower-cases the name, some tools do not).
		{Name: "NPM_CONFIG_REGISTRY", Value: npm},
		{Name: "npm_config_registry", Value: npm},
		// Yarn 2+ has its own setting, and refuses plain HTTP unless the host is listed.
		{Name: "YARN_NPM_REGISTRY_SERVER", Value: strings.TrimSuffix(npm, "/")},
		{Name: "YARN_UNSAFE_HTTP_WHITELIST", Value: hostname},
		{Name: "BUN_CONFIG_REGISTRY", Value: npm},
		// pip. The mirror is plain HTTP inside the cluster, which pip wants acknowledged.
		{Name: "PIP_INDEX_URL", Value: pypi},
		{Name: "PIP_TRUSTED_HOST", Value: host},
		// pip's own "is there a newer pip" question goes to pypi.org, which is closed.
		{Name: "PIP_DISABLE_PIP_VERSION_CHECK", Value: "1"},
		// uv: the current name of the setting, and the one before it.
		{Name: "UV_DEFAULT_INDEX", Value: pypi},
		{Name: "UV_INDEX_URL", Value: pypi},
		{Name: "UV_INSECURE_HOST", Value: host},
	}
}
