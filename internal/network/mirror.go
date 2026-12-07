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

package network

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// PackageMirrorURL is the address of the package mirror as a sandbox reaches
// it ("http://10.43.0.9:8080"), for the providers. It is nil, without an
// error, when no service is named or the Service does not exist: the mirror
// is optional, and a platform without it gives its sandboxes nothing of it.
// A Service that exists and has no address is an error, so that the agent
// gets no sandboxes with half a configuration.
func PackageMirrorURL(ctx context.Context, reader client.Reader, namespace, service string, port int32) (*url.URL, error) {
	if service == "" {
		return nil, nil
	}
	var svc corev1.Service
	err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: service}, &svc)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("package mirror %s: %w", service, err)
	}
	ip, err := netip.ParseAddr(svc.Spec.ClusterIP)
	if err != nil {
		return nil, fmt.Errorf("package mirror: service %s/%s has no ClusterIP", namespace, service)
	}
	return &url.URL{Scheme: "http", Host: net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))}, nil
}
