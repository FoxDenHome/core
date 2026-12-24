package market

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fake(t *testing.T, routes map[string]string, seen *map[string]any) api {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("cursor") && r.URL.Query().Get("cursor") == "" {
			t.Error("Vultr can't take an empty cursor")
		}
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			http.Error(w, `{"error":{"code":"not_found"}}`, http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(seen); err != nil {
				t.Error(err)
			}
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return newAPI(srv.URL, "token")
}

func TestHetzner(t *testing.T) {
	var sent map[string]any
	h := &Hetzner{fake(t, map[string]string{
		"GET /pricing": `{"pricing":{"currency":"EUR","primary_ips":[{"type":"ipv4","prices":[{"location":"fsn1","price_hourly":{"net":"0.001","gross":"0.0010"},"price_monthly":{"net":"0.5","gross":"0.60"}}]}]}}`,
		"GET /server_types": `{"server_types":[{"name":"ccx33","description":"CCX33","category":"General Purpose","cores":8,"memory":32.0,"disk":240,"cpu_type":"dedicated","architecture":"x86",
			"prices":[{"location":"fsn1","price_hourly":{"net":"0.08","gross":"0.0952"},"price_monthly":{"net":"48","gross":"57.12"}},{"location":"hil","price_hourly":{"net":"0.08","gross":"0.0952"},"price_monthly":{"net":"48","gross":"57.12"}}],
			"locations":[{"name":"fsn1","available":true,"deprecation":null},{"name":"hil","available":true,"deprecation":{"announced":"2026-01-01T00:00:00Z"}}]}],"meta":{"pagination":{"next_page":null}}}`,
		"POST /servers": `{"server":{"id":42,"status":"initializing","labels":{"foxcompute-request":"r-1"},"public_net":{"ipv4":{"ip":"192.0.2.7"}}}}`,
		"GET /servers":  `{"servers":[{"id":42,"labels":{"foxcompute-request":"r-1"},"public_net":{"ipv4":null}}]}`,
	}, &sent)}
	offers, err := h.Offers(context.Background())
	if err != nil || len(offers) != 2 {
		t.Fatal(offers, err)
	}
	o := offers[0]
	if o.ID != "hetzner/ccx33/fsn1" || !o.Dedicated || !o.Available || o.Arch != "x86_64" || o.PriceHourly < 0.0961 || o.PriceHourly > 0.0963 {
		t.Errorf("%+v", o)
	}
	if offers[1].Available {
		t.Error("offers a plan that is being retired")
	}
	s, err := h.Create(context.Background(), Spec{RequestID: "r-1", Name: "x", Offer: o, UserData: "#!/bin/bash"})
	if err != nil || s.ID != "42" || s.RequestID != "r-1" || s.IPv4 != "192.0.2.7" {
		t.Errorf("%+v %v", s, err)
	}
	if sent["location"] != "fsn1" || sent["server_type"] != "ccx33" {
		t.Errorf("%v", sent)
	}
	if l, err := h.Servers(context.Background()); err != nil || len(l) != 1 || l[0].IPv4 != "" {
		t.Error(l, err)
	}
	if err := h.Delete(context.Background(), s); err != nil { // 404: already gone
		t.Error(err)
	}
}

func TestVultr(t *testing.T) {
	var sent map[string]any
	v := &Vultr{fake(t, map[string]string{
		"GET /plans": `{"plans":[
			{"id":"voc-g","vcpu_count":4,"ram":16384,"disk":80,"disk_count":1,"monthly_cost":120,"hourly_cost":0.164,"type":"voc","locations":["ams","sao"],"cpu_vendor":"AMD","storage_type":"local_storage","deploy_ondemand":true,"location_cost":{"sao":{"monthly_cost":180,"hourly_cost":0.247}},"gpu_brand":"none"},
			{"id":"vx1","vcpu_count":4,"ram":16384,"disk":1,"hourly_cost":0.1,"type":"vx1","locations":["ams"],"storage_type":"block_storage","deploy_ondemand":true},
			{"id":"free","vcpu_count":1,"ram":512,"hourly_cost":0,"type":"vc2","locations":["fra"],"deploy_ondemand":true}],"meta":{"links":{"next":""}}}`,
		"GET /plans-metal":   `{"plans_metal":[{"id":"vbm","cpu_threads":16,"cpu_manufacturer":"Intel","cpu_model":"E-2288G","cpu_mhz":3700,"ram":131072,"disk":1920,"disk_count":2,"hourly_cost":0.479,"type":"NVMe","deploy_ondemand":true,"locations":["ams"],"gpu_brand":"none"}]}`,
		"POST /bare-metals":  `{"bare_metal":{"id":"m","main_ip":"0.0.0.0","tags":["foxcompute","foxcompute-request=r-2"]}}`,
		"GET /instances":     `{"instances":[{"id":"mine","tags":[]},{"id":"i","main_ip":"192.0.2.8","tags":["foxcompute-request=r-1"]}]}`,
		"GET /bare-metals":   `{"bare_metals":[{"id":"m","main_ip":"192.0.2.9","tags":["foxcompute-request=r-2"]}]}`,
		"DELETE /instances/": ``,
	}, &sent)}
	offers, err := v.Offers(context.Background())
	if err != nil || len(offers) != 3 {
		t.Fatal(offers, err)
	}
	if offers[0].PriceHourly != 0.164 || offers[1].PriceHourly != 0.247 || offers[0].GPU != "" {
		t.Errorf("%+v", offers)
	}
	metal := offers[2]
	if metal.Kind != "bare-metal" || metal.Threads != 16 || metal.CPU != "Intel E-2288G @ 3.7 GHz" || metal.DiskGB != 3840 {
		t.Errorf("%+v", metal)
	}
	s, err := v.Create(context.Background(), Spec{RequestID: "r-2", Name: "x", Offer: metal, UserData: "hello"})
	if err != nil || s.IPv4 != "" || s.RequestID != "r-2" {
		t.Errorf("%+v %v", s, err)
	}
	if sent["user_data"] != base64.StdEncoding.EncodeToString([]byte("hello")) {
		t.Errorf("%v", sent)
	}
	list, err := v.Servers(context.Background())
	if err != nil || len(list) != 2 { // the one without our tag isn't ours
		t.Error(list, err)
	}
}

func TestErrors(t *testing.T) {
	for status, definite := range map[int]bool{412: true, 503: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		a := newAPI(srv.URL, "")
		var r *Refused
		if err := a.do(context.Background(), http.MethodPost, "/", nil, nil); err == nil || errors.As(err, &r) != definite {
			t.Errorf("%d: %v", status, err)
		}
		srv.Close()
	}
}
