package main

// Connector mode: discover tailmon peers and serve Prometheus HTTP SD + proxy.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"

	"go.uber.org/zap"
	"tailscale.com/tsnet"
)

const tailmonPrefix = "tailmon/"

type Endpoint struct {
	ip               netip.Addr        // for output sort
	exporterWithNode string            // find by tailmon exporter name
	Targets          []string          `json:"targets"`
	Labels           map[string]string `json:"labels"`
}

type EndpointCreatorFields struct {
	exporter string
	node     string
	ips      []netip.Addr
	HostName string
	DNSName  string
	Online   bool
}

type EndpointCreator func(fields EndpointCreatorFields) (*Endpoint, error)

func endpointsTailnetSide(fields EndpointCreatorFields) (*Endpoint, error) {
	if len(fields.ips) == 0 {
		return nil, fmt.Errorf("%s has no ips", fields.DNSName)
	}
	endpoint := &Endpoint{
		ip:               fields.ips[0],
		exporterWithNode: fields.exporter + "/" + fields.node,
		// Prometheus scrapes all endpoints we provide,
		// so only provide one address per peer.
		Targets: []string{net.JoinHostPort(fields.ips[0].String(), "80")},
		Labels: map[string]string{
			"__meta_tailmon_node_name":     fields.node,
			"__meta_tailmon_exporter_name": fields.exporter,
			"__meta_tailscale_dns_name":    fields.DNSName,
		},
	}
	return endpoint, nil
}

func endpointsLocalhostSide(advertiseAddr string) EndpointCreator {
	return func(fields EndpointCreatorFields) (*Endpoint, error) {
		// TODO: We should probably have a flag that lets people pick if they want to include offline hosts.
		// It's often good to expose offline nodes, because then prometheus "up" can be used.
		// Downside is that it can waste a lot of time on the tailnet trying to reach something unreachable,
		// especially when we have a lot of offline test nodes.
		if !fields.Online {
			return nil, nil
		}
		if len(fields.ips) == 0 {
			return nil, fmt.Errorf("%s has no ips", fields.DNSName)
		}
		return &Endpoint{
			ip:               fields.ips[0],
			exporterWithNode: fields.exporter + "/" + fields.node,
			Targets:          []string{advertiseAddr},
			Labels: map[string]string{
				"__meta_tailmon_node_name":     fields.node,
				"__meta_tailmon_exporter_name": fields.exporter,
				"__meta_tailscale_dns_name":    fields.DNSName,
				"__metrics_path__":             "/" + tailmonPrefix + fields.exporter + "/" + fields.node + "/metrics",
			},
		}, nil
	}
}

func findTailmonEndpoints(ctx context.Context, logger *zap.Logger, tailnet *tsnet.Server, closure EndpointCreator) ([]*Endpoint, error) {
	lc, err := tailnet.LocalClient()
	if err != nil {
		return nil, err
	}

	status, err := lc.Status(ctx)
	if err != nil {
		return nil, err
	}

	var endpoints []*Endpoint

	for _, v := range status.Peer {
		// NOTE: Ideally use Tags or Services to identify the exporters,
		// but that information is not present, so we use the tailmon prefix.
		if !strings.HasPrefix(v.HostName, tailmonPrefix) {
			continue
		}
		if len(v.TailscaleIPs) == 0 {
			continue
		}

		exporter, node, ok := strings.Cut(strings.TrimPrefix(v.HostName, tailmonPrefix), "/")
		if !ok {
			exporter = v.HostName
			node = "unknown"
		}

		endpoint, err := closure(EndpointCreatorFields{
			exporter: exporter,
			node:     node,
			ips:      v.TailscaleIPs,
			HostName: v.HostName,
			DNSName:  v.DNSName,
			Online:   v.Online,
		})
		if err != nil {
			logger.Error("endpointCreator", zap.String("DNSName", v.DNSName), zap.Error(err))
			continue
		}
		if endpoint != nil {
			endpoints = append(endpoints, endpoint)
		}
	}

	sort.SliceStable(endpoints, func(i, j int) bool {
		if endpoints[i].ip != endpoints[j].ip {
			return endpoints[i].ip.Less(endpoints[j].ip)
		}
		return endpoints[i].exporterWithNode < endpoints[j].exporterWithNode
	})

	return endpoints, nil
}

func marshalEndpoints(ctx context.Context, logger *zap.Logger, tailnet *tsnet.Server, closure EndpointCreator) ([]byte, error) {
	endpoints, err := findTailmonEndpoints(ctx, logger, tailnet, closure)
	if err != nil {
		return nil, err
	}
	if endpoints == nil {
		endpoints = []*Endpoint{}
	}
	return json.MarshalIndent(endpoints, "", "    ")
}

func notFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, "tailmon-connector\n")
}

func NewDiscoverHandler(logger *zap.Logger, tailnet *tsnet.Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			notFound(w)
			return
		}

		data, err := marshalEndpoints(r.Context(), logger, tailnet, endpointsTailnetSide)
		if err != nil {
			logger.Error("marshalEndpoints", zap.Error(err))
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, err.Error())
			return
		}

		w.Header().Set("content-type", "application/json; charset=utf-8")
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		// TODO: Add a /metrics endpoint to expose the entire tailnet.
		// (Use Status and WhoIs to export Hostinfo)
		notFound(w)
	})
	return mux
}

func findTailmonHost(ctx context.Context, logger *zap.Logger, tailnet *tsnet.Server, name string, advertiseAddr string) (*netip.Addr, error) {
	ep, err := findTailmonEndpoints(ctx, logger, tailnet, endpointsLocalhostSide(advertiseAddr))
	if err != nil {
		return nil, err
	}
	for _, e := range ep {
		if e.exporterWithNode == name {
			return &e.ip, nil
		}
	}
	return nil, fmt.Errorf("%s not found", name)
}

func newConnectorHandler(logger *zap.Logger, tailnet *tsnet.Server, advertiseAddr string) http.Handler {
	var proxyCache sync.Map // key: IP string → *httputil.ReverseProxy

	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			notFound(w)
			return
		}
		data, err := marshalEndpoints(r.Context(), logger, tailnet, endpointsLocalhostSide(advertiseAddr))
		if err != nil {
			logger.Error("marshalEndpoints", zap.Error(err))
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		w.Header().Set("content-type", "application/json; charset=utf-8")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("/tailmon/", func(w http.ResponseWriter, r *http.Request) {
		fields := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/tailmon/"), "/", 3)
		if len(fields) != 3 || fields[2] != "metrics" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, "invalid path\n")
			return
		}
		name := fields[0] + "/" + fields[1]

		ip, err := findTailmonHost(r.Context(), logger, tailnet, name, advertiseAddr)
		if err != nil {
			logger.Error("findTailmonHost", zap.String("name", name), zap.Error(err))
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, "unavailable on tailnet: %s\n", err)
			return
		}

		key := ip.String()
		var proxy *httputil.ReverseProxy
		if v, ok := proxyCache.Load(key); ok {
			proxy = v.(*httputil.ReverseProxy)
		} else {
			proxy = createProxy(logger, tailnet, ip, name)
			proxyCache.Store(key, proxy)
		}

		mr := r.Clone(r.Context())
		mr.URL.Path = "/metrics"
		proxy.ServeHTTP(w, mr)
	})

	return mux
}

// NOTE: The upstream tsnet http client may not be closing its connection, so we might not want to cache/reuse these.
func createProxy(logger *zap.Logger, tailnet *tsnet.Server, ip *netip.Addr, name string) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort(ip.String(), "80")}
	return newReverseProxy(logger.With(zap.String("peer", name)), target, tailnet.HTTPClient().Transport)
}
