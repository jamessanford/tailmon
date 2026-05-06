package main

import (
	"net/netip"
	"testing"
)

func TestEndpointsTailnetSide_Basic(t *testing.T) {
	ip := netip.MustParseAddr("100.64.0.1")
	fields := EndpointCreatorFields{
		exporter: "node-exporter",
		node:     "myhost",
		ips:      []netip.Addr{ip},
		HostName: "tailmon/node-exporter/myhost",
		DNSName:  "tailmon-node-exporter-myhost.ts.example.com",
		Online:   true,
	}
	ep, err := endpointsTailnetSide(fields)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ep == nil {
		t.Fatal("expected endpoint, got nil")
	}
	if ep.Labels["__meta_tailmon_node_name"] != "myhost" {
		t.Errorf("node name: got %q", ep.Labels["__meta_tailmon_node_name"])
	}
	if ep.Labels["__meta_tailmon_exporter_name"] != "node-exporter" {
		t.Errorf("exporter name: got %q", ep.Labels["__meta_tailmon_exporter_name"])
	}
	if len(ep.Targets) != 1 || ep.Targets[0] != "100.64.0.1:80" {
		t.Errorf("targets: got %v", ep.Targets)
	}
}

func TestEndpointsTailnetSide_NoIPs(t *testing.T) {
	fields := EndpointCreatorFields{
		exporter: "node-exporter",
		node:     "myhost",
		ips:      []netip.Addr{},
		DNSName:  "tailmon-node-exporter-myhost.ts.example.com",
	}
	_, err := endpointsTailnetSide(fields)
	if err == nil {
		t.Fatal("expected error for empty IPs, got nil")
	}
}

func TestEndpointsLocalhostSide_Basic(t *testing.T) {
	ip := netip.MustParseAddr("100.64.0.1")
	fields := EndpointCreatorFields{
		exporter: "node-exporter",
		node:     "myhost",
		ips:      []netip.Addr{ip},
		DNSName:  "tailmon-node-exporter-myhost.ts.example.com",
		Online:   true,
	}
	creator := endpointsLocalhostSide("localhost:9083")
	ep, err := creator(fields)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ep == nil {
		t.Fatal("expected endpoint, got nil")
	}
	if len(ep.Targets) != 1 || ep.Targets[0] != "localhost:9083" {
		t.Errorf("targets: got %v", ep.Targets)
	}
	want := "/tailmon/node-exporter/myhost/metrics"
	if ep.Labels["__metrics_path__"] != want {
		t.Errorf("metrics path: got %q, want %q", ep.Labels["__metrics_path__"], want)
	}
}

func TestEndpointsLocalhostSide_Offline(t *testing.T) {
	ip := netip.MustParseAddr("100.64.0.1")
	fields := EndpointCreatorFields{
		exporter: "node-exporter",
		node:     "myhost",
		ips:      []netip.Addr{ip},
		Online:   false,
	}
	creator := endpointsLocalhostSide("localhost:9083")
	ep, err := creator(fields)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ep != nil {
		t.Fatal("expected nil endpoint for offline node")
	}
}

func TestEndpointsLocalhostSide_NoIPs(t *testing.T) {
	fields := EndpointCreatorFields{
		exporter: "node-exporter",
		node:     "myhost",
		ips:      []netip.Addr{},
		Online:   true,
		DNSName:  "tailmon-node-exporter-myhost.ts.example.com",
	}
	creator := endpointsLocalhostSide("localhost:9083")
	_, err := creator(fields)
	if err == nil {
		t.Fatal("expected error for empty IPs, got nil")
	}
}
