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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ConnectorType is the kind of service behind a connector.
// +kubebuilder:validation:Enum=mcp;ssh;http
type ConnectorType string

const (
	// ConnectorMCP is a remote MCP server.
	ConnectorMCP ConnectorType = "mcp"
	// ConnectorSSH runs allow-listed commands over SSH, exposed to the agent
	// as the MCP tool "exec".
	ConnectorSSH ConnectorType = "ssh"
	// ConnectorHTTP is a REST API called through the gateway.
	ConnectorHTTP ConnectorType = "http"
)

// CredentialInjectionType is how the gateway adds a credential to a request.
// +kubebuilder:validation:Enum=bearer;basic;header;query
type CredentialInjectionType string

const (
	// InjectBearer sends "Authorization: Bearer <secret>".
	InjectBearer CredentialInjectionType = "bearer"
	// InjectBasic sends "Authorization: Basic <secret>"; the secret holds "user:password".
	InjectBasic CredentialInjectionType = "basic"
	// InjectHeader sends the secret in the header called Name.
	InjectHeader CredentialInjectionType = "header"
	// InjectQuery sends the secret in the query parameter called Name.
	InjectQuery CredentialInjectionType = "query"
)

// CredentialInjection is the credential of an upstream service and how the
// gateway adds it to each call. The agent never sees it.
// +kubebuilder:validation:XValidation:rule="(self.type in ['header', 'query']) == has(self.name)",message="name is required for, and only valid with, the header and query types"
type CredentialInjection struct {
	// +kubebuilder:default=bearer
	// +optional
	Type CredentialInjectionType `json:"type,omitempty"`

	// Name of the header or query parameter.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]+$`
	// +optional
	Name string `json:"name,omitempty"`

	SecretRef SecretRef `json:"secretRef"`
}

// MCPConnector is a remote MCP server (streamable HTTP).
type MCPConnector struct {
	// URL of the MCP endpoint.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	URL string `json:"url"`

	// Auth is omitted for servers that need no credential.
	// +optional
	Auth *CredentialInjection `json:"auth,omitempty"`
}

// SSHAuth issues a short-lived client certificate for each execution.
type SSHAuth struct {
	// SecretRef is the SSH certificate authority (signing role) in the secret store.
	SecretRef SecretRef `json:"secretRef"`

	// Principal written in the certificate. What the principal may do on the
	// hosts is what makes the connector read-only, not the command list.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	Principal string `json:"principal"`

	// TTL of each certificate.
	// +kubebuilder:default="5m"
	// +optional
	TTL *metav1.Duration `json:"ttl,omitempty"`
}

// SSHFlag is a flag the caller may pass to a command.
type SSHFlag struct {
	// Flag exactly as written on the command line ("-u", "--since").
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^--?[A-Za-z0-9][A-Za-z0-9-]*$`
	Flag string `json:"flag"`

	// Value is a regular expression (RE2, anchored by the connector) that the
	// flag's value must match. Without it the flag takes no value.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Value string `json:"value,omitempty"`
}

// SSHCommand allows one binary, either with a fixed argument list or with
// flags allowed one by one. With neither, the binary runs without arguments.
// Commands run without a shell and without a TTY.
// +kubebuilder:validation:XValidation:rule="!(has(self.args) && has(self.allowedFlags))",message="args and allowedFlags are mutually exclusive"
// +kubebuilder:validation:XValidation:rule="!has(self.params) || has(self.args)",message="params are only valid with args"
type SSHCommand struct {
	// Binary name or absolute path on the host.
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_./-]+$`
	Binary string `json:"binary"`

	// Args is the fixed argument vector. An argument written as "{name}" is
	// a parameter the caller fills in, validated by Params.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=256
	// +listType=atomic
	// +optional
	Args []string `json:"args,omitempty"`

	// Params maps each parameter name to the regular expression (RE2,
	// anchored by the connector) its value must match.
	// +kubebuilder:validation:MaxProperties=16
	// +optional
	Params map[string]string `json:"params,omitempty"`

	// AllowedFlags are the only flags the caller may use; positional
	// arguments are refused.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=flag
	// +optional
	AllowedFlags []SSHFlag `json:"allowedFlags,omitempty"`
}

// SSHConnector runs allow-listed commands on a set of hosts.
type SSHConnector struct {
	// Hosts the connector may reach, by name or IP address.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9]([A-Za-z0-9.:-]*[A-Za-z0-9])?$`
	// +listType=set
	Hosts []string `json:"hosts"`

	// +kubebuilder:default=22
	// +optional
	Port Port `json:"port,omitempty"`

	// User to log in as.
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z_][a-z0-9_-]*$`
	User string `json:"user"`

	Auth SSHAuth `json:"auth"`

	// KnownHosts are the host public keys, in known_hosts format. Without
	// them the connector refuses to connect.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=128
	// +kubebuilder:validation:items:MaxLength=1024
	// +listType=set
	KnownHosts []string `json:"knownHosts"`

	// Commands is the allow-list. Anything else is refused.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +listType=atomic
	Commands []SSHCommand `json:"commands"`

	// Env is the fixed environment of every execution (for example PAGER=cat).
	// +kubebuilder:validation:MaxProperties=16
	// +optional
	Env map[string]string `json:"env,omitempty"`
}

// HTTPMethod is an HTTP request method.
// +kubebuilder:validation:Enum=GET;HEAD;POST;PUT;PATCH;DELETE
type HTTPMethod string

// HTTPOperation describes one call of the API so that it can be offered to
// the agent as a named tool.
type HTTPOperation struct {
	// Name of the tool.
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]+$`
	Name string `json:"name"`

	Method HTTPMethod `json:"method"`

	// Path under the base URL; "{name}" segments are parameters.
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^/[^\s]*$`
	Path string `json:"path"`

	// +kubebuilder:validation:MaxLength=512
	// +optional
	Description string `json:"description,omitempty"`
}

// HTTPConnector is a REST API. The gateway adds the credential and the
// grants decide which methods and paths each agent may call.
type HTTPConnector struct {
	// BaseURL of the API; requests cannot leave it.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^\s?#]+$`
	BaseURL string `json:"baseURL"`

	// Auth is omitted for APIs that need no credential.
	// +optional
	Auth *CredentialInjection `json:"auth,omitempty"`

	// Operations optionally name individual calls as tools.
	// +kubebuilder:validation:MaxItems=128
	// +listType=map
	// +listMapKey=name
	// +optional
	Operations []HTTPOperation `json:"operations,omitempty"`
}

// ConnectorSpec says which service the connector reaches and with which
// credential. Who may use it is decided by ConnectorGrants.
// +kubebuilder:validation:XValidation:rule="self.type == oldSelf.type",message="type is immutable"
// +kubebuilder:validation:XValidation:rule="(self.type == 'mcp') == has(self.mcp)",message="mcp must be set if and only if type is mcp"
// +kubebuilder:validation:XValidation:rule="(self.type == 'ssh') == has(self.ssh)",message="ssh must be set if and only if type is ssh"
// +kubebuilder:validation:XValidation:rule="(self.type == 'http') == has(self.http)",message="http must be set if and only if type is http"
type ConnectorSpec struct {
	Type ConnectorType `json:"type"`

	// +kubebuilder:validation:MaxLength=512
	// +optional
	Description string `json:"description,omitempty"`

	// +optional
	MCP *MCPConnector `json:"mcp,omitempty"`
	// +optional
	SSH *SSHConnector `json:"ssh,omitempty"`
	// +optional
	HTTP *HTTPConnector `json:"http,omitempty"`
}

// ConnectorStatus is the observed state of a Connector.
type ConnectorStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Connector is an external service agents can use through the gateways.
type Connector struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ConnectorSpec   `json:"spec"`
	Status ConnectorStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ConnectorList is a list of Connectors.
type ConnectorList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Connector `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Connector{}, &ConnectorList{})
}
