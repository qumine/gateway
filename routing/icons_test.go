package routing

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

func testIcon(t testing.TB, i int) string {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 64, 64))
	img.Pix[i] = 255
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func BenchmarkSleepingJavaIcons(b *testing.B) {
	in := baseInput()
	in.Services = make(map[types.NamespacedName]*corev1.Service)
	for i := range 1000 {
		name := fmt.Sprintf("world-%d", i)
		r := route("t1", name, i, []gwapiv1.ParentReference{parent("gw", "java")}, name+".example.com")
		r.Spec.Unavailable = &gatewayv1alpha1.UnavailableResponse{WakeOnJoin: true, JavaIcon: testIcon(b, i)}
		in.Routes = append(in.Routes, r)
		in.Services[key("t1", name)] = &corev1.Service{Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: javaPort, Protocol: corev1.ProtocolTCP}}}}
	}
	b.Run("Build", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			Build(opts, in)
		}
	})
	b.Run("Watcher", func(b *testing.B) {
		w := Watcher{opts: opts}
		w.snapshot(in)
		b.ReportAllocs()
		for b.Loop() {
			w.snapshot(in)
		}
	})
}

func TestWatcherIconChanges(t *testing.T) {
	p := []gwapiv1.ParentReference{parent("gw", "java")}
	in := baseInput(route("t1", "a", 0, p, "a.example.com"), route("t1", "b", 1, p, "b.example.com"))
	icon := testIcon(t, 1)
	for i := range in.Routes {
		in.Routes[i].Spec.Unavailable = &gatewayv1alpha1.UnavailableResponse{JavaIcon: icon, MOTD: "Sleeping"}
	}
	w := Watcher{opts: opts}
	first := w.snapshot(in)
	a := &in.Routes[0]
	a.ResourceVersion = "2"
	a.Status.Activity = &gatewayv1alpha1.RouteActivity{ReportSequence: 7}
	s := w.snapshot(in)
	if s.RouteWatermark != 2 || s.Lookup(javaPort, "a.example.com").ReportSequence != 7 || len(w.icons) != 1 {
		t.Fatal("shared icon obscured status update or was cached twice")
	}
	a.Spec.Drain = true
	a.Generation++
	a.ResourceVersion = "3"
	a.Spec.Unavailable.JavaIcon = icon[:len(icon)-12]
	for range 2 {
		s = w.snapshot(in)
		b := s.Lookup(javaPort, "a.example.com")
		if !b.Drain || s.RouteWatermark != 3 || b.Unavailable.JavaIcon != "" || b.Unavailable.MOTD != "Sleeping" || len(w.icons) != 2 {
			t.Fatalf("invalid replacement: %+v", b)
		}
		if s.Lookup(javaPort, "b.example.com").Unavailable.JavaIcon != icon || first.Lookup(javaPort, "a.example.com").Unavailable.JavaIcon != icon {
			t.Fatal("replacement affected another hostname or previous snapshot")
		}
	}
	replacement := testIcon(t, 2)
	a.Spec.Unavailable.JavaIcon = replacement
	if w.snapshot(in).Lookup(javaPort, "a.example.com").Unavailable.JavaIcon != replacement || len(w.icons) != 2 {
		t.Fatal("valid replacement missing or obsolete icon retained")
	}
	w.snapshot(baseInput())
	if len(w.icons) != 0 {
		t.Fatal("retained deleted route icons")
	}
}
