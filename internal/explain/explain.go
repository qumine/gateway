// Package explain predicts Minecraft routing from read-only Kubernetes queries.
package explain

import (
	"cmp"
	"context"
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
	opts       routing.Options
	host       string
	protocol   gwapiv1.ProtocolType
	port       int32
	wakePolicy string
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
	bedrock := fs.Bool("bedrock-enabled", true, "Assume Bedrock advertise addresses are configured.")
	protocol := fs.String("protocol", "java", "Client protocol (java or bedrock).")
	fs.Func("port", "Listener port (Java 25565, Bedrock 19132).", func(value string) error {
		port, err := strconv.ParseUint(value, 10, 16)
		if err != nil || port == 0 {
			return errors.New("port must be between 1 and 65535")
		}
		q.port = int32(port)
		return nil
	})
	fs.StringVar(&o.BedrockWakePolicy, "bedrock-wake-policy", o.BedrockWakePolicy, "Assume OnJoin, OnDiscovery or Disabled.")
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
	scope, err := o.Validate()
	if err != nil {
		return q, err
	}
	q.opts = routing.Options{ControllerName: api.ControllerName, Gateway: scope, Bedrock: *bedrock}
	q.wakePolicy = cmp.Or(o.BedrockWakePolicy, dataplane.OnJoin)
	switch strings.ToLower(*protocol) {
	case "java":
		q.protocol = api.ListenerProtocol
		q.port = cmp.Or(q.port, 25565)
	case "bedrock":
		q.protocol = api.ListenerProtocolBedrock
		q.port = cmp.Or(q.port, 19132)
	default:
		return q, errors.New("protocol must be java or bedrock")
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
	q.explain(out, *in)
	return nil
}

func (q explainQuery) explain(out io.Writer, in routing.Input) {
	s := routing.Build(q.opts, in)
	scope := "all managed Gateways"
	if q.opts.Gateway != nil {
		scope = q.opts.Gateway.String()
	}
	fmt.Fprintf(out, "Prediction for %s on %s port %d (scope %s)\n", q.host, q.protocol, q.port, scope)
	fmt.Fprintf(out, "Assumed Bedrock support=%t\n", q.opts.Bedrock)
	p := s.Ports[q.port]
	if p == nil {
		fmt.Fprintln(out, "No serving listener on this port in scope.")
		for i := range in.Gateways {
			result := s.Gateways[client.ObjectKeyFromObject(&in.Gateways[i])]
			if result == nil {
				continue
			}
			for _, l := range result.Listeners {
				if l.Port == q.port {
					fmt.Fprintln(out, result.Key, l.Name, result.Accepted.Message, l.Accepted.Message, l.Conflicted.Message)
				}
			}
		}
		return
	}
	fmt.Fprintf(out, "Gateway %s owns port %d (%s)\n", p.Gateway, p.Key, p.Protocol)
	if p.Protocol != q.protocol {
		fmt.Fprintln(out, "Protocol mismatch")
		return
	}
	listener, b, pattern := s.LookupListener(q.port, q.host)
	if listener == nil {
		fmt.Fprintln(out, "No listener hostname matches")
		return
	}
	fmt.Fprintf(out, "Most specific listener %s (hostname %s)\n", listener.Name, cmp.Or(listener.Hostname, "*"))
	if b == nil {
		fmt.Fprintln(out, "No matching route on this listener. No fallback to other listeners.")
		return
	}
	for i := range in.Routes {
		r := &in.Routes[i]
		if client.ObjectKeyFromObject(r) != b.Route.NamespacedName {
			continue
		}
		fmt.Fprintf(out, "MinecraftRoute %s generation %d matches %s\n", b.Route.NamespacedName, r.Generation, pattern)
		fmt.Fprintln(out, "Route precedence: exact hostname, then longest wildcard suffix. Older routes win ties.")
		q.backend(out, r, b)
		for _, parent := range s.Routes[b.Route.NamespacedName].Parents {
			gw, _ := routing.ParentGateway(parent.Ref, r.Namespace)
			if gw == p.Gateway && slices.Contains(parent.Ports, q.port) && (parent.Ref.SectionName == nil || *parent.Ref.SectionName == listener.Name) {
				explainAck(out, r, parent.Ref)
			}
		}
		return
	}
}

func (q explainQuery) backend(out io.Writer, r *api.MinecraftRoute, b *routing.Binding) {
	be, port := b.Backend, r.Spec.BackendRef.Port
	if q.protocol == api.ListenerProtocolBedrock {
		be, port = b.Bedrock, *r.Spec.BedrockPort
	}
	fmt.Fprintf(out, "Service %s/%s:%d resolved=%t ready endpoints=%d drain=%t\n", r.Namespace, r.Spec.BackendRef.Name, port, be.Resolved, len(be.Endpoints), b.Drain)
	if !be.Resolved {
		fmt.Fprintln(out, be.Reason, be.Message)
	}
	if b.Drain || len(be.Endpoints) == 0 {
		fmt.Fprintln(out, "Unavailable for new connections")
	} else {
		fmt.Fprintln(out, "Eligible for forwarding (reachability untested)")
	}
	wake := b.Unavailable != nil && b.Unavailable.WakeOnJoin
	if q.protocol == api.ListenerProtocolBedrock {
		fmt.Fprintf(out, "If unavailable (%s): wake on join=%t discovery=%t, no hold\n", q.wakePolicy, wake && q.wakePolicy != dataplane.Disabled, wake && q.wakePolicy == dataplane.OnDiscovery)
		return
	}
	hold := "disabled"
	if b.Unavailable != nil && b.Unavailable.HoldTimeout != nil && b.Unavailable.HoldTimeout.Duration > 0 {
		hold = b.Unavailable.HoldTimeout.Duration.String()
	}
	fmt.Fprintf(out, "If unavailable: wake on login/transfer=%t, status ping never wakes, hold=%s (subject to client support and capacity)\n", wake, hold)
}

func explainAck(out io.Writer, r *api.MinecraftRoute, ref gwapiv1.ParentReference) {
	fmt.Fprintf(out, "Observed parent %s", ref.Name)
	if ref.SectionName != nil {
		fmt.Fprintf(out, " section=%s", *ref.SectionName)
	}
	if ref.Port != nil {
		fmt.Fprintf(out, " port=%d", *ref.Port)
	}
	for _, p := range r.Status.Parents {
		if p.ControllerName != api.ControllerName || !routing.SameParent(p.ParentRef, ref, r.Namespace) {
			continue
		}
		if c := meta.FindStatusCondition(p.Conditions, api.RouteConditionProgrammed); c != nil {
			fmt.Fprintf(out, " Programmed=%s observedGeneration=%d acknowledged=%t\n", c.Status, c.ObservedGeneration, c.ObservedGeneration == r.Generation)
			return
		}
	}
	fmt.Fprintln(out, " Programmed missing, acknowledgement unknown")
}
