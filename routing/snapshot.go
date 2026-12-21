// Package routing turns Gateways, MinecraftRoutes, Services and
// EndpointSlices into an immutable Snapshot: the sockets to open, the
// hostname table of each port, and the status every object should have.
// Watcher rebuilds it from the informer cache.
package routing

import (
	"net/netip"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

// RouteRef identifies one incarnation of a route.
type RouteRef struct {
	types.NamespacedName
	UID types.UID
}

// Snapshot is one consistent view of the configuration. It is never
// modified after Build returns.
type Snapshot struct {
	Ports map[int32]*Port
	// Bindings are the routes served on at least one listener.
	Bindings map[types.NamespacedName]*Binding
	// Classes, Gateways and Routes hold the desired status of the objects
	// this gateway serves: routes with a parent Gateway served here.
	Classes  map[string]*ClassResult
	Gateways map[types.NamespacedName]*GatewayResult
	Routes   map[types.NamespacedName]*RouteResult

	// RouteWatermark is the highest MinecraftRoute resourceVersion in the
	// input. Every route change up to it is reflected in the snapshot.
	RouteWatermark uint64
	// ProgrammedPending reports a served route whose Programmed condition
	// does not yet acknowledge its generation.
	ProgrammedPending bool
}

// Port groups listeners under the single Gateway and protocol that own this port.
type Port struct {
	Key      int32
	Protocol gwapiv1.ProtocolType
	Gateway  types.NamespacedName
	// Listeners sharing the port, most specific hostname first.
	Listeners []*ListenerTable
}

// ListenerTable maps hostnames to routes on one listener.
type ListenerTable struct {
	Name     gwapiv1.SectionName
	Hostname string
	exact    map[string]*Binding
	wildcard map[string]*Binding // by suffix, without "*."
}

func newListenerTable(name gwapiv1.SectionName, h string) *ListenerTable {
	return &ListenerTable{Name: name, Hostname: h,
		exact: map[string]*Binding{}, wildcard: map[string]*Binding{}}
}

func (t *ListenerTable) owner(h string) *Binding {
	if isWildcard(h) {
		return t.wildcard[wildcardSuffix(h)]
	}
	return t.exact[h]
}

func (t *ListenerTable) claim(h string, b *Binding) {
	if isWildcard(h) {
		t.wildcard[wildcardSuffix(h)] = b
	} else {
		t.exact[h] = b
	}
}

// lookup finds the route for a concrete hostname: an exact hostname, else
// the wildcard with the longest suffix. A wildcard needs a label of its own.
func (t *ListenerTable) lookup(host string) (*Binding, string) {
	if b := t.exact[host]; b != nil {
		return b, host
	}
	for rest := host; ; {
		i := strings.IndexByte(rest, '.')
		if i <= 0 {
			return nil, ""
		}
		rest = rest[i+1:]
		if b := t.wildcard[rest]; b != nil {
			return b, rest
		}
	}
}

const maxHostname = 253

// Lookup returns the route serving host on a port, or nil. The listener
// with the most specific matching hostname decides, as in Gateway API.
func (s *Snapshot) Lookup(k int32, host string) *Binding {
	_, b, _ := s.lookup(k, host)
	return b
}

// LookupListener returns the deciding listener even if it has no route
// for host. A less specific listener never gets a second chance.
// The pattern is the effective route hostname after listener intersection.
func (s *Snapshot) LookupListener(k int32, host string) (*ListenerTable, *Binding, string) {
	t, b, pattern := s.lookup(k, host)
	if b != nil && pattern != host {
		pattern = "*." + pattern
	}
	return t, b, pattern
}

// Return the bare suffix for wildcard matches to keep Lookup allocation-free.
func (s *Snapshot) lookup(k int32, host string) (*ListenerTable, *Binding, string) {
	if s == nil || host == "" || len(host) > maxHostname {
		return nil, nil, ""
	}
	p := s.Ports[k]
	if p == nil {
		return nil, nil, ""
	}
	for _, t := range p.Listeners {
		if t.Hostname == "" || hostnameMatches(t.Hostname, host) {
			b, pattern := t.lookup(host)
			return t, b, pattern
		}
	}
	return nil, nil, ""
}

// Binding is what the data plane needs to serve a route.
type Binding struct {
	Route         RouteRef
	Backend       *Backend
	ProxyProtocol gatewayv1alpha1.ProxyProtocol
	Unavailable   *gatewayv1alpha1.UnavailableResponse
	Drain         bool
	// Voice pairs the agent's TCP registration stream with its UDP bridge.
	// Only explicitly attached voice ports may use those registrations.
	Voice          *Backend
	VoiceListeners []int32
	// Bedrock pairs signaling and media endpoints by index when bedrockPort is set.
	Bedrock          *Backend
	ActivityInterval time.Duration
	// ReportSequence is status.activity.reportSequence in the build input.
	ReportSequence int64
}

// VoicePaired reports whether voice control endpoint i has both a media
// target and a ready Java endpoint at the same address.
func (b *Binding) VoicePaired(i int) bool {
	addr := b.Voice.Endpoints[i].Addr()
	return i < len(b.Voice.Media) && b.Voice.Media[i].Addr() == addr && slices.ContainsFunc(b.Backend.Endpoints, func(a netip.AddrPort) bool { return a.Addr() == addr })
}

// Backend is a route's backend Service port, resolved to the ready
// endpoints with their target port.
type Backend struct {
	Resolved  bool
	Reason    gwapiv1.RouteConditionReason
	Message   string
	Endpoints []netip.AddrPort
	// Media holds, for a paired backend, the UDP target of each endpoint
	// at the same index; nil for a Java backend.
	Media []netip.AddrPort
}

// ClassResult tracks the generation used to compute GatewayClass status.
type ClassResult struct {
	Name       string
	Generation int64
}

// GatewayResult includes rejected listeners so the writer can report conflicts even without a socket.
type GatewayResult struct {
	Key        types.NamespacedName
	UID        types.UID
	Class      string
	Generation int64
	Accepted   Condition
	Listeners  []*ListenerResult
}

// Condition holds the routing decision. The status writer supplies generation and transition time.
type Condition struct {
	Status  bool
	Reason  string
	Message string
}

// ListenerResult records attachment before the data plane reports bind success.
type ListenerResult struct {
	Name           gwapiv1.SectionName
	Port           int32
	Protocol       gwapiv1.ProtocolType
	SupportedKinds []gwapiv1.RouteGroupKind
	Accepted       Condition
	ResolvedRefs   Condition
	Conflicted     Condition
	AttachedRoutes int32
	// Serving is true when the listener gets a socket; whether it is open
	// is up to the data plane.
	Serving bool
}

// RouteResult covers only the parents in this replica's scope.
type RouteResult struct {
	Route        RouteRef
	Generation   int64
	ResolvedRefs Condition
	Parents      []ParentResult
}

// ParentResult separates successful attachment from the ports that can actually serve the route.
type ParentResult struct {
	Ref      gwapiv1.ParentReference
	Accepted Condition
	// Conflicted are spec hostnames an older route keeps on a listener of
	// this parent.
	Conflicted []gwapiv1.Hostname
	// Ports are those on which lookup reaches a listener of this parent for
	// at least one hostname of the route; none when it is not served.
	Ports []int32
	// Backends maps each served protocol's availability condition type to its current value.
	Backends map[string]Condition
}
