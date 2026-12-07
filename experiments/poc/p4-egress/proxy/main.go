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

// Command proxy is the egress proxy of proof of concept P4.
//
// Agent pods can only reach this proxy (NetworkPolicy of their template). For
// every CONNECT or plain HTTP request it identifies the caller by source IP
// (pod -> agent label -> claimed by a session), checks the destination host
// against the agent's allow-list, resolves it itself and refuses private,
// loopback, link-local and cluster addresses, then logs the decision.
// Standard library only, so it builds into a scratch image.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type policy struct {
	// Agents maps "namespace/agent" to the hosts it may reach.
	Agents map[string][]string `json:"agents"`
	// DenyCIDRs is the platform ceiling: never connect there, whatever the host resolves to.
	DenyCIDRs []string `json:"denyCIDRs"`
}

type caller struct {
	namespace, pod, agent, claim string
}

type proxy struct {
	pol    policy
	deny   []netip.Prefix
	api    *http.Client
	apiURL string
	token  string

	mu    sync.Mutex
	cache map[string]cachedCaller
}

type cachedCaller struct {
	c   caller
	err error
	at  time.Time
}

// whoIs finds the pod behind a source IP through the Kubernetes API.
func (p *proxy) whoIs(ctx context.Context, ip string) (caller, error) {
	p.mu.Lock()
	if e, ok := p.cache[ip]; ok && time.Since(e.at) < 5*time.Second {
		p.mu.Unlock()
		return e.c, e.err
	}
	p.mu.Unlock()

	c, err := p.lookup(ctx, ip)
	p.mu.Lock()
	p.cache[ip] = cachedCaller{c, err, time.Now()}
	p.mu.Unlock()
	return c, err
}

func (p *proxy) lookup(ctx context.Context, ip string) (caller, error) {
	q := url.Values{"fieldSelector": {"status.podIP=" + ip + ",status.phase=Running"}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.apiURL+"/api/v1/pods?"+q.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := p.api.Do(req)
	if err != nil {
		return caller{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return caller{}, fmt.Errorf("pod lookup: %s", resp.Status)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Namespace   string            `json:"namespace"`
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				HostNetwork bool `json:"hostNetwork"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return caller{}, err
	}
	var found []caller
	for _, it := range list.Items {
		if it.Spec.HostNetwork {
			continue // host-network pods share the node IP: never an agent
		}
		m := it.Metadata
		found = append(found, caller{namespace: m.Namespace, pod: m.Name, agent: m.Labels["atalaya.dev/agent"], claim: m.Annotations["agents.x-k8s.io/claim-name"]})
	}
	if len(found) != 1 {
		return caller{}, fmt.Errorf("source %s matches %d pods", ip, len(found))
	}
	return found[0], nil
}

// allowedHost checks the host name against the agent's list. Entries are exact
// names or "*.example.com" for subdomains.
func allowedHost(list []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, e := range list {
		e = strings.ToLower(e)
		if strings.HasPrefix(e, "*.") {
			if strings.HasSuffix(host, e[1:]) && host != e[2:] {
				return true
			}
		} else if host == e {
			return true
		}
	}
	return false
}

// decide returns the address to dial, or why the request is refused.
func (p *proxy) decide(ctx context.Context, src, hostport string) (string, caller, error) {
	c, err := p.whoIs(ctx, src)
	if err != nil {
		return "", c, fmt.Errorf("unknown caller: %w", err)
	}
	if c.agent == "" {
		return "", c, fmt.Errorf("pod %s/%s is not an agent", c.namespace, c.pod)
	}
	if c.claim == "" {
		return "", c, fmt.Errorf("pod %s/%s is not claimed by a session", c.namespace, c.pod)
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return "", c, fmt.Errorf("bad destination %q", hostport)
	}
	if port != "443" && port != "80" {
		return "", c, fmt.Errorf("port %s not allowed", port)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "", c, fmt.Errorf("IP literals are not allowed (%s)", host)
	}
	if !allowedHost(p.pol.Agents[c.namespace+"/"+c.agent], host) {
		return "", c, fmt.Errorf("host %s is not in the allow-list of %s/%s", host, c.namespace, c.agent)
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return "", c, fmt.Errorf("cannot resolve %s", host)
	}
	for _, a := range addrs {
		a = a.Unmap()
		for _, d := range p.deny {
			if d.Contains(a) {
				return "", c, fmt.Errorf("%s resolves to %s, inside the denied range %s", host, a, d)
			}
		}
	}
	// Dial the address we checked, not the name: no second resolution to rebind.
	return net.JoinHostPort(addrs[0].Unmap().String(), port), c, nil
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	src, _, _ := net.SplitHostPort(r.RemoteAddr)
	target := r.Host
	if r.Method != http.MethodConnect {
		if r.URL.Host == "" {
			http.Error(w, "only proxy requests", http.StatusBadRequest)
			return
		}
		target = r.URL.Host
		if r.URL.Port() == "" {
			target = net.JoinHostPort(r.URL.Hostname(), "80")
		}
	}
	dial, c, err := p.decide(r.Context(), src, target)
	if err != nil {
		log.Printf("DENY src=%s pod=%s/%s agent=%s session=%s method=%s target=%s reason=%q took=%s", src, c.namespace, c.pod, c.agent, c.claim, r.Method, target, err, time.Since(start).Round(time.Microsecond))
		http.Error(w, "atalaya egress: "+err.Error(), http.StatusForbidden)
		return
	}
	log.Printf("ALLOW src=%s pod=%s/%s agent=%s session=%s method=%s target=%s via=%s took=%s", src, c.namespace, c.pod, c.agent, c.claim, r.Method, target, dial, time.Since(start).Round(time.Microsecond))

	upstream, err := net.DialTimeout("tcp", dial, 10*time.Second)
	if err != nil {
		http.Error(w, "upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodConnect {
		hj, ok := w.(http.Hijacker)
		if !ok {
			upstream.Close()
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		client, buf, err := hj.Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() { io.Copy(upstream, buf); upstream.Close() }()
		io.Copy(client, upstream)
		client.Close()
		return
	}
	// Plain HTTP: forward the request on the checked connection.
	r.RequestURI = ""
	r.Header.Del("Proxy-Connection")
	if err := r.Write(upstream); err != nil {
		upstream.Close()
		http.Error(w, "upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, _ := w.(http.Hijacker)
	client, _, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	io.Copy(client, upstream)
	client.Close()
	upstream.Close()
}

func main() {
	addr := flag.String("addr", ":3128", "listen address")
	polFile := flag.String("policy", "/etc/atalaya/policy.json", "policy file")
	flag.Parse()

	raw, err := os.ReadFile(*polFile)
	if err != nil {
		log.Fatal(err)
	}
	var pol policy
	if err := json.Unmarshal(raw, &pol); err != nil {
		log.Fatal(err)
	}
	var deny []netip.Prefix
	for _, c := range pol.DenyCIDRs {
		deny = append(deny, netip.MustParsePrefix(c))
	}
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount/"
	token, err := os.ReadFile(sa + "token")
	if err != nil {
		log.Fatal(err)
	}
	ca, err := os.ReadFile(sa + "ca.crt")
	if err != nil {
		log.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	p := &proxy{
		pol: pol, deny: deny, token: strings.TrimSpace(string(token)), cache: map[string]cachedCaller{},
		apiURL: "https://" + net.JoinHostPort(os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")),
		api:    &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}},
	}
	log.Printf("egress proxy on %s, %d agents in policy", *addr, len(pol.Agents))
	log.Fatal(http.ListenAndServe(*addr, p))
}
