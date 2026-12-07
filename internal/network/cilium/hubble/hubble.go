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

// Package hubble reads the network flows of the sandboxes from Hubble Relay:
// with the Cilium network provider there is no egress
// proxy, and Hubble is the record of what each sandbox tried to reach.
//
// It is the only package that knows Hubble's API. What leaves it is a
// Record: one connection attempt or one DNS query of a sandbox, allowed or
// denied, in terms the rest of the platform shares with the egress proxy.
//
// Hubble reports packets and events, not connections: one connection shows
// up at several observation points, and a dropped SYN once per
// retransmission. Classify keeps what opens a connection (or a DNS
// question) and a Deduper folds the repetitions.
//
// observer.proto holds the part of Hubble's protocol that is needed; the
// *.pb.go files are generated from it (make proto). The platform does not
// depend on Cilium's Go module.
package hubble

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

// Kinds of record.
const (
	KindConnection = "connection"
	KindDNS        = "dns"
)

// AgentLabel is the label of a sandbox pod that names its agent.
const AgentLabel = "atalaya.dev/agent"

// Record is one connection attempt or DNS query of a sandbox.
type Record struct {
	Time time.Time
	// Who: the sandbox's namespace and pod, and the agent its labels name.
	Namespace, Pod, Agent string
	// Kind is KindConnection or KindDNS.
	Kind string
	// Host is the name the destination is known by: the name its address was
	// resolved from, the Service or pod of the cluster it belongs to, or the
	// address itself. For a DNS query, the name that was asked.
	Host string
	// Address the packet was sent to; empty for a DNS query, which is told
	// by the name asked and not by the DNS server.
	Address string
	// Port of the destination (53 for a DNS query, 0 for ICMP).
	Port int
	// Protocol is "tcp", "udp", "sctp", "icmp" or "dns".
	Protocol string
	// Allowed tells whether the node let it through.
	Allowed bool
	// Reason is a stable code for a denial: "policy-denied", "dns-refused"
	// or "dropped-<number of Hubble's drop reason>".
	Reason string
	// Node that observed it.
	Node string
}

// Classifier turns Hubble flows into records.
type Classifier struct {
	// AgentLabel is the pod label that tells a sandbox; empty: AgentLabel.
	AgentLabel string
	// IgnoreNamespaces are the namespaces of the platform itself (the
	// gateways, the cluster DNS): what a sandbox is allowed to send there is
	// not egress, and is not reported. What is dropped on the way there is.
	IgnoreNamespaces []string
}

func (c Classifier) label() string {
	if c.AgentLabel != "" {
		return c.AgentLabel
	}
	return AgentLabel
}

// labelValue finds a label among Hubble's ("k8s:key=value").
func labelValue(labels []string, key string) (string, bool) {
	for _, l := range labels {
		l = strings.TrimPrefix(l, "k8s:")
		if k, v, ok := strings.Cut(l, "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

// Hubble's drop reasons that are a policy saying no.
const (
	dropPolicyDenied = 133
	dropPolicyDeny   = 181
)

func dropReason(n int32) string {
	if n == dropPolicyDenied || n == dropPolicyDeny {
		return "policy-denied"
	}
	return "dropped-" + strconv.Itoa(int(n))
}

// Classify tells whether a flow is the start of something a sandbox sent
// out, and describes it. The second result is false for everything else:
// replies, packets of a connection already counted, traffic that is not a
// sandbox's, and what a sandbox is allowed to send to the platform.
func (c Classifier) Classify(f *Flow) (Record, bool) {
	src := f.GetSource()
	if f == nil || src == nil || src.GetPodName() == "" {
		return Record{}, false
	}
	agent, ok := labelValue(src.GetLabels(), c.label())
	if !ok {
		return Record{}, false
	}
	if f.GetIsReply().GetValue() || f.GetTrafficDirection() == TrafficDirection_INGRESS {
		return Record{}, false
	}
	r := Record{Namespace: src.GetNamespace(), Pod: src.GetPodName(), Agent: agent, Node: f.GetNodeName()}
	if t := f.GetTime(); t != nil {
		r.Time = time.Unix(t.GetSeconds(), int64(t.GetNanos()))
	}
	switch f.GetVerdict() {
	case Verdict_FORWARDED, Verdict_AUDIT:
		r.Allowed = true
	case Verdict_DROPPED, Verdict_ERROR:
		r.Reason = dropReason(f.GetDropReasonDesc())
	default:
		// REDIRECTED (to the node's DNS proxy), TRACED, TRANSLATED: steps of
		// a packet, not verdicts on it.
		return Record{}, false
	}

	// A DNS question, as the node's DNS proxy saw it. The answer is a reply.
	if l7 := f.GetL7(); l7 != nil {
		dns := l7.GetDns()
		if dns == nil || l7.GetType() != L7FlowType_REQUEST {
			return Record{}, false
		}
		r.Kind, r.Protocol, r.Port = KindDNS, "dns", 53
		r.Host = strings.ToLower(strings.TrimSuffix(dns.GetQuery(), "."))
		if r.Host == "" {
			return Record{}, false
		}
		if !r.Allowed {
			r.Reason = "dns-refused"
		}
		return r, true
	}

	l4 := f.GetL4()
	if l4 == nil || f.GetIP() == nil {
		return Record{}, false
	}
	r.Kind, r.Address = KindConnection, f.GetIP().GetDestination()
	switch {
	case l4.GetTCP() != nil:
		tcp := l4.GetTCP()
		r.Protocol, r.Port = "tcp", int(tcp.GetDestinationPort())
		// Only the packet that opens the connection. A dropped packet of any
		// other kind is still an attempt.
		if flags := tcp.GetFlags(); r.Allowed && !(flags.GetSYN() && !flags.GetACK()) {
			return Record{}, false
		}
	case l4.GetUDP() != nil:
		r.Protocol, r.Port = "udp", int(l4.GetUDP().GetDestinationPort())
	case l4.GetSCTP() != nil:
		r.Protocol, r.Port = "sctp", int(l4.GetSCTP().GetDestinationPort())
	case l4.GetICMPv4() != nil, l4.GetICMPv6() != nil:
		r.Protocol = "icmp"
	default:
		return Record{}, false
	}
	dst := f.GetDestination()
	if r.Allowed {
		// The questions the sandbox may ask the cluster DNS are reported by
		// the DNS proxy, name by name (above).
		if r.Port == 53 {
			return Record{}, false
		}
		for _, ns := range c.IgnoreNamespaces {
			if ns != "" && dst.GetNamespace() == ns {
				return Record{}, false
			}
		}
	}
	switch names := f.GetDestinationNames(); {
	case len(names) > 0:
		r.Host = strings.ToLower(strings.TrimSuffix(names[0], "."))
	case f.GetDestinationService().GetName() != "":
		r.Host = f.GetDestinationService().GetName() + "." + f.GetDestinationService().GetNamespace() + ".svc"
	case dst.GetPodName() != "":
		r.Host = dst.GetPodName() + "." + dst.GetNamespace() + ".pod"
	default:
		r.Host = r.Address
	}
	if r.Host == "" {
		return Record{}, false
	}
	return r, true
}

// Deduper folds the repetitions of one attempt: the same packet seen at
// several points of the node, and the retransmissions of a dropped one. Two
// records are the same attempt when they share pod, destination, protocol,
// source port and verdict within the window.
type Deduper struct {
	// Window is how long an attempt is remembered; zero: one minute.
	Window time.Duration
	// Max bounds the memory; zero: 100,000 attempts.
	Max int

	mu   sync.Mutex
	seen map[string]time.Time
	// swept is when the expired entries were last removed.
	swept time.Time
}

// First tells whether the key has not been seen within the window, and
// remembers it. now is the time of the record, which orders the window: a
// buffer read again after a reconnection is not counted twice.
func (d *Deduper) First(key string, now time.Time) bool {
	window, limit := d.Window, d.Max
	if window <= 0 {
		window = time.Minute
	}
	if limit <= 0 {
		limit = 100000
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen == nil {
		d.seen = map[string]time.Time{}
	}
	if at, ok := d.seen[key]; ok && now.Sub(at) < window && at.Sub(now) < window {
		return false
	}
	if now.Sub(d.swept) > window || len(d.seen) >= limit {
		for k, at := range d.seen {
			if now.Sub(at) >= window {
				delete(d.seen, k)
			}
		}
		// Still full: every entry is recent. Forget them all rather than
		// grow; the cost is counting some repetitions.
		if len(d.seen) >= limit {
			d.seen = map[string]time.Time{}
		}
		d.swept = now
	}
	d.seen[key] = now
	return true
}

// key identifies the attempt behind a flow.
func key(f *Flow, r Record) string {
	if r.Kind == KindDNS {
		// One question, one record of the DNS proxy: nothing to fold but a
		// buffer read twice.
		return strings.Join([]string{"dns", r.Namespace, r.Pod, r.Host, strconv.FormatBool(r.Allowed), strconv.FormatInt(r.Time.UnixNano(), 10)}, "|")
	}
	var sport uint32
	switch l4 := f.GetL4(); {
	case l4.GetTCP() != nil:
		sport = l4.GetTCP().GetSourcePort()
	case l4.GetUDP() != nil:
		sport = l4.GetUDP().GetSourcePort()
	case l4.GetSCTP() != nil:
		sport = l4.GetSCTP().GetSourcePort()
	}
	return strings.Join([]string{r.Protocol, r.Namespace, r.Pod, r.Address, strconv.Itoa(r.Port), strconv.FormatUint(uint64(sport), 10), strconv.FormatBool(r.Allowed)}, "|")
}

// Options of a Client.
type Options struct {
	// Address of Hubble Relay ("hubble-relay.kube-system.svc:80").
	Address string
	// CAFile verifies Relay's certificate; empty: cleartext, which is how
	// Relay is served inside the cluster unless its TLS is turned on.
	CAFile string
	// ServerName overrides the name checked in Relay's certificate.
	ServerName string
	Classifier Classifier
	Log        *slog.Logger
	// Lost is told how many flows Hubble reports it dropped from its buffer
	// before they were read; Connected, whether the stream is up.
	Lost      func(n uint64)
	Connected func(up bool)
}

// Client follows the flows of the sandboxes.
type Client struct {
	opts  Options
	dedup Deduper
}

// New checks the options; nothing is dialed until Run.
func New(opts Options) (*Client, error) {
	if opts.Address == "" {
		return nil, errors.New("the address of Hubble Relay is empty")
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Client{opts: opts}, nil
}

func (c *Client) transport() (grpc.DialOption, error) {
	if c.opts.CAFile == "" {
		return grpc.WithTransportCredentials(insecure.NewCredentials()), nil
	}
	pem, err := os.ReadFile(c.opts.CAFile)
	if err != nil {
		return nil, fmt.Errorf("reading the CA of Hubble Relay: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("the CA file of Hubble Relay holds no certificate")
	}
	return grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: c.opts.ServerName, MinVersion: tls.VersionTLS12})), nil
}

// Run follows the flows until the context ends, calling emit for each
// record, in order. It reconnects when the stream breaks, asking for the
// flows since the last one it read, so that a short interruption loses
// nothing that is still in Hubble's buffer.
func (c *Client) Run(ctx context.Context, emit func(Record)) error {
	creds, err := c.transport()
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient(c.opts.Address, creds,
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(8<<20)))
	if err != nil {
		return fmt.Errorf("hubble relay: %w", err)
	}
	defer conn.Close()
	observer := NewObserverClient(conn)

	var since time.Time // zero: whatever the buffers still hold
	backoff := time.Second
	connected := func(up bool) {
		if c.opts.Connected != nil {
			c.opts.Connected(up)
		}
	}
	for ctx.Err() == nil {
		last, err := c.follow(ctx, observer, since, emit, func() { connected(true); backoff = time.Second })
		connected(false)
		if !last.IsZero() {
			since = last
		}
		if ctx.Err() != nil {
			break
		}
		c.opts.Log.Warn("hubble: the flow stream ended; reconnecting", "error", fmt.Sprint(err), "retry_in", backoff.String())
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
	return ctx.Err()
}

// Request is what Relay is asked for: every flow whose source is a sandbox,
// from the given time on, and then the new ones as they happen.
func (c *Client) Request(since time.Time) *GetFlowsRequest {
	req := &GetFlowsRequest{
		Follow:    true,
		Whitelist: []*FlowFilter{{SourceLabel: []string{c.opts.Classifier.label()}}},
	}
	if since.IsZero() {
		// Everything the buffers hold (Hubble caps the number itself).
		req.Number = 1 << 20
	} else {
		req.Since = &Timestamp{Seconds: since.Unix(), Nanos: int32(since.Nanosecond())}
	}
	return req
}

// Handle classifies one answer of the stream and emits what it stands for.
// It returns the time of the flow, if it was one.
func (c *Client) Handle(res *GetFlowsResponse, emit func(Record)) time.Time {
	if lost := res.GetLostEvents(); lost != nil {
		if c.opts.Lost != nil {
			c.opts.Lost(lost.GetNumEventsLost())
		}
		return time.Time{}
	}
	f := res.GetFlow()
	if f == nil {
		return time.Time{}
	}
	var at time.Time
	if t := f.GetTime(); t != nil {
		at = time.Unix(t.GetSeconds(), int64(t.GetNanos()))
	}
	r, ok := c.opts.Classifier.Classify(f)
	if !ok {
		return at
	}
	if r.Time.IsZero() {
		r.Time = time.Now()
	}
	if r.Node == "" {
		r.Node = res.GetNodeName()
	}
	if c.dedup.First(key(f, r), r.Time) {
		emit(r)
	}
	return at
}

func (c *Client) follow(ctx context.Context, observer ObserverClient, since time.Time, emit func(Record), up func()) (time.Time, error) {
	stream, err := observer.GetFlows(ctx, c.Request(since))
	if err != nil {
		return time.Time{}, err
	}
	var last time.Time
	// The stream is up once something arrives, or once it has stayed open
	// for a while with nothing to say (a cluster with no sandbox is quiet).
	var once sync.Once
	isUp := func() {
		once.Do(func() {
			up()
			c.opts.Log.Info("hubble: following the flows of the sandboxes", "relay", c.opts.Address)
		})
	}
	quiet := time.AfterFunc(5*time.Second, isUp)
	defer quiet.Stop()
	for {
		res, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("closed by Hubble Relay")
			}
			return last, err
		}
		isUp()
		if at := c.Handle(res, emit); at.After(last) {
			last = at
		}
	}
}
