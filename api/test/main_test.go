// Package test installs the generated CRDs into a real kube-apiserver
// (envtest) and checks that the schemas, defaults and CEL rules behave as
// documented. Run it with `make test`.
package test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

const namespace = "qumine-test"

var (
	scheme = runtime.NewScheme()
	k8s    client.Client
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		fmt.Println("KUBEBUILDER_ASSETS is not set; skipping envtest (make test sets it)")
		return 0
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "charts", "gateway", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	// A CEL rule that does not compile or exceeds the cost budget makes CRD
	// installation fail here.
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "starting envtest: %v\n", err)
		return 1
	}
	defer func() { _ = env.Stop() }()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, gatewayv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			panic(err)
		}
	}
	k8s, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		panic(err)
	}
	if err := k8s.Create(context.Background(), &corev1.Namespace{Name: namespace}); err != nil {
		panic(err)
	}
	return m.Run()
}

// object parses a YAML manifest.
func object(t *testing.T, manifest string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(manifest), &u.Object); err != nil {
		t.Fatalf("parsing manifest: %v", err)
	}
	return u
}

// variant parses manifest, renames the object and applies f to it.
func variant(t *testing.T, manifest, name string, f func(obj map[string]any)) *unstructured.Unstructured {
	t.Helper()
	u := object(t, manifest)
	u.SetName(name)
	if f != nil {
		f(u.Object)
	}
	return u
}

// mustCreate creates u, fails the test if the API server rejects it, and
// deletes it when the test ends.
func mustCreate(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	if err := k8s.Create(t.Context(), u); err != nil {
		t.Fatalf("expected %s to be accepted, got: %v", u.GetName(), err)
	}
	deleteWhenDone(t, u)
	return u
}

// deleteWhenDone deletes obj when the test ends. t.Context() is canceled
// before cleanups run, so the delete gets its own bounded context.
func deleteWhenDone(t *testing.T, obj client.Object) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = k8s.Delete(ctx, obj)
	})
}

// expectRejected asserts that creating u fails as Invalid with a message
// containing each of wants.
func expectRejected(t *testing.T, u *unstructured.Unstructured, wants ...string) {
	t.Helper()
	err := k8s.Create(t.Context(), u)
	if err == nil {
		_ = k8s.Delete(t.Context(), u)
	}
	for _, want := range wants {
		expectInvalid(t, err, want)
	}
}

// expectInvalid asserts that err is an Invalid error whose message contains want.
func expectInvalid(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected the API server to reject the object with %q, but it was accepted", want)
	}
	if !apierrors.IsInvalid(err) {
		t.Fatalf("expected an Invalid error containing %q, got: %v", want, err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error to contain %q, got: %v", want, err)
	}
}

// refetch reads the stored version of u.
func refetch(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	fresh := &unstructured.Unstructured{}
	fresh.SetGroupVersionKind(u.GroupVersionKind())
	if err := k8s.Get(t.Context(), client.ObjectKeyFromObject(u), fresh); err != nil {
		t.Fatalf("reading %s: %v", u.GetName(), err)
	}
	return fresh
}

// mutateStatus applies f to the stored version of u and updates its status
// subresource.
func mutateStatus(t *testing.T, u *unstructured.Unstructured, f func(obj map[string]any)) error {
	t.Helper()
	fresh := refetch(t, u)
	f(fresh.Object)
	return k8s.Status().Update(t.Context(), fresh)
}

// set sets a nested field, creating intermediate maps.
func set(obj map[string]any, value any, path ...string) {
	if err := unstructured.SetNestedField(obj, value, path...); err != nil {
		panic(err)
	}
}

// remove deletes a nested field.
func remove(obj map[string]any, path ...string) {
	unstructured.RemoveNestedField(obj, path...)
}

// get reads an object into a typed struct, which also checks that the Go
// types round-trip what the API server stored.
func get(t *testing.T, u *unstructured.Unstructured, into client.Object) {
	t.Helper()
	if err := k8s.Get(t.Context(), client.ObjectKeyFromObject(u), into); err != nil {
		t.Fatalf("reading typed object: %v", err)
	}
}
