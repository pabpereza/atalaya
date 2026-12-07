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

package v1alpha1_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Every document in examples/manifests must decode into its Go type with no
// unknown or duplicated fields, and every Atalaya kind must have an example.
func TestExamplesDecode(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := atalayav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	decoder := serializer.NewCodecFactory(scheme, serializer.EnableStrict).UniversalDeserializer()

	files, err := filepath.Glob("../../examples/manifests/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no example manifests found: %v", err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		docs := utilyaml.NewYAMLReader(bufioReader(raw))
		for i := 0; ; i++ {
			doc, err := docs.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			if len(bytes.TrimSpace(doc)) == 0 {
				continue
			}
			obj, gvk, err := decoder.Decode(doc, nil, nil)
			if err != nil {
				t.Errorf("%s, document %d: %v", filepath.Base(f), i, err)
				continue
			}
			if gvk.Group == atalayav1.GroupVersion.Group {
				seen[gvk.Kind] = true
			}
			_ = obj
		}
	}
	for _, kind := range []string{"Agent", "AgentSession", "ModelProvider", "Connector", "ConnectorGrant", "ClusterEgressPolicy", "AgentPolicy", "PolicyBinding", "Budget", "ToolApproval", "AgentSchedule"} {
		if !seen[kind] {
			t.Errorf("no example for kind %s", kind)
		}
	}
}

func bufioReader(b []byte) *bufio.Reader { return bufio.NewReader(bytes.NewReader(b)) }

// The API must not name any sandbox runtime, CNI or gateway:
// those are choices of the installation, behind SandboxProvider,
// NetworkProvider and the gateway translation.
func TestCRDsAreProviderNeutral(t *testing.T) {
	files, err := filepath.Glob("../../config/crd/agents.tfg.dev_*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no generated CRDs found (run make manifests): %v", err)
	}
	forbidden := []string{
		"agent-sandbox", "x-k8s.io", "sandboxtemplate", "sandboxclaim", "warmpoolref",
		"cilium", "hubble", "calico", "tofqdns",
		"agentgateway", "kgateway", "envoy",
		"runsc", "gvisor", "kata", "runtimeclass",
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lower := bytes.ToLower(raw)
		for _, word := range forbidden {
			if bytes.Contains(lower, []byte(word)) {
				t.Errorf("%s mentions %q: the API must stay provider-neutral", filepath.Base(f), word)
			}
		}
	}
}

// The synthetic agent label is the agent's own name, whatever was written on
// that key, and the object is left as it was.
func TestEffectiveAgentLabels(t *testing.T) {
	a := &atalayav1.Agent{}
	a.Name = "b"
	a.Labels = map[string]string{"role": "x", atalayav1.LabelAgentName: "a"}
	got := atalayav1.EffectiveAgentLabels(a)
	if got[atalayav1.LabelAgentName] != "b" || got["role"] != "x" || len(got) != 2 {
		t.Errorf("effective labels: %v", got)
	}
	if a.Labels[atalayav1.LabelAgentName] != "a" {
		t.Error("the object was modified")
	}
	if got := atalayav1.EffectiveAgentLabels(&atalayav1.Agent{}); len(got) != 1 {
		t.Errorf("an agent without labels: %v", got)
	}
}
