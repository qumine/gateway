package gateway

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// TestManifests applies every manifest in config/ with a server-side dry
// run, so schema errors fail the suite, checks the labels the operator's
// NetworkPolicies rely on, and that flags patched into a Deployment stay.
func TestManifests(t *testing.T) {
	needEnvtest(t)
	root := "config"
	// The optional collector policy must stay out of the default installation.
	files := []string{filepath.Join(root, "samples", "monitoring-policy.yaml")}
	for _, dir := range []string{root, filepath.Join(root, "samples")} {
		var k struct{ Resources []string }
		raw, err := os.ReadFile(filepath.Join(dir, "kustomization.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(raw, &k); err != nil {
			t.Fatal(err)
		}
		for _, r := range k.Resources {
			files = append(files, filepath.Join(dir, r))
		}
	}
	deployments := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
		for {
			u := &unstructured.Unstructured{}
			if err := dec.Decode(&u.Object); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatalf("%s: %v", f, err)
			}
			if len(u.Object) == 0 {
				continue
			}
			if err := k8s.Apply(ctx, client.ApplyConfigurationFromUnstructured(u.DeepCopy()), client.FieldOwner("manifest-test"), client.ForceOwnership, client.DryRunAll); err != nil {
				t.Errorf("%s: %s %s: %v", f, u.GetKind(), u.GetName(), err)
			}
			if u.GetKind() == "Deployment" {
				deployments++
				labels, _, _ := unstructured.NestedStringMap(u.Object, "spec", "template", "metadata", "labels")
				if labels["gateway.networking.k8s.io/gateway-name"] == "" {
					t.Errorf("%s: Pods lack the gateway-name label", f)
				}
				patchedArgsStay(t, f, u)
			}
		}
	}
	if deployments == 0 {
		t.Error("no Deployment in config/")
	}
}

// patchedArgsStay applies a Deployment as make gateway-deploy does, patches
// flags into its container's args and applies it
// again: the apply must keep them, not conflict over the args.
func patchedArgsStay(t *testing.T, file string, u *unstructured.Unstructured) {
	t.Helper()
	apply := func() error {
		return k8s.Apply(ctx, client.ApplyConfigurationFromUnstructured(u.DeepCopy()), client.FieldOwner("kubectl"))
	}
	if err := apply(); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	defer func() { _ = k8s.Delete(ctx, u.DeepCopy()) }()
	patch := `[{"op":"add","path":"/spec/template/spec/containers/0/args","value":["--max-held-connections=10"]}]`
	if err := k8s.Patch(ctx, u.DeepCopy(), client.RawPatch(types.JSONPatchType, []byte(patch)), client.FieldOwner("kubectl-patch")); err != nil {
		t.Fatalf("%s: patching the args: %v", file, err)
	}
	if err := apply(); err != nil {
		t.Fatalf("%s: applying after a patch of the args: %v", file, err)
	}
	var d appsv1.Deployment
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(u), &d); err != nil {
		t.Fatal(err)
	}
	if args := d.Spec.Template.Spec.Containers[0].Args; !slices.Equal(args, []string{"--max-held-connections=10"}) {
		t.Errorf("%s: args after the apply = %q, want the patched ones", file, args)
	}
}
