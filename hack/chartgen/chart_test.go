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
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const (
	configDir = "../../config"
	chartDir  = "../../charts/agent-platform"
)

// The chart in the repository is what config/ generates today. This is the
// test that fails when a manifest changes and `make chart` was not run.
func TestChartIsUpToDate(t *testing.T) {
	want, err := Generate(configDir)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := Stale(chartDir, want)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) > 0 {
		t.Fatalf("the chart is not what config/ generates. Run `make chart` and commit the result:\n  %s", strings.Join(stale, "\n  "))
	}
}

// objects parses a stream of YAML documents into objects, by identity.
func objects(t *testing.T, stream []byte) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, doc := range regexp.MustCompile(`(?m)^---[ \t]*$`).Split(string(stream), -1) {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatalf("parsing a rendered document: %v\n%s", err, doc)
		}
		if len(obj) == 0 {
			continue
		}
		meta, _ := obj["metadata"].(map[string]any)
		id := strings.Join([]string{str(obj["apiVersion"]), str(obj["kind"]), str(meta["namespace"]), str(meta["name"])}, "/")
		if _, twice := out[id]; twice {
			t.Fatalf("%s is rendered twice", id)
		}
		out[id] = obj
	}
	return out
}

func str(v any) string { s, _ := v.(string); return s }

func tool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not installed, and in CI this test must run", name)
		}
		t.Skipf("%s is not installed: the chart is not compared with Kustomize here (CI does it)", name)
	}
}

func output(t *testing.T, name string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, stderr.String())
	}
	return out
}

func helmTemplate(t *testing.T, sets ...string) map[string]map[string]any {
	t.Helper()
	args := []string{"template", "atalaya", chartDir, "--namespace", platformNamespace, "--include-crds"}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	return objects(t, output(t, "helm", args...))
}

func kustomize(t *testing.T, dir string) map[string]map[string]any {
	t.Helper()
	return objects(t, output(t, "kubectl", "kustomize", configDir+"/"+dir))
}

// same fails with the first differences between what Helm and Kustomize render.
func same(t *testing.T, what string, helm, kust map[string]map[string]any) {
	t.Helper()
	var problems []string
	for id, want := range kust {
		got, ok := helm[id]
		switch {
		case !ok:
			problems = append(problems, "missing from the chart: "+id)
		case !reflect.DeepEqual(got, want):
			a, _ := json.MarshalIndent(got, "", " ")
			b, _ := json.MarshalIndent(want, "", " ")
			problems = append(problems, "differs: "+id+"\n"+firstDifference(string(a), string(b)))
		}
	}
	for id := range helm {
		if _, ok := kust[id]; !ok {
			problems = append(problems, "only in the chart: "+id)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("%s: the chart and Kustomize render different things (%d objects compared):\n%s", what, len(kust), strings.Join(problems, "\n"))
	}
	if len(kust) < 40 {
		t.Errorf("%s: only %d objects were compared; something rendered next to nothing", what, len(kust))
	}
}

func firstDifference(helm, kust string) string {
	a, b := strings.Split(helm, "\n"), strings.Split(kust, "\n")
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return "    chart:     " + strings.TrimSpace(a[i]) + "\n    kustomize: " + strings.TrimSpace(b[i])
		}
	}
	return "    (one is a prefix of the other)"
}

// With its defaults the chart installs what `kubectl apply -k config/default`
// installs, object by object and field by field; and each value that stands
// for another Kustomize directory renders that directory.
func TestChartRendersWhatKustomizeDoes(t *testing.T) {
	tool(t, "helm")
	tool(t, "kubectl")
	same(t, "defaults / config/default", helmTemplate(t, "createNamespace=true"), kustomize(t, "default"))
	same(t, "network.provider=cilium / config/network-cilium", helmTemplate(t, "createNamespace=true", "network.provider=cilium"), kustomize(t, "network-cilium"))

	// Each optional part of config/default, turned off in the chart, takes away exactly
	// what Kustomize adds for it. The package mirror: config/package-mirror.
	defaults := helmTemplate(t, "createNamespace=true")
	without := helmTemplate(t, "createNamespace=true", "packageMirror.enabled=false")
	mirror := kustomize(t, "package-mirror")
	for id, want := range mirror {
		if !reflect.DeepEqual(defaults[id], want) {
			t.Errorf("package mirror: %s differs between the chart and config/package-mirror", id)
		}
		if _, still := without[id]; still {
			t.Errorf("package mirror: %s is rendered with packageMirror.enabled=false", id)
		}
	}
	if len(defaults)-len(without) != len(mirror) || len(mirror) < 6 {
		t.Errorf("package mirror: the chart adds %d objects, config/package-mirror has %d", len(defaults)-len(without), len(mirror))
	}

	// The connectors' audit trail: config/components/connectors-audit-postgres adds one
	// argument and one variable to each connector, and audit.connectors=log removes them.
	logged := helmTemplate(t, "createNamespace=true", "audit.connectors=log")
	if len(logged) != len(defaults) {
		t.Errorf("audit.connectors=log changes the number of objects: %d, %d by default", len(logged), len(defaults))
	}
	for id, obj := range defaults {
		connector := strings.HasSuffix(id, "/atalaya-ssh-connector") || strings.HasSuffix(id, "/atalaya-http-connector")
		raw, _ := json.Marshal(obj)
		other, _ := json.Marshal(logged[id])
		isDeployment := strings.HasPrefix(id, "apps/v1/Deployment/")
		switch {
		case connector && isDeployment:
			if !strings.Contains(string(raw), `"--audit=postgres"`) || !strings.Contains(string(raw), `"ATALAYA_AUDIT_DSN"`) {
				t.Errorf("%s: by default the connector does not keep its trail in PostgreSQL", id)
			}
			if strings.Contains(string(other), "--audit=") || strings.Contains(string(other), "ATALAYA_AUDIT_DSN") {
				t.Errorf("%s: with audit.connectors=log the connector still has the database's settings", id)
			}
		case string(raw) != string(other):
			t.Errorf("%s changes with audit.connectors=log", id)
		}
	}
}

func TestChartValues(t *testing.T) {
	tool(t, "helm")
	// Without createNamespace the chart does not own the namespace.
	plain := helmTemplate(t)
	if _, has := plain["v1/Namespace//"+platformNamespace]; has {
		t.Error("the namespace is rendered without createNamespace")
	}
	// Whatever the values, the chart creates no Secret.
	for _, sets := range [][]string{nil, {"network.provider=cilium", "audit.connectors=log", "packageMirror.enabled=false", "createNamespace=true"}} {
		for id := range helmTemplate(t, sets...) {
			if strings.HasPrefix(id, "v1/Secret/") {
				t.Errorf("the chart renders a Secret: %s", id)
			}
		}
	}
	// Another namespace, registry and tag reach every object that names them.
	args := []string{"template", "atalaya", chartDir, "--namespace", "agents", "--set", "image.registry=ghcr.io/example/atalaya,image.tag=v1.2.3,createNamespace=true," +
		"audit.dsnSecret.name=my-dsn,secretStore.openbao.address=https://bao.example:8200,isolation.runtimeClasses.userspace-kernel=gvisor,isolation.runtimeClasses.container=,bff.geo.origin=40.42\\,-3.70\\,lab," +
		"bff.geo.database.volume.persistentVolumeClaim.claimName=geo,bff.geo.database.file=city.mmdb,network.provider=cilium,network.hubble.relay=relay.example:4245"}
	text := string(output(t, "helm", args...))
	for _, want := range []string{
		"image: ghcr.io/example/atalaya/operator:v1.2.3", "image: ghcr.io/example/atalaya/pdp:v1.2.3", "image: ghcr.io/example/atalaya/bff:v1.2.3",
		"name: my-dsn", "--openbao-address=https://bao.example:8200", "system:serviceaccount:agents:atalaya-bff",
		"--runtime-classes=container=,userspace-kernel=gvisor", "--geo-origin=40.42,-3.70,lab", "--geo-database=/var/lib/atalaya/geo/city.mmdb",
		"claimName: geo", "--network-source=hubble", "--hubble-relay=relay.example:4245", "--network-provider=cilium",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the rendered chart lacks %q", want)
		}
	}
	for _, gone := range []string{platformNamespace, "atalaya.local/", ":dev\n", "atalaya-audit-db"} {
		if strings.Contains(text, gone) {
			t.Errorf("the rendered chart still has %q after the values that replace it", gone)
		}
	}
	// A database volume without the file's name is a mistake the chart reports.
	bad := exec.Command("helm", "template", "atalaya", chartDir, "--set", "bff.geo.database.volume.emptyDir.medium=Memory")
	if out, err := bad.CombinedOutput(); err == nil || !strings.Contains(string(out), "bff.geo.database.file") {
		t.Errorf("a geolocation volume without a file was accepted: %s", out)
	}
	// Optional components can be left out, and then nothing of them is rendered.
	off := helmTemplate(t, "egressProxy.enabled=false", "bff.enabled=false", "connectors.ssh.enabled=false", "connectors.http.enabled=false", "secretSync.enabled=false", "admission.enabled=false", "packageMirror.enabled=false")
	for id := range off {
		for _, name := range []string{"egress-proxy", "atalaya-bff", "ssh-connector", "http-connector", "secret-sync", "ValidatingAdmissionPolic", "package-mirror"} {
			if strings.Contains(id, name) {
				t.Errorf("%s is rendered with its component turned off", id)
			}
		}
	}
}

// The values file holds no secret, and nothing that looks like one.
func TestDefaultValuesHoldNoSecret(t *testing.T) {
	raw, err := os.ReadFile(chartDir + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	suspicious := regexp.MustCompile(`(?i)(password|passwd|token|apikey|api_key|credential|private)`)
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				walk(path+"."+k, child)
			}
		case string:
			// A key may name a Secret (dsnSecret.name); it may not hold one.
			if suspicious.MatchString(path) && v != "" {
				t.Errorf("values%s looks like a secret with a default value", path)
			}
			if strings.Contains(v, "://") && strings.Contains(v, "@") {
				t.Errorf("values%s holds a URL with credentials", path)
			}
		}
	}
	walk("", values)
}

func TestHelmLint(t *testing.T) {
	tool(t, "helm")
	out, err := exec.Command("helm", "lint", "--strict", chartDir).CombinedOutput()
	if err != nil {
		t.Fatalf("helm lint: %v\n%s", err, out)
	}
	for _, sets := range []string{"network.provider=cilium,audit.connectors=log,packageMirror.enabled=false,createNamespace=true"} {
		if out, err := exec.Command("helm", "lint", "--strict", chartDir, "--set", sets).CombinedOutput(); err != nil {
			t.Fatalf("helm lint --set %s: %v\n%s", sets, err, out)
		}
	}
}

// chartgen refuses what it does not understand instead of generating a chart without it.
func TestGeneratorRefusesWhatItDoesNotKnow(t *testing.T) {
	copyTree := func(t *testing.T) string {
		t.Helper()
		dst := t.TempDir()
		if out, err := exec.Command("cp", "-R", configDir+"/.", dst).CombinedOutput(); err != nil {
			t.Fatalf("copying config/: %v %s", err, out)
		}
		return dst
	}
	edit := func(t *testing.T, path string, change func(string) string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(change(string(raw))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]struct {
		file   string
		change func(string) string
		want   string
	}{
		"a flag the chart turns into a value disappears": {"manager/manager.yaml",
			func(s string) string {
				return strings.Replace(s, "--network-provider=standard", "--network=standard", 1)
			}, `"network provider"`},
		"the place of an insertion disappears": {"connectors/ssh-connector.yaml",
			func(s string) string {
				return strings.Replace(s, "--max-output-bytes=65536", "--max-output-bytes=1024", 1)
			}, "ssh connector: audit argument"},
		"a new directory in config/default": {"default/kustomization.yaml",
			func(s string) string {
				return strings.Replace(s, "- ../package-mirror\n", "- ../package-mirror\n- ../something-new\n", 1)
			}, "config/something-new"},
		"a new Kustomize component in config/default": {"default/kustomization.yaml",
			func(s string) string { return s + "- ../components/something-new\n" }, "takes the components"},
		"config/default without the connectors' audit component": {"default/kustomization.yaml",
			func(s string) string {
				return strings.Replace(s, "- ../components/connectors-audit-postgres\n", "", 1)
			}, "takes the components"},
		"a new connector manifest": {"connectors/kustomization.yaml",
			func(s string) string { return s + "- grpc-connector.yaml\n" }, "grpc-connector.yaml"},
		"a kustomization that patches": {"pdp/kustomization.yaml",
			func(s string) string { return s + "patches: []\n" }, `"patches"`},
	}
	for name, c := range cases {
		dir := copyTree(t)
		edit(t, dir+"/"+c.file, c.change)
		if _, err := Generate(dir); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// And an unrelated change (a new flag, a new object) needs nothing from chartgen.
	dir := copyTree(t)
	edit(t, dir+"/pdp/pdp.yaml", func(s string) string {
		return strings.Replace(s, "- --max-approval-wait=25m", "- --max-approval-wait=25m\n        - --a-new-flag=1", 1) + "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: extra\n  namespace: atalaya-system\n"
	})
	files, err := Generate(dir)
	if err != nil || !strings.Contains(files["templates/pdp.yaml"], "--a-new-flag=1") || !strings.Contains(files["templates/pdp.yaml"], "name: extra\n  namespace: {{ .Release.Namespace }}") {
		t.Errorf("an unrelated change did not reach the chart: %v", err)
	}
}
