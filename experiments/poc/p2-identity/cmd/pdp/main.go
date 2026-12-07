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

// Command pdp is the policy decision point of proof of concept P2.
//
// agentgateway validates the pod's projected ServiceAccount token and passes
// its claims as ExtMcp metadata. The PDP turns those claims into a session:
// pod (name and UID must match the token) -> SandboxClaim (pod annotation and
// claim UID label must agree) -> the session label on the claim. Any break in
// that chain denies the call.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"time"

	"google.golang.org/grpc"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	api "github.com/pabpereza/atalaya/experiments/poc/p1-extmcp/extmcp"
)

const (
	claimNameAnnotation = "agents.x-k8s.io/claim-name"
	claimUIDLabel       = "agents.x-k8s.io/claim-uid"
	sessionLabel        = "atalaya.dev/session"
)

var claimGVR = schema.GroupVersionResource{Group: "extensions.agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxclaims"}

type identity struct{ namespace, pod, podUID, serviceAccount string }

type server struct {
	api.UnimplementedExtMcpServer
	kube kubernetes.Interface
	dyn  dynamic.Interface
}

func str(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

// session resolves the session behind a token, or explains why it cannot.
func (s *server) session(ctx context.Context, id identity) (string, error) {
	if id.namespace == "" || id.pod == "" || id.podUID == "" {
		return "", fmt.Errorf("no verified pod identity in the request")
	}
	pod, err := s.kube.CoreV1().Pods(id.namespace).Get(ctx, id.pod, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", fmt.Errorf("pod %s/%s no longer exists", id.namespace, id.pod)
	} else if err != nil {
		return "", fmt.Errorf("looking up pod: %w", err)
	}
	if string(pod.UID) != id.podUID {
		return "", fmt.Errorf("token was issued to an earlier pod named %s", id.pod)
	}
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return "", fmt.Errorf("pod %s is not running", id.pod)
	}
	if pod.Spec.ServiceAccountName != id.serviceAccount {
		return "", fmt.Errorf("token service account does not match the pod")
	}
	claimName := pod.Annotations[claimNameAnnotation]
	if claimName == "" {
		return "", fmt.Errorf("pod %s is not claimed by any session (warm pool)", id.pod)
	}
	claim, err := s.dyn.Resource(claimGVR).Namespace(id.namespace).Get(ctx, claimName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("looking up claim %s: %w", claimName, err)
	}
	if string(claim.GetUID()) != pod.Labels[claimUIDLabel] {
		return "", fmt.Errorf("pod and claim %s disagree on the claim UID", claimName)
	}
	sess := claim.GetLabels()[sessionLabel]
	if sess == "" {
		return "", fmt.Errorf("claim %s has no session label", claimName)
	}
	return sess, nil
}

func (s *server) CheckRequest(ctx context.Context, req *api.McpRequest) (*api.McpRequestResult, error) {
	start := time.Now()
	md := req.MetadataContext.AsMap()
	id := identity{namespace: str(md, "namespace"), pod: str(md, "pod"), podUID: str(md, "podUID"), serviceAccount: str(md, "serviceAccount")}
	sess, err := s.session(ctx, id)
	if err != nil {
		log.Printf("pdp: DENY method=%s identity=%+v reason=%q resolve=%s", req.Method, id, err, time.Since(start).Round(time.Microsecond))
		return deny(err.Error()), nil
	}
	log.Printf("pdp: ALLOW method=%s identity=%+v session=%s resolve=%s", req.Method, id, sess, time.Since(start).Round(time.Microsecond))
	return &api.McpRequestResult{Result: &api.McpRequestResult_Pass{Pass: &api.Pass{}}}, nil
}

func deny(reason string) *api.McpRequestResult {
	return &api.McpRequestResult{Result: &api.McpRequestResult_Error{Error: &api.AuthorizationError{Code: api.AuthorizationError_PERMISSION_DENIED, Reason: reason}}}
}

func main() {
	addr := flag.String("grpc", "0.0.0.0:9001", "ExtMcp gRPC (h2c) listen address")
	kubeconfig := flag.String("kubeconfig", clientcmd.RecommendedHomeFile, "kubeconfig used to read pods and claims")
	flag.Parse()

	cfg, err := clientcmd.BuildConfigFromFlags("", *kubeconfig)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{kube: kubernetes.NewForConfigOrDie(cfg), dyn: dynamic.NewForConfigOrDie(cfg)}
	lis, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	g := grpc.NewServer()
	api.RegisterExtMcpServer(g, s)
	log.Printf("pdp: ExtMcp on %s", *addr)
	log.Fatal(g.Serve(lis))
}
