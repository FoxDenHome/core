// devproxy stands in for the login in front of the admin page (dev.sh only).
package main

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
)

func main() {
	target := &url.URL{Scheme: "http", Host: "127.0.0.1:8182"}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host
		r.Out.Header.Set("X-Preferred-Username", "dev")
	}}
	log.Fatal(http.ListenAndServe("127.0.0.1:8180", proxy)) //nolint:gosec // for development
}
