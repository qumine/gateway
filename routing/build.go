package routing

import (
	"cmp"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

// RouteKind is the route kind listeners of Minecraft protocols accept.
var RouteKind = gwapiv1.RouteGroupKind{
	Group: new(gwapiv1.Group(gatewayv1alpha1.GroupName)),
	Kind:  "MinecraftRoute",
}

// Options limits the Gateway API resources and listeners a replica can serve.
type Options struct {
	// ControllerName selects the GatewayClasses served.
	ControllerName gwapiv1.GatewayController
	// Gateway restricts the snapshot to one Gateway; nil serves all
	// Gateways of the classes.
	Gateway *types.NamespacedName
	// Bedrock reports whether the gateway has addresses to advertise to
	// Bedrock clients (--bedrock-advertise-addresses). Without them,
	// gateway.qumine.io/Bedrock listeners are not accepted.
	Bedrock bool
}

// Manages applies the same Gateway scope to route selection and status writes.
func (o Options) Manages(gw types.NamespacedName) bool {
	return o.Gateway == nil || *o.Gateway == gw
}

// Input is everything Build reads.
type Input struct {
	Classes  []gwapiv1.GatewayClass
	Gateways []gwapiv1.Gateway
	Routes   []gatewayv1alpha1.MinecraftRoute
	// Services and EndpointSlices referenced by routes, keyed by Service.
	Services        map[types.NamespacedName]*corev1.Service
	EndpointSlices  map[types.NamespacedName][]discoveryv1.EndpointSlice
	NamespaceLabels map[string]map[string]string
}

// Build computes a snapshot. It does not modify or keep its input.
func Build(opts Options, in Input) *Snapshot {
	return build(opts, in, validJavaIcon)
}

func build(opts Options, in Input, validIcon func(string) bool) *Snapshot {
	s := &Snapshot{
		Ports:    map[int32]*Port{},
		Classes:  map[string]*ClassResult{},
		Gateways: map[types.NamespacedName]*GatewayResult{},
	}
	for i := range in.Classes {
		c := &in.Classes[i]
		if c.Spec.ControllerName == opts.ControllerName {
			s.Classes[c.Name] = &ClassResult{Generation: c.Generation}
		}
	}

	var gateways []*gwapiv1.Gateway
	for i := range in.Gateways {
		g := &in.Gateways[i]
		key := client.ObjectKeyFromObject(g)
		if s.Classes[string(g.Spec.GatewayClassName)] == nil || !opts.Manages(key) {
			continue
		}
		gateways = append(gateways, g)
	}
	slices.SortFunc(gateways, func(a, b *gwapiv1.Gateway) int { return olderFirst(&a.ObjectMeta, &b.ObjectMeta) })

	states := map[types.NamespacedName]*gatewayState{}
	for _, g := range gateways {
		st := buildGateway(opts, g, s.Ports)
		states[st.res.Key] = st
		s.Gateways[st.res.Key] = st.res
	}
	for _, p := range s.Ports {
		slices.SortStableFunc(p.Listeners, func(a, b *ListenerTable) int {
			return cmp.Compare(hostnameSpecificity(b.Hostname), hostnameSpecificity(a.Hostname))
		})
	}

	// Every route advances the replica barrier, including deletions and
	// routes outside this Gateway's scope. Only contenders need sorting.
	routes := make([]*gatewayv1alpha1.MinecraftRoute, 0, len(in.Routes))
	for i := range in.Routes {
		r := &in.Routes[i]
		if rv, err := strconv.ParseUint(r.ResourceVersion, 10, 64); err == nil && rv > s.RouteWatermark {
			s.RouteWatermark = rv
		}
		if r.DeletionTimestamp == nil && hasServedParent(r, states) {
			routes = append(routes, r)
		}
	}
	slices.SortFunc(routes, func(a, b *gatewayv1alpha1.MinecraftRoute) int {
		return olderFirst(&a.ObjectMeta, &b.ObjectMeta)
	})
	s.Routes = make(map[types.NamespacedName]*RouteResult, len(routes))
	s.Bindings = make(map[types.NamespacedName]*Binding, len(routes))
	for _, r := range routes {
		res, b := buildRoute(r, in, states, validIcon)
		key := client.ObjectKeyFromObject(r)
		s.Routes[key] = res
		if b != nil {
			s.Bindings[key] = b
			for i := range res.Parents {
				p := &res.Parents[i]
				if len(p.Ports) > 0 {
					p.Backends = backendConditions(p.Ports, s.Ports, b)
				}
			}
		}
		if programmedPending(opts, r, res) {
			s.ProgrammedPending = true
		}
	}
	return s
}

func olderFirst(a, b *metav1.ObjectMeta) int {
	return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time),
		cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
}
