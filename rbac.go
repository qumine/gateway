package gateway

// The gateway reads routes, Gateways and backends cluster-wide and writes
// only status. Leases (replica watermarks and the status writer election)
// live in the gateway's own namespace.
//
// +kubebuilder:rbac:groups=gateway.qumine.io,resources=minecraftroutes,verbs=get;list;watch
// +kubebuilder:rbac:groups=gateway.qumine.io,resources=minecraftroutes/status,verbs=patch
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=gateways;gatewayclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=gateways/status;gatewayclasses/status,verbs=patch
// +kubebuilder:rbac:groups="",resources=services;namespaces,verbs=get;list;watch
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete,namespace=qumine-system
