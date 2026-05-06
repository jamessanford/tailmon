### EXPERIMENTAL

This is likely buggy and was refactored by Claude Code with Claude Sonnet 4.6, based on an earlier design.

- Expose prometheus metrics over a dedicated tailscale "metrics" network.
- No entire machines need to be connected to the tailnet, only the "tailmon" processes.
- Built-in [Prometheus HTTP service discovery](https://prometheus.io/docs/prometheus/latest/http_sd/)

### Get started

0. Build

  ```
  go install github.com/jamessanford/tailmon@latest
  ```

1. Run tailmon on nodes that have exporters

  ```
  node1% tailmon -state . node-exporter:9100
  node2% tailmon -state . node-exporter:9100 postgres-exporter:9817
  ```

2. Run one instance of tailmon -advertise

  ```
  prom-node% tailmon -state /var/lib/tailmon -advertise=localhost:9083
  ```

3. Configure prometheus.yaml

Use HTTP SD to discover which endpoints to monitor:

```
scrape_configs:
  - job_name: 'tailmon'
    scrape_interval: 60s
    http_sd_configs:
    - url: http://localhost:9083
```

Optionally add rewrites to set "job" and "node":

```
    relabel_configs:
      - source_labels: [__meta_tailmon_exporter_name]
        target_label: job
      - source_labels: [__meta_tailmon_node_name]
        target_label: node
```

### Overview

`tailmon` registers hostnames like `tailmon/node-exporter/node1`
  on the tailnet and accepts connections on port 80 to /metrics,
  which it proxies to the correct localhost port.

`tailmon -advertise` exports the list of `tailmon/*` instances in Prometheus HTTP SD format
and uses "__metrics_path__" in the list to give a unique path for each "tailmon"

### Security

Note that all "tailmon" machines on the tailnet can see and scrape metrics
from each other, use ACLs if necessary.

### Diagram

1. tailmon

  ```
  [node-exporter/node1]:80/metrics on the tailnet
    ->
       tailmon
               ->
                  localhost:9100/metrics
  ```

2. tailmon -advertise

  Connects to tailnet, finds `tailmon/*` nodes, exports them
  in [Prometheus HTTP SD](https://prometheus.io/docs/prometheus/latest/http_sd/) format at the advertised location (eg `-advertise=localhost:9083`)

  Example output:
  ```
    [
        {
            "targets": [
                "localhost:9083"
            ],
            "labels": {
                "__metrics_path__": "/tailmon/node-exporter/node1/metrics",
                "__meta_tailmon_exporter_name": "node-exporter",
                "__meta_tailmon_node_name": "node1",
                "__meta_tailscale_dns_name": "tailmon-node-exporter-node1.ts.example.com"
            }
        },
        ...
  ```

### Background

I have services all over that I'd like to pull metrics from securely,
without having to expose the machines themselves on a VPN.

There are likely better ways to do this, such as using VictoriaMetrics,
vector.dev, or otel-collector to push upstream over TLS.
