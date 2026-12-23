package main

import (
	"io"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/go-logr/logr"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

func getenv(k string) string {
	if k == "POD_NAME" {
		return "gateway-0"
	}
	return ""
}

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestBedrockAdvertiseAddresses(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want []netip.Addr
	}{
		{"unset", nil, nil},
		{"list", []string{"--bedrock-advertise-addresses=203.0.113.7, 2001:db8::7"}, addrs("203.0.113.7", "2001:db8::7")},
		{"later clears", []string{"--bedrock-advertise-addresses=203.0.113.7", "--bedrock-advertise-addresses="}, nil},
	} {
		o, _, _, err := parseFlags(c.args, getenv)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !slices.Equal(o.BedrockAdvertiseAddresses, c.want) {
			t.Errorf("%s: addresses = %v, want %v", c.name, o.BedrockAdvertiseAddresses, c.want)
		}
	}

	o, _, _, err := parseFlags([]string{"--bedrock-advertise-port=30132"}, getenv)
	if err != nil || o.BedrockAdvertisePort != 30132 {
		t.Fatalf("advertise port = %d, err = %v", o.BedrockAdvertisePort, err)
	}

	o, _, _, err = parseFlags([]string{"--bedrock-max-sessions-per-ip=500"}, getenv)
	if err != nil || o.BedrockMaxSessionsPerIP != 500 {
		t.Fatalf("sessions per IP = %d, err = %v", o.BedrockMaxSessionsPerIP, err)
	}

	var many []string
	for i := range 17 {
		many = append(many, netip.AddrFrom4([4]byte{203, 0, 113, byte(i + 1)}).String())
	}
	for _, bad := range []string{
		"--bedrock-advertise-addresses=gateway.example.com",
		"--bedrock-advertise-addresses=203.0.113.7/32",
		"--bedrock-advertise-addresses=203.0.113.7,203.0.113.7",
		"--bedrock-advertise-addresses=fe80::1%eth0",
		"--bedrock-advertise-addresses=0.0.0.0",
		"--bedrock-advertise-addresses=" + strings.Join(many, ","),
		"--bedrock-advertise-port=-1",
		"--bedrock-advertise-port=65536",
		"--bedrock-max-sessions=0",
		"--bedrock-max-sessions-per-ip=0",
	} {
		if _, _, _, err := parseFlags([]string{bad}, getenv); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

// The shipped Deployment's command parses, with the advertise addresses
// patched into its args as in docs/manifests.md.
func TestDeploymentCommandParses(t *testing.T) {
	data, err := os.ReadFile("../../config/gateway/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	if err := yaml.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	command := d.Spec.Template.Spec.Containers[0].Command
	if len(command) < 2 || command[0] != "/gateway" {
		t.Fatalf("command = %q", command)
	}
	o, _, _, err := parseFlags(append(command[1:], "--bedrock-advertise-addresses=203.0.113.7"), getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.BedrockAdvertiseAddresses, addrs("203.0.113.7")) {
		t.Errorf("addresses = %v", o.BedrockAdvertiseAddresses)
	}
	if o, _, _, err = parseFlags(command[1:], getenv); err != nil || o.BedrockAdvertiseAddresses != nil {
		t.Errorf("without args: %v, %v", o.BedrockAdvertiseAddresses, err)
	}
}

func TestKubernetesVerbosity(t *testing.T) {
	for _, tc := range []struct {
		flag string
		want int
	}{
		{"--zap-log-level=info", 0}, {"--zap-devel", 1}, {"--zap-log-level=debug", 1},
		{"--zap-log-level=1", 1}, {"--zap-log-level=3", 3}, {"--zap-log-level=5", 5},
	} {
		_, l, _, err := parseFlags([]string{tc.flag}, getenv)
		if err != nil {
			t.Fatal(err)
		}
		kube := logr.FromSlogHandler(l.kubernetesHandler(io.Discard))
		if !kube.V(tc.want).Enabled() || kube.V(tc.want+1).Enabled() {
			t.Errorf("%s: expected Kubernetes verbosity %d", tc.flag, tc.want)
		}
		if l.handler(io.Discard).Enabled(t.Context(), slog.LevelDebug) != (tc.want > 0) {
			t.Errorf("%s: wrong application verbosity", tc.flag)
		}
	}
}

func TestTrustedJavaProxies(t *testing.T) {
	const flag = "--java-proxy-v2-trusted-cidrs="
	o, _, _, err := parseFlags([]string{flag + "192.0.2.0/24, 2001:db8::/32"}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.TrustedJavaProxies, []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/32")}) {
		t.Fatal(o.TrustedJavaProxies)
	}
	o, _, _, err = parseFlags([]string{flag + "192.0.2.0/24,2001:db8::/32", flag + "192.0.2.7/32"}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.TrustedJavaProxies, []netip.Prefix{netip.MustParsePrefix("192.0.2.7/32")}) {
		t.Errorf("trusted proxies after override = %v, want only 192.0.2.7/32", o.TrustedJavaProxies)
	}
	for _, value := range []string{"", "192.0.2.1", "192.0.2.1/24", "0.0.0.0/0", "::/0", "192.0.2.0/24,"} {
		if _, _, _, err := parseFlags([]string{flag + value}, getenv); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
}
