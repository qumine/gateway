package routing

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

func scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(gatewayv1alpha1.AddToScheme(s))
	utilruntime.Must(gwapiv1.Install(s))
	return s
}

// gatedCache holds each snapshot build until release lets it list.
type gatedCache struct {
	*informertest.FakeInformers
	gate chan struct{}
}

func (c *gatedCache) List(ctx context.Context, list client.ObjectList, _ ...client.ListOption) error {
	if _, first := list.(*gwapiv1.GatewayClassList); first {
		select {
		case <-c.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// TestWaitForBuild checks that the barrier's wait for a snapshot ends only
// with one whose build started after the wait did: a build already running
// may read a cache that had not caught up.
func TestWaitForBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scheme()
		utilruntime.Must(metav1.AddMetaToScheme(s))
		c := &gatedCache{FakeInformers: &informertest.FakeInformers{Scheme: s}, gate: make(chan struct{})}
		tr := NewWatcher(c, Options{ControllerName: gatewayv1alpha1.ControllerName}, func(*Snapshot) {}, slog.New(slog.DiscardHandler))
		go func() { _ = tr.Start(t.Context()) }()
		synctest.Wait() // the first build waits to list
		done := make(chan error, 1)
		go func() { done <- tr.WaitForBuild(t.Context()) }()
		synctest.Wait()

		c.gate <- struct{}{}
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("the wait ended with a build that started before it: %v", err)
		default:
		}
		c.gate <- struct{}{}
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Error("the wait did not end with the build that started after it")
		}
	})
}
