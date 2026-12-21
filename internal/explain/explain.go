// Package explain predicts Minecraft routing from read-only Kubernetes queries.
package explain

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/qumine/gateway"
	api "github.com/qumine/gateway/api/gateway/v1alpha1"
	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/routing"
)

type explainQuery struct {
	opts           routing.Options
	host           string
	protocol       gwapiv1.ProtocolType
	port           int32
	wakePolicy     string
	joinWaitCap    time.Duration
	output         string
	replicas       bool
	leaseNamespace string
}

func parseExplain(command string, args []string) (explainQuery, error) {
	var q explainQuery
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: %s HOST [flags]\nPredict routing from Kubernetes without connecting to game servers.\n", fs.Name())
		fs.PrintDefaults()
	}
	o := gateway.DefaultOptions()
	o.Identity = "explain" // Validate the same scope and policy without needing Pod metadata.
	fs.StringVar(&o.Gateway, "gateway", "", "Limit routing to namespace/name.")
	fs.StringVar(&q.output, "output", "text", "Output format (text or json).")
	fs.BoolVar(&q.replicas, "replicas", false, "Include point-in-time replica Lease evidence.")
	fs.StringVar(&q.leaseNamespace, "lease-namespace", o.LeaseNamespace, "Namespace to list replica Leases in.")
	bedrock := fs.Bool("bedrock-enabled", true, "Assume Bedrock advertise addresses are configured.")
	protocol := fs.String("protocol", "java", "Client protocol (java, bedrock or voice).")
	fs.Func("port", "Listener port (Java 25565, Bedrock 19132, voice 24454).", func(value string) error {
		port, err := strconv.ParseUint(value, 10, 16)
		if err != nil || port == 0 {
			return errors.New("port must be between 1 and 65535")
		}
		q.port = int32(port)
		return nil
	})
	fs.StringVar(&o.BedrockWakePolicy, "bedrock-wake-policy", o.BedrockWakePolicy, "Assume OnJoin, OnDiscovery or Disabled.")
	fs.DurationVar(&o.BedrockJoinWaitTimeout, "bedrock-join-wait-timeout", o.BedrockJoinWaitTimeout, "Assume this maximum Bedrock join wait (0 disables, at most 30s).")
	config.RegisterFlags(fs)
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		q.host, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return q, err
	}
	if q.host == "" && fs.NArg() == 1 {
		q.host = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return q, errors.New("expected one hostname")
	}
	q.host = strings.ToLower(strings.TrimSuffix(q.host, "."))
	if len(validation.IsDNS1123Subdomain(q.host)) != 0 {
		return q, errors.New("expected a concrete hostname without a port")
	}
	if q.output != "json" && q.output != "text" {
		return q, errors.New("output must be text or json")
	}
	if len(validation.IsDNS1123Label(q.leaseNamespace)) != 0 {
		return q, errors.New("invalid lease namespace")
	}
	scope, err := o.Validate()
	if err != nil {
		return q, err
	}
	q.opts = routing.Options{ControllerName: api.ControllerName, Gateway: scope, Bedrock: *bedrock}
	q.joinWaitCap = o.BedrockJoinWaitTimeout
	q.wakePolicy = cmp.Or(o.BedrockWakePolicy, dataplane.OnJoin)
	switch strings.ToLower(*protocol) {
	case "java":
		q.protocol = api.ListenerProtocol
		q.port = cmp.Or(q.port, 25565)
	case "bedrock":
		q.protocol = api.ListenerProtocolBedrock
		q.port = cmp.Or(q.port, 19132)
	case "voice":
		q.protocol = api.ListenerProtocolVoice
		q.port = cmp.Or(q.port, 24454)
	default:
		return q, errors.New("protocol must be java, bedrock or voice")
	}
	return q, nil
}

// Run explains a hostname and returns the command exit code.
func Run(command string, args []string) int {
	q, err := parseExplain(command, args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := q.run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func (q explainQuery) run(out io.Writer) error {
	cfg, err := config.GetConfig()
	if err != nil {
		return err
	}
	cfg.Timeout = 30 * time.Second
	reader, err := client.New(cfg, client.Options{Scheme: gateway.NewScheme()})
	if err != nil {
		return err
	}
	in, err := routing.ReadInput(context.Background(), reader, q.opts)
	if err != nil {
		return err
	}
	return q.explain(out, *in, reader)
}

func (q explainQuery) explain(out io.Writer, in routing.Input, reader client.Reader) error {
	d := q.predict(in)
	if q.replicas {
		evidence, err := q.readReplicas(context.Background(), reader, d.rv)
		if err != nil {
			return err
		}
		d.Replicas = evidence
	}
	if q.output == "json" {
		return json.NewEncoder(out).Encode(d)
	}
	d.writeText(out)
	return nil
}

func (q explainQuery) predict(in routing.Input) prediction {
	s := routing.Build(q.opts, in)
	d := prediction{Host: q.host, Protocol: q.protocol, Port: q.port, Scope: "all managed Gateways", Bedrock: q.opts.Bedrock}
	if q.opts.Gateway != nil {
		d.Scope = q.opts.Gateway.String()
	}
	if q.protocol == api.ListenerProtocolVoice {
		d.Diagnostics = append(d.Diagnostics, voiceCaveat)
	}
	p := s.Ports[q.port]
	if p == nil {
		d.Result = "noServingListener"
		for i := range in.Gateways {
			result := s.Gateways[client.ObjectKeyFromObject(&in.Gateways[i])]
			if result == nil {
				continue
			}
			for _, l := range result.Listeners {
				if l.Port == q.port {
					d.Diagnostics = append(d.Diagnostics, fmt.Sprint(result.Key, " ", l.Name, " ", result.Accepted.Message, " ", l.Accepted.Message, " ", l.Conflicted.Message))
				}
			}
		}
		return d
	}
	d.Gateway, d.OwnerProtocol = p.Gateway.String(), p.Protocol
	if p.Protocol != q.protocol {
		d.Result = "protocolMismatch"
		return d
	}
	listener, b, pattern := s.LookupListener(q.port, q.host)
	if listener == nil {
		d.Result = "noMatchingListener"
		return d
	}
	d.Listener, d.ListenerHostname = listener.Name, cmp.Or(listener.Hostname, "*")
	d.Result = "noMatchingRoute"
	if b == nil {
		if q.protocol == api.ListenerProtocolVoice {
			d.Diagnostics = append(d.Diagnostics, "Check the voice parent reference, hostname and voiceChatPort.")
		}
		return d
	}
	for i := range in.Routes {
		r := &in.Routes[i]
		if client.ObjectKeyFromObject(r) != b.Route.NamespacedName {
			continue
		}
		d.Route, d.Generation, d.Pattern, d.rv = b.Route.String(), r.Generation, pattern, r.ResourceVersion
		d.Backend = q.backend(r, b)
		d.Result = "eligible"
		if d.Backend.Drain || d.Backend.Ready == 0 {
			d.Result = "unavailable"
		}
		for _, parent := range s.Routes[b.Route.NamespacedName].Parents {
			gw, _ := routing.ParentGateway(parent.Ref, r.Namespace)
			if gw == p.Gateway && slices.Contains(parent.Ports, q.port) && (parent.Ref.SectionName == nil || *parent.Ref.SectionName == listener.Name) {
				d.Parents = append(d.Parents, explainAck(r, parent.Ref))
			}
		}
		break
	}
	return d
}

func (q explainQuery) backend(r *api.MinecraftRoute, b *routing.Binding) *backendPrediction {
	be, port := b.Backend, r.Spec.BackendRef.Port
	bedrock := q.protocol == api.ListenerProtocolBedrock
	if q.protocol == api.ListenerProtocolVoice {
		be, port = b.Voice, r.Spec.VoiceChatPort
	} else if bedrock {
		be, port = b.Bedrock, *r.Spec.BedrockPort
	}
	wake := b.Unavailable != nil && b.Unavailable.WakeOnJoin
	d := &backendPrediction{Service: r.Namespace + "/" + r.Spec.BackendRef.Name, Port: port, Resolved: be.Resolved, Ready: len(be.Endpoints), Drain: b.Drain, WakeOnJoin: wake, Hold: "disabled"}
	if !be.Resolved {
		d.Reason, d.Message = be.Reason, be.Message
	}
	if q.protocol == api.ListenerProtocolVoice {
		d.WakeOnJoin = false
		d.Voice = &voicePrediction{BridgePairs: len(be.Endpoints), JavaPort: r.Spec.BackendRef.Port, JavaResolved: b.Backend.Resolved, JavaMessage: b.Backend.Message, JavaReady: len(b.Backend.Endpoints)}
		d.Ready = 0
		for i := range be.Endpoints {
			if b.VoicePaired(i) {
				d.Ready++
			}
		}
	} else if bedrock {
		d.WakePolicy = dataplane.BedrockWakePolicy(q.wakePolicy, b)
		d.WakeOnJoin = wake && d.WakePolicy != dataplane.Disabled
		d.WakeOnDiscovery = wake && d.WakePolicy == dataplane.OnDiscovery
		var requested, effective time.Duration
		if u := b.Unavailable; u != nil && u.BedrockJoinWaitTimeout != nil {
			requested = u.BedrockJoinWaitTimeout.Duration
		}
		// Predict admission for a new POST. Existing waits may survive startup.
		if d.WakeOnJoin {
			effective = min(requested, q.joinWaitCap)
		}
		d.JoinWait = &joinWaitPrediction{
			Requested: requested.String(), AdminCap: q.joinWaitCap.String(),
			Enabled: effective > 0, Effective: effective.String(),
		}
	} else if wakeResponse := b.Unavailable; wakeResponse != nil && wakeResponse.HoldTimeout != nil && wakeResponse.HoldTimeout.Duration > 0 {
		d.Hold = wakeResponse.HoldTimeout.Duration.String()
	}
	return d
}

func explainAck(r *api.MinecraftRoute, ref gwapiv1.ParentReference) parentPrediction {
	d := parentPrediction{Ref: ref}
	for _, p := range r.Status.Parents {
		if p.ControllerName != api.ControllerName || !routing.SameParent(p.ParentRef, ref, r.Namespace) {
			continue
		}
		if c := meta.FindStatusCondition(p.Conditions, api.RouteConditionProgrammed); c != nil {
			d.Programmed = string(c.Status)
			d.ObservedGeneration = &c.ObservedGeneration
			known := c.Status == metav1.ConditionTrue || c.Status == metav1.ConditionFalse
			d.Acknowledged = new(known && c.ObservedGeneration == r.Generation)
			break
		}
	}
	return d
}
