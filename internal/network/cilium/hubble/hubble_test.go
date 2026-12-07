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

package hubble

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Sample flows, as Hubble 1.20 reports what a sandbox does with the Cilium
// network provider (docs/network-providers.md).

func ts(sec int64) *Timestamp { return &Timestamp{Seconds: sec} }

func sandbox() *Endpoint {
	return &Endpoint{Namespace: "team-sre", PodName: "sre-agent-x7k2p", Labels: []string{"k8s:app=x", "k8s:atalaya.dev/agent=sre-agent", "k8s:io.kubernetes.pod.namespace=team-sre"}}
}

func tcp(sport, dport uint32, syn, ack bool) *Layer4 {
	return &Layer4{Protocol: &Layer4_TCP{TCP: &TCP{SourcePort: sport, DestinationPort: dport, Flags: &TCPFlags{SYN: syn, ACK: ack}}}}
}

func udp(sport, dport uint32) *Layer4 {
	return &Layer4{Protocol: &Layer4_UDP{UDP: &UDP{SourcePort: sport, DestinationPort: dport}}}
}

// An allowed connection to a name of the agent's policy.
func allowedSYN() *Flow {
	return &Flow{Time: ts(1000), Verdict: Verdict_FORWARDED, Source: sandbox(), IP: &IP{Source: "10.0.1.7", Destination: "93.184.216.34"},
		L4: tcp(40000, 443, true, false), DestinationNames: []string{"docs.nginx.com"}, TrafficDirection: TrafficDirection_EGRESS,
		IsReply: &BoolValue{Value: false}, NodeName: "lab/node-1"}
}

// A direct attempt at an address no policy allows: dropped on the node.
func droppedDirect() *Flow {
	return &Flow{Time: ts(1001), Verdict: Verdict_DROPPED, DropReasonDesc: 133, Source: sandbox(), IP: &IP{Source: "10.0.1.7", Destination: "1.1.1.1"},
		L4: tcp(40001, 443, true, false), TrafficDirection: TrafficDirection_EGRESS}
}

// A DNS question for a name outside the policies: the DNS proxy refuses it.
func refusedDNS() *Flow {
	return &Flow{Time: ts(1002), Verdict: Verdict_DROPPED, DropReasonDesc: 133, Source: sandbox(), IP: &IP{Source: "10.0.1.7", Destination: "10.0.0.53"},
		L4: udp(51000, 53), L7: &Layer7{Type: L7FlowType_REQUEST, Record: &Layer7_Dns{Dns: &DNS{Query: "Secret.Evil.example.", Qtypes: []string{"A"}}}},
		Destination: &Endpoint{Namespace: "kube-system", PodName: "coredns-1"}, TrafficDirection: TrafficDirection_EGRESS}
}

func allowedDNS() *Flow {
	f := refusedDNS()
	f.Verdict, f.DropReasonDesc = Verdict_FORWARDED, 0
	f.L7.GetDns().Query = "docs.nginx.com."
	return f
}

func TestClassify(t *testing.T) {
	c := Classifier{IgnoreNamespaces: []string{"atalaya-system", "kube-system"}}

	r, ok := c.Classify(allowedSYN())
	if !ok || r.Kind != KindConnection || !r.Allowed || r.Host != "docs.nginx.com" || r.Address != "93.184.216.34" || r.Port != 443 ||
		r.Protocol != "tcp" || r.Namespace != "team-sre" || r.Pod != "sre-agent-x7k2p" || r.Agent != "sre-agent" || r.Time.Unix() != 1000 || r.Node != "lab/node-1" {
		t.Fatalf("allowed connection: %+v %v", r, ok)
	}

	r, ok = c.Classify(droppedDirect())
	if !ok || r.Allowed || r.Host != "1.1.1.1" || r.Address != "1.1.1.1" || r.Port != 443 || r.Reason != "policy-denied" {
		t.Fatalf("dropped direct attempt: %+v %v", r, ok)
	}

	r, ok = c.Classify(refusedDNS())
	if !ok || r.Kind != KindDNS || r.Allowed || r.Host != "secret.evil.example" || r.Port != 53 || r.Address != "" || r.Reason != "dns-refused" {
		t.Fatalf("refused DNS query: %+v %v", r, ok)
	}
	r, ok = c.Classify(allowedDNS())
	if !ok || r.Kind != KindDNS || !r.Allowed || r.Host != "docs.nginx.com" {
		t.Fatalf("allowed DNS query: %+v %v", r, ok)
	}

	// A drop for another reason keeps Hubble's number.
	f := droppedDirect()
	f.DropReasonDesc = 151
	if r, _ := c.Classify(f); r.Reason != "dropped-151" {
		t.Fatalf("reason %q", r.Reason)
	}
	// An attempt at a pod of the cluster is named by it; UDP and ICMP count too.
	f = droppedDirect()
	f.L4, f.Destination = udp(40002, 8125), &Endpoint{Namespace: "other", PodName: "db-0"}
	if r, ok := c.Classify(f); !ok || r.Host != "db-0.other.pod" || r.Protocol != "udp" || r.Port != 8125 {
		t.Fatalf("udp to a pod: %+v %v", r, ok)
	}
	f = droppedDirect()
	f.L4, f.DestinationService = &Layer4{Protocol: &Layer4_ICMPv4{ICMPv4: &ICMP{Type: 8}}}, &Service{Name: "kubernetes", Namespace: "default"}
	if r, ok := c.Classify(f); !ok || r.Host != "kubernetes.default.svc" || r.Protocol != "icmp" || r.Port != 0 {
		t.Fatalf("icmp to a service: %+v %v", r, ok)
	}
}

func TestClassifyIgnores(t *testing.T) {
	c := Classifier{IgnoreNamespaces: []string{"atalaya-system", "kube-system"}}
	cases := map[string]func() *Flow{
		"not a sandbox": func() *Flow {
			f := allowedSYN()
			f.Source.Labels = []string{"k8s:app=web"}
			return f
		},
		"a reply": func() *Flow {
			f := allowedSYN()
			f.IsReply = &BoolValue{Value: true}
			return f
		},
		"seen on the way in to another pod": func() *Flow {
			f := droppedDirect()
			f.TrafficDirection = TrafficDirection_INGRESS
			return f
		},
		"a later packet of an allowed connection": func() *Flow {
			f := allowedSYN()
			f.L4 = tcp(40000, 443, false, true)
			return f
		},
		"the SYN-ACK flags without the reply mark": func() *Flow {
			f := allowedSYN()
			f.L4 = tcp(40000, 443, true, true)
			return f
		},
		"the redirection to the DNS proxy": func() *Flow {
			f := allowedSYN()
			f.Verdict, f.L4 = Verdict_REDIRECTED, udp(51000, 53)
			return f
		},
		"the packet of an allowed DNS question": func() *Flow {
			f := allowedSYN()
			f.L4 = udp(51000, 53)
			return f
		},
		"allowed traffic to the gateway": func() *Flow {
			f := allowedSYN()
			f.Destination = &Endpoint{Namespace: "atalaya-system", PodName: "atalaya-gateway-1"}
			return f
		},
		"a DNS answer": func() *Flow {
			f := allowedDNS()
			f.L7.Type = L7FlowType_RESPONSE
			return f
		},
		"an HTTP record": func() *Flow {
			f := allowedSYN()
			f.L7 = &Layer7{Type: L7FlowType_REQUEST}
			return f
		},
		"no pod": func() *Flow {
			f := allowedSYN()
			f.Source.PodName = ""
			return f
		},
	}
	for name, build := range cases {
		if r, ok := c.Classify(build()); ok {
			t.Errorf("%s: reported as %+v", name, r)
		}
	}
	if _, ok := c.Classify(nil); ok {
		t.Error("nil flow reported")
	}
	// What is dropped on the way to the platform is reported.
	f := droppedDirect()
	f.Destination = &Endpoint{Namespace: "atalaya-system", PodName: "atalaya-postgres-0"}
	if r, ok := c.Classify(f); !ok || r.Host != "atalaya-postgres-0.atalaya-system.pod" {
		t.Errorf("dropped attempt at the platform: %+v %v", r, ok)
	}
}

func TestDeduper(t *testing.T) {
	d := &Deduper{Window: time.Minute, Max: 3}
	t0 := time.Unix(1000, 0)
	if !d.First("a", t0) || d.First("a", t0.Add(time.Second)) || d.First("a", t0.Add(-time.Second)) {
		t.Fatal("a repetition within the window was counted")
	}
	if !d.First("a", t0.Add(2*time.Minute)) {
		t.Fatal("the same key after the window is a new attempt")
	}
	// The memory is bounded.
	for _, k := range []string{"b", "c", "d", "e", "f"} {
		d.First(k, t0.Add(2*time.Minute))
	}
	if len(d.seen) > 3 {
		t.Fatalf("%d entries kept, limit 3", len(d.seen))
	}
}

// relay is a Hubble Relay that plays a script.
type relay struct {
	UnimplementedObserverServer
	requests chan *GetFlowsRequest
	answers  []*GetFlowsResponse
}

func (r *relay) GetFlows(req *GetFlowsRequest, stream grpc.ServerStreamingServer[GetFlowsResponse]) error {
	r.requests <- req
	for _, a := range r.answers {
		if err := stream.Send(a); err != nil {
			return err
		}
	}
	<-stream.Context().Done()
	return nil
}

func flowAnswer(f *Flow) *GetFlowsResponse {
	return &GetFlowsResponse{ResponseTypes: &GetFlowsResponse_Flow{Flow: f}, NodeName: "lab/node-1"}
}

func TestClientFollowsRelay(t *testing.T) {
	// The same dropped SYN three times (retransmissions, with later times), the allowed
	// connection at two observation points, and a DNS refusal.
	retry1, retry2 := droppedDirect(), droppedDirect()
	retry1.Time, retry2.Time = ts(1002), ts(1004)
	fake := &relay{requests: make(chan *GetFlowsRequest, 4), answers: []*GetFlowsResponse{
		flowAnswer(allowedSYN()), flowAnswer(allowedSYN()),
		flowAnswer(droppedDirect()), flowAnswer(retry1), flowAnswer(retry2),
		{ResponseTypes: &GetFlowsResponse_LostEvents{LostEvents: &LostEvent{NumEventsLost: 7}}},
		flowAnswer(refusedDNS()),
	}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	RegisterObserverServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	lost := make(chan uint64, 1)
	up := make(chan bool, 8)
	client, err := New(Options{Address: listener.Addr().String(), Lost: func(n uint64) { lost <- n }, Connected: func(v bool) { up <- v }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	records := make(chan Record, 16)
	done := make(chan struct{})
	go func() { _ = client.Run(ctx, func(r Record) { records <- r }); close(done) }()

	var got []Record
	for len(got) < 3 {
		select {
		case r := <-records:
			got = append(got, r)
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d records arrived: %+v", len(got), got)
		}
	}
	if got[0].Host != "docs.nginx.com" || !got[0].Allowed || got[1].Host != "1.1.1.1" || got[1].Allowed || got[2].Kind != KindDNS || got[2].Host != "secret.evil.example" {
		t.Fatalf("records: %+v", got)
	}
	select {
	case r := <-records:
		t.Fatalf("a repetition was reported: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	if n := <-lost; n != 7 {
		t.Fatalf("lost %d, want 7", n)
	}
	if v := <-up; !v {
		t.Fatal("the stream was not reported as up")
	}
	// What was asked: the sandboxes' flows, and to keep following.
	req := <-fake.requests
	if !req.GetFollow() || len(req.GetWhitelist()) != 1 || req.GetWhitelist()[0].GetSourceLabel()[0] != AgentLabel || req.GetSince() != nil || req.GetNumber() == 0 {
		t.Fatalf("request: %v", req)
	}
	// After a break, only what is newer than the last flow read.
	if again := client.Request(time.Unix(1004, 5)); again.GetSince().GetSeconds() != 1004 || again.GetSince().GetNanos() != 5 || again.GetNumber() != 0 {
		t.Fatalf("request after a break: %v", again)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestNewNeedsAnAddress(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("no error for an empty address")
	}
}

// Against a real Hubble Relay, read-only: set ATALAYA_TEST_HUBBLE_RELAY to
// its address, for instance through a port-forward:
//
//	kubectl -n kube-system port-forward svc/hubble-relay 4245:80 &
//	ATALAYA_TEST_HUBBLE_RELAY=127.0.0.1:4245 go test -run TestAgainstRelay -v ./internal/network/cilium/hubble/
//
// It reads what Relay has for a few seconds and reports what it could make
// of it: that the copy of the protocol in observer.proto decodes real
// flows, and what the sandboxes of the cluster were doing.
func TestAgainstRelay(t *testing.T) {
	address := os.Getenv("ATALAYA_TEST_HUBBLE_RELAY")
	if address == "" {
		t.Skip("ATALAYA_TEST_HUBBLE_RELAY is not set")
	}
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	// Every flow first, unfiltered: the fields decode whatever the source is.
	stream, err := NewObserverClient(conn).GetFlows(ctx, &GetFlowsRequest{Number: 2000})
	if err != nil {
		t.Fatalf("GetFlows: %v", err)
	}
	var flows, withTime, withVerdict, withSource, withL4, withIP int
	for {
		res, err := stream.Recv()
		if err != nil {
			break
		}
		f := res.GetFlow()
		if f == nil {
			continue
		}
		flows++
		if f.GetTime().GetSeconds() > 1_600_000_000 {
			withTime++
		}
		if f.GetVerdict() != Verdict_VERDICT_UNKNOWN {
			withVerdict++
		}
		if f.GetSource().GetNamespace() != "" || len(f.GetSource().GetLabels()) > 0 {
			withSource++
		}
		if f.GetL4() != nil {
			withL4++
		}
		if f.GetIP().GetDestination() != "" {
			withIP++
		}
	}
	t.Logf("flows read: %d (with a time: %d, a verdict: %d, a source: %d, layer 4: %d, an address: %d)", flows, withTime, withVerdict, withSource, withL4, withIP)
	if flows == 0 {
		t.Fatal("Relay returned no flow")
	}
	if withTime != flows || withVerdict != flows || withSource < flows/2 || withIP < flows/2 {
		t.Errorf("the fields of a flow do not decode as expected: is observer.proto still Hubble's?")
	}

	// Then what the client itself asks for: the sandboxes' flows, classified.
	client, err := New(Options{Address: address})
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel2()
	seen := map[string]int{}
	var sample []Record
	_ = client.Run(ctx2, func(r Record) {
		seen[r.Kind+"/"+map[bool]string{true: "allowed", false: "denied"}[r.Allowed]]++
		if len(sample) < 8 {
			sample = append(sample, r)
		}
	})
	t.Logf("records of sandboxes: %v", seen)
	for _, r := range sample {
		t.Logf("  %s %s/%s (%s) -> %s %s:%d allowed=%v %s", r.Kind, r.Namespace, r.Pod, r.Agent, r.Protocol, r.Host, r.Port, r.Allowed, r.Reason)
		if r.Namespace == "" || r.Pod == "" || r.Agent == "" || r.Host == "" {
			t.Errorf("a record lacks who or where: %+v", r)
		}
	}
}
