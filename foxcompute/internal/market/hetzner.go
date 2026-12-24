package market

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Hetzner is Hetzner Cloud. Its catalogue needs a token too.
type Hetzner struct{ api }

const hetznerImage = "ubuntu-26.04"

func NewHetzner(token string) *Hetzner {
	return &Hetzner{newAPI("https://api.hetzner.cloud/v1", token)}
}

func (h *Hetzner) Name() string  { return "hetzner" }
func (h *Hetzner) CanRent() bool { return h.token != "" }

type hetznerPrice struct {
	Net   string `json:"net"`
	Gross string `json:"gross"`
}

func (p hetznerPrice) gross() float64 {
	n, _ := strconv.ParseFloat(p.Gross, 64)
	return n
}

type hetznerLocationPrice struct {
	Location     string       `json:"location"`
	PriceHourly  hetznerPrice `json:"price_hourly"`
	PriceMonthly hetznerPrice `json:"price_monthly"`
}

type hetznerPage struct {
	Meta struct {
		Pagination struct {
			NextPage int `json:"next_page"`
		} `json:"pagination"`
	} `json:"meta"`
}

func (h *Hetzner) Offers(ctx context.Context) ([]Offer, error) {
	if h.token == "" {
		return nil, errors.New("no API token set")
	}
	var pricing struct {
		Pricing struct {
			Currency   string `json:"currency"`
			PrimaryIPs []struct {
				Type   string                 `json:"type"`
				Prices []hetznerLocationPrice `json:"prices"`
			} `json:"primary_ips"`
		} `json:"pricing"`
	}
	if err := h.do(ctx, http.MethodGet, "/pricing", nil, &pricing); err != nil {
		return nil, err
	}
	// The IPv4 address is billed separately
	ipv4 := map[string]hetznerLocationPrice{}
	for _, ip := range pricing.Pricing.PrimaryIPs {
		if ip.Type == "ipv4" {
			for _, p := range ip.Prices {
				ipv4[p.Location] = p
			}
		}
	}
	var out []Offer
	for page := 1; page != 0; {
		var r struct {
			hetznerPage
			ServerTypes []struct {
				Name         string                 `json:"name"`
				Description  string                 `json:"description"`
				Category     string                 `json:"category"`
				Cores        int                    `json:"cores"`
				Memory       float64                `json:"memory"`
				Disk         int                    `json:"disk"`
				CPUType      string                 `json:"cpu_type"`
				Architecture string                 `json:"architecture"`
				Prices       []hetznerLocationPrice `json:"prices"`
				Locations    []struct {
					Name        string    `json:"name"`
					Available   bool      `json:"available"`
					Deprecation *struct{} `json:"deprecation"`
				} `json:"locations"`
			} `json:"server_types"`
		}
		if err := h.do(ctx, http.MethodGet, fmt.Sprintf("/server_types?per_page=50&page=%d", page), nil, &r); err != nil {
			return nil, err
		}
		page = r.Meta.Pagination.NextPage
		for _, t := range r.ServerTypes {
			available := map[string]bool{}
			for _, l := range t.Locations {
				available[l.Name] = l.Available && l.Deprecation == nil
			}
			arch := "x86_64"
			if t.Architecture == "arm" {
				arch = "aarch64"
			}
			for _, p := range t.Prices {
				ip := ipv4[p.Location]
				out = append(out, Offer{
					ID:           offerID("hetzner", t.Name, p.Location),
					Provider:     "hetzner",
					Plan:         t.Name,
					Kind:         "vm",
					Location:     p.Location,
					Arch:         arch,
					Threads:      t.Cores,
					Dedicated:    t.CPUType == "dedicated",
					CPU:          strings.TrimSpace(t.Description + ", " + t.Category),
					MemoryGB:     t.Memory,
					DiskGB:       t.Disk,
					PriceHourly:  p.PriceHourly.gross() + ip.PriceHourly.gross(),
					PriceMonthly: p.PriceMonthly.gross() + ip.PriceMonthly.gross(),
					Currency:     pricing.Pricing.Currency,
					Available:    available[p.Location],
				})
			}
		}
	}
	return out, nil
}

const (
	labelManaged = "managed-by"
	labelValue   = "foxcompute"
	labelRequest = "foxcompute-request"
)

type hetznerServer struct {
	ID        int64             `json:"id"`
	Status    string            `json:"status"`
	Labels    map[string]string `json:"labels"`
	PublicNet struct {
		IPv4 struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
	} `json:"public_net"`
}

func (s hetznerServer) server() Server {
	return Server{
		ID:        strconv.FormatInt(s.ID, 10),
		RequestID: s.Labels[labelRequest],
		Kind:      "vm",
		Status:    s.Status,
		IPv4:      s.PublicNet.IPv4.IP,
	}
}

func (h *Hetzner) Create(ctx context.Context, spec Spec) (Server, error) {
	var r struct {
		Server hetznerServer `json:"server"`
	}
	err := h.do(ctx, http.MethodPost, "/servers", map[string]any{
		"name":        spec.Name,
		"server_type": spec.Offer.Plan,
		"image":       hetznerImage,
		"location":    spec.Offer.Location,
		"user_data":   spec.UserData,
		"labels":      map[string]string{labelManaged: labelValue, labelRequest: spec.RequestID},
		"public_net":  map[string]bool{"enable_ipv4": true, "enable_ipv6": true},
	}, &r)
	return r.Server.server(), err
}

func (h *Hetzner) Servers(ctx context.Context) ([]Server, error) {
	var out []Server
	for page := 1; page != 0; {
		var r struct {
			hetznerPage
			Servers []hetznerServer `json:"servers"`
		}
		q := url.Values{"label_selector": {labelManaged + "=" + labelValue}, "per_page": {"50"}, "page": {strconv.Itoa(page)}}
		if err := h.do(ctx, http.MethodGet, "/servers?"+q.Encode(), nil, &r); err != nil {
			return nil, err
		}
		page = r.Meta.Pagination.NextPage
		for _, s := range r.Servers {
			out = append(out, s.server())
		}
	}
	return out, nil
}

func (h *Hetzner) Delete(ctx context.Context, s Server) error {
	return ignoreGone(h.do(ctx, http.MethodDelete, "/servers/"+url.PathEscape(s.ID), nil, nil))
}
