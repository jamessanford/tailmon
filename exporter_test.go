package main

import (
	"testing"
)

func TestNewExporter_Basic(t *testing.T) {
	ep, err := newExporter("node-exporter:9100")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ep.name != "node-exporter" {
		t.Errorf("name: got %q, want %q", ep.name, "node-exporter")
	}
	if ep.port != 9100 {
		t.Errorf("port: got %d, want %d", ep.port, 9100)
	}
}

func TestNewExporter_MissingColon(t *testing.T) {
	_, err := newExporter("node-exporter")
	if err == nil {
		t.Fatal("expected error for missing colon, got nil")
	}
}

func TestNewExporter_InvalidPort(t *testing.T) {
	_, err := newExporter("node-exporter:notaport")
	if err == nil {
		t.Fatal("expected error for non-numeric port, got nil")
	}
}

func TestNewExporter_TailscaleNodeName(t *testing.T) {
	ep, err := newExporter("node-exporter:9100")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	name := ep.TailscaleNodeName()
	prefix := "tailmon/node-exporter/"
	if len(name) <= len(prefix) || name[:len(prefix)] != prefix {
		t.Errorf("TailscaleNodeName: got %q, want prefix %q", name, prefix)
	}
}
