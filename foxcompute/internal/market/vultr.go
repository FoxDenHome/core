package market

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Vultr rents VMs and bare metal. Its catalogue is public.
type Vultr struct{ api }

const vultrOS = 2760 // Ubuntu 26.04 LTS x64

func NewVultr(token string) *Vultr {
	return &Vultr{newAPI("https://api.vultr.com/v2", token)}
}

func (v *Vultr) Name() string  { return "vultr" }
func (v *Vultr) CanRent() bool { return v.token != "" }

type vultrCost struct {
	Monthly float64 `json:"monthly_cost"`
	Hourly  float64 `json:"hourly_cost"`
}

type vultrPlan struct {
	vultrCost
	ID           string               `json:"id"`
	Type         string               `json:"type"`
	RAM          int                  `json:"ram"`
	Disk         int                  `json:"disk"`
	DiskCount    int                  `json:"disk_count"`
	StorageType  string               `json:"storage_type"`
	OnDemand     bool                 `json:"deploy_ondemand"`
	Locations    []string             `json:"locations"`
	LocationCost map[string]vultrCost `json:"location_cost"`
	GPUBrand     string               `json:"gpu_brand"`
	GPUType      string               `json:"gpu_type"`
	GPUVRAM      int                  `json:"gpu_vram_gb"`
	// VMs
	VCPUs     int    `json:"vcpu_count"`
	CPUVendor string `json:"cpu_vendor"`
	// Bare metal
	Threads int    `json:"cpu_threads"`
	Maker   string `json:"cpu_manufacturer"`
	Model   string `json:"cpu_model"`
	MHz     int    `json:"cpu_mhz"`
}

type vultrMeta struct {
	Meta struct {
		Links struct {
			Next string `json:"next"`
		} `json:"links"`
	} `json:"meta"`
}

// vultrPage leaves an empty cursor out: some endpoints answer it with a 500.
func vultrPage(size int, cursor string) string {
	q := url.Values{"per_page": {strconv.Itoa(size)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return "?" + q.Encode()
}

func (v *Vultr) Offers(ctx context.Context) ([]Offer, error) {
	var out []Offer
	for _, path := range []string{"/plans", "/plans-metal"} {
		metal := path == "/plans-metal"
		for cursor := ""; ; {
			var r struct {
				vultrMeta
				Plans []vultrPlan `json:"plans"`
				Metal []vultrPlan `json:"plans_metal"`
			}
			if err := v.do(ctx, http.MethodGet, path+vultrPage(500, cursor), nil, &r); err != nil {
				return nil, err
			}
			for _, p := range append(r.Plans, r.Metal...) {
				out = append(out, p.offers(metal)...)
			}
			if cursor = r.Meta.Links.Next; cursor == "" {
				break
			}
		}
	}
	return out, nil
}

// offers has one for each location that has the plan right now.
func (p vultrPlan) offers(metal bool) []Offer {
	// Plans on block storage only would need a volume made first
	if !p.OnDemand || p.Hourly <= 0 || p.StorageType == "block_storage" {
		return nil
	}
	o := Offer{
		Provider:  "vultr",
		Plan:      p.ID,
		Kind:      "vm",
		Arch:      "x86_64",
		Threads:   p.VCPUs,
		Dedicated: p.Type == "voc",
		CPU:       p.CPUVendor + " (" + p.Type + ")",
		MemoryGB:  float64(p.RAM) / 1024,
		DiskGB:    p.Disk * max(1, p.DiskCount),
		Currency:  "USD",
		Available: true,
	}
	if metal {
		o.Kind, o.Dedicated, o.Threads = "bare-metal", true, p.Threads
		o.CPU = fmt.Sprintf("%s %s @ %.1f GHz", p.Maker, p.Model, float64(p.MHz)/1000)
	}
	if p.GPUBrand != "" && p.GPUBrand != "none" {
		o.GPU = strings.TrimSpace(fmt.Sprintf("%s %s, %d GB", p.GPUBrand, p.GPUType, p.GPUVRAM))
	}
	var out []Offer
	for _, loc := range p.Locations {
		cost := p.vultrCost
		if c, ok := p.LocationCost[loc]; ok {
			cost = c
		}
		o.ID, o.Location = offerID("vultr", p.ID, loc), loc
		o.PriceHourly, o.PriceMonthly = cost.Hourly, cost.Monthly
		out = append(out, o)
	}
	return out
}

type vultrServer struct {
	ID     string   `json:"id"`
	Status string   `json:"status"`
	MainIP string   `json:"main_ip"`
	Tags   []string `json:"tags"`
}

func (s vultrServer) server(kind string) Server {
	out := Server{ID: s.ID, Kind: kind, Status: s.Status}
	if s.MainIP != "0.0.0.0" { // not assigned yet
		out.IPv4 = s.MainIP
	}
	for _, t := range s.Tags {
		if id, ok := strings.CutPrefix(t, labelRequest+"="); ok {
			out.RequestID = id
		}
	}
	return out
}

func vultrPath(kind string) string {
	if kind == "bare-metal" {
		return "/bare-metals"
	}
	return "/instances"
}

func (v *Vultr) Create(ctx context.Context, spec Spec) (Server, error) {
	var r struct {
		Instance vultrServer `json:"instance"`
		Metal    vultrServer `json:"bare_metal"`
	}
	err := v.do(ctx, http.MethodPost, vultrPath(spec.Offer.Kind), map[string]any{
		"region":           spec.Offer.Location,
		"plan":             spec.Offer.Plan,
		"os_id":            vultrOS,
		"label":            spec.Name,
		"hostname":         spec.Name,
		"tags":             []string{labelValue, labelRequest + "=" + spec.RequestID},
		"user_data":        base64.StdEncoding.EncodeToString([]byte(spec.UserData)),
		"enable_ipv6":      true,
		"activation_email": false,
	}, &r)
	s := r.Instance
	if spec.Offer.Kind == "bare-metal" {
		s = r.Metal
	}
	return s.server(spec.Offer.Kind), err
}

func (v *Vultr) Servers(ctx context.Context) ([]Server, error) {
	var out []Server
	for _, kind := range []string{"vm", "bare-metal"} {
		for cursor := ""; ; {
			var r struct {
				vultrMeta
				Instances []vultrServer `json:"instances"`
				Metal     []vultrServer `json:"bare_metals"`
			}
			if err := v.do(ctx, http.MethodGet, vultrPath(kind)+vultrPage(100, cursor), nil, &r); err != nil {
				return nil, err
			}
			for _, s := range append(r.Instances, r.Metal...) {
				if srv := s.server(kind); srv.RequestID != "" {
					out = append(out, srv)
				}
			}
			if cursor = r.Meta.Links.Next; cursor == "" {
				break
			}
		}
	}
	return out, nil
}

func (v *Vultr) Delete(ctx context.Context, s Server) error {
	return ignoreGone(v.do(ctx, http.MethodDelete, vultrPath(s.Kind)+"/"+url.PathEscape(s.ID), nil, nil))
}
