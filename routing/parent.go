package routing

import (
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// ParentGateway returns the Gateway a parentRef names, or false for other
// kinds.
func ParentGateway(ref gwapiv1.ParentReference, routeNamespace string) (types.NamespacedName, bool) {
	if (ref.Group != nil && *ref.Group != gwapiv1.GroupName) || (ref.Kind != nil && *ref.Kind != "Gateway") {
		return types.NamespacedName{}, false
	}
	ns := routeNamespace
	if ref.Namespace != nil && *ref.Namespace != "" {
		ns = string(*ref.Namespace)
	}
	return types.NamespacedName{Namespace: ns, Name: string(ref.Name)}, true
}

// SameParent reports whether two parentRefs of a route name the same
// attachment, with Gateway API defaults applied.
func SameParent(a, b gwapiv1.ParentReference, routeNamespace string) bool {
	ga, oka := ParentGateway(a, routeNamespace)
	gb, okb := ParentGateway(b, routeNamespace)
	return oka && okb && ga == gb && ptrValue(a.SectionName) == ptrValue(b.SectionName) && ptrValue(a.Port) == ptrValue(b.Port)
}

func ptrValue[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
