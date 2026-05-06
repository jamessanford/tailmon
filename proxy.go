package main

import (
	"net/http"
	"net/http/httputil"
	"net/url"

	"go.uber.org/zap"
)

func newReverseProxy(logger *zap.Logger, target *url.URL, transport http.RoundTripper) *httputil.ReverseProxy {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(preq *httputil.ProxyRequest) {
			preq.SetURL(target)
			preq.SetXForwarded()
		},
	}
	if stdlogger, err := zap.NewStdLogAt(logger.Named("proxy"), zap.ErrorLevel); err == nil {
		proxy.ErrorLog = stdlogger
	}
	if transport != nil {
		proxy.Transport = transport
	}
	return proxy
}
