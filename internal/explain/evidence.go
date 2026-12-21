package explain

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	coordinationv1 "k8s.io/api/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/qumine/gateway/replica"
)

type replicaEvidence struct {
	Namespace string          `json:"namespace"`
	Caveat    string          `json:"caveat"`
	Items     []leaseEvidence `json:"items"`
}

type leaseEvidence struct {
	Lease     string `json:"lease"`
	Watermark string `json:"watermark"`
	Port      string `json:"port"`
}

func (q explainQuery) readReplicas(ctx context.Context, reader client.Reader, rv string) (*replicaEvidence, error) {
	var list coordinationv1.LeaseList
	scope := replica.ScopeFor(q.opts.Gateway)
	if err := reader.List(ctx, &list, client.InNamespace(q.leaseNamespace), client.MatchingLabels{replica.LabelReplicaScope: scope.Hash}); err != nil {
		return nil, err
	}
	d := &replicaEvidence{
		Namespace: q.leaseNamespace,
		Caveat:    "Snapshot only. Liveness and generation lag are unknown. Status writes can advance the route resourceVersion.",
		Items:     make([]leaseEvidence, 0, len(list.Items)),
	}
	version, versionErr := strconv.ParseUint(rv, 10, 64)
	for i := range list.Items {
		l := &list.Items[i]
		item := leaseEvidence{Lease: l.Name, Watermark: "unknown", Port: "unknown"}
		wm, err := strconv.ParseUint(l.Annotations[replica.AnnotationWatermark], 10, 64)
		if versionErr == nil && version > 0 && err == nil {
			item.Watermark = "coversCurrentVersion"
			if wm < version {
				item.Watermark = "belowCurrentVersion"
			}
		}
		if ports, ok := l.Annotations[replica.AnnotationOpenPorts]; ok {
			item.Port = reportedPort(ports, q.port)
		}
		d.Items = append(d.Items, item)
	}
	slices.SortFunc(d.Items, func(a, b leaseEvidence) int { return cmp.Compare(a.Lease, b.Lease) })
	return d, nil
}

func reportedPort(ports string, want int32) string {
	if ports == "" {
		return "missing"
	}
	result := "missing"
	for s := range strings.SplitSeq(ports, ",") {
		port, err := strconv.ParseUint(s, 10, 16)
		if err != nil || port == 0 {
			return "unknown"
		}
		if int32(port) == want {
			result = "open"
		}
	}
	return result
}
