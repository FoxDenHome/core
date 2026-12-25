package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Hetzner rents dedicated servers, from its auction and the standard ones, over the
// Robot webservice (https://robot.hetzner.com/doc/webservice/en.html). That isn't
// Hetzner Cloud, whose API and accounts are separate. It has neither labels nor user
// data, and most servers come with only a rescue system, so:
//   - each server is ordered with an SSH key made for it, whose name has the request's ID.
//     Orders tell the names of their keys, but are only listed for 30 days,
//   - so the server's name is set to the same once it is handed over, and
//   - Install puts Ubuntu on it from the rescue system, over SSH with that key.
type Hetzner struct {
	base, user, password string
	client               *http.Client
	ssh                  func(ctx context.Context, s Server, secret, script string) error

	mu      sync.Mutex
	blocked time.Time
}

const (
	hetznerRescue  = "Rescue system"
	hetznerIPv4    = "primary_ipv4"
	hetznerAuction = "auction-" // starts the plan of a server from the auction
	hetznerLabel   = labelValue + "-"
)

func NewHetzner(user, password string) *Hetzner {
	return &Hetzner{
		base: "https://robot-ws.your-server.de", user: user, password: password,
		client: &http.Client{Timeout: 60 * time.Second}, ssh: runSSH,
	}
}

func (h *Hetzner) Name() string  { return "hetzner" }
func (h *Hetzner) CanRent() bool { return h.user != "" && h.password != "" }

func (h *Hetzner) do(ctx context.Context, method, path string, form url.Values, out any) error {
	if !h.CanRent() {
		return errors.New("no webservice user set")
	}
	// Three failed logins block our address for ten minutes, so don't go on trying
	h.mu.Lock()
	blocked := time.Now().Before(h.blocked)
	h.mu.Unlock()
	if blocked {
		return &Refused{http.StatusUnauthorized, "Hetzner Robot refused the webservice user or its password; trying again later"}
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.SetBasicAuth(h.user, h.password)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	err = send(h.client, req, out)
	var r *Refused
	if !errors.As(err, &r) {
		return err
	}
	if r.Status == http.StatusUnauthorized {
		h.mu.Lock()
		h.blocked = time.Now().Add(15 * time.Minute)
		h.mu.Unlock()
	}
	if robotCode(r) == "RATE_LIMIT_EXCEEDED" { // comes as a 403
		r.Status = http.StatusTooManyRequests
	}
	return err
}

func robotCode(r *Refused) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(r.Message), &e)
	return e.Error.Code
}

// list gets a list, which is an error for Robot if it is empty.
func (h *Hetzner) list(ctx context.Context, path string, out any) error {
	err := h.do(ctx, http.MethodGet, path, nil, out)
	var r *Refused
	if errors.As(err, &r) && r.Status == http.StatusNotFound {
		if code := robotCode(r); code == "NOT_FOUND" || code == "SERVER_NOT_FOUND" {
			return nil
		}
	}
	return err
}

func number(s string) float64 {
	n, _ := strconv.ParseFloat(s, 64)
	return n
}

type robotPrice struct {
	Location string `json:"location"`
	Price    struct {
		Gross       string `json:"gross"`
		HourlyGross string `json:"hourly_gross"`
	} `json:"price"`
	Setup struct {
		Gross string `json:"gross"`
	} `json:"price_setup"`
}

type robotProduct struct {
	Name        string   `json:"name"`
	Description []string `json:"description"`
	Dist        []string `json:"dist"`
	Addons      []struct {
		ID     string       `json:"id"`
		Prices []robotPrice `json:"prices"`
	} `json:"orderable_addons"`
}

// ipv4 is the price of the IPv4 address, which every server is ordered with.
func (p robotProduct) ipv4(location string) (robotPrice, bool) {
	for _, a := range p.Addons {
		if a.ID != hetznerIPv4 {
			continue
		}
		for _, price := range a.Prices {
			if strings.EqualFold(price.Location, location) {
				return price, number(price.Setup.Gross) == 0
			}
		}
	}
	return robotPrice{}, false
}

// offer has what is the same for both kinds of servers. It is only one if the server
// has no setup fee, is billed by the hour, and Install can work with it.
func (p robotProduct) offer(plan, location, currency string, hourly, monthly, setup float64) (Offer, bool) {
	ip, ok := p.ipv4(location)
	if !ok || setup > 0 || hourly <= 0 || !slices.Contains(p.Dist, hetznerRescue) {
		return Offer{}, false
	}
	location = strings.ToLower(location)
	o := Offer{
		ID:           offerID("hetzner", plan, location),
		Provider:     "hetzner",
		Plan:         plan,
		Kind:         "bare-metal",
		Location:     location,
		Arch:         "x86_64",
		Dedicated:    true,
		PriceHourly:  hourly + number(ip.Price.HourlyGross),
		PriceMonthly: monthly + number(ip.Price.Gross),
		Currency:     currency,
		Available:    true,
	}
	for _, line := range p.Description {
		if strings.Contains(line, "Ampere") {
			o.Arch = "aarch64"
		}
		if hetznerGPU.MatchString(line) {
			o.GPU = line
		}
	}
	return o, true
}

var (
	hetznerGPU    = regexp.MustCompile(`(?i)\b(nvidia|geforce|rtx)\b`)
	hetznerMemory = regexp.MustCompile(`(?i)^(\d+) ?GB\b.*(DDR|RAM)`)
	hetznerDisk   = regexp.MustCompile(`(?i)(\d+) ?x ([\d.,]+) ?(GB|TB)\b.*(SSD|HDD|NVMe|SATA)`)
	hetznerCores  = regexp.MustCompile(`(?i)(\d+)[- ]cores?\b`)
)

func (h *Hetzner) Offers(ctx context.Context) ([]Offer, error) {
	var currency struct {
		Currency string `json:"currency"`
	}
	if err := h.do(ctx, http.MethodGet, "/order/currency", nil, &currency); err != nil {
		return nil, err
	}
	auction, err := h.auction(ctx, currency.Currency)
	if err != nil {
		return nil, err
	}
	standard, err := h.standard(ctx, currency.Currency)
	return append(auction, standard...), err
}

func (h *Hetzner) auction(ctx context.Context, currency string) ([]Offer, error) {
	var list []struct {
		Product struct {
			robotProduct
			ID          int64   `json:"id"`
			CPU         string  `json:"cpu"`
			Memory      float64 `json:"memory_size"`
			DiskSize    float64 `json:"hdd_size"`
			DiskCount   int     `json:"hdd_count"`
			Datacenter  string  `json:"datacenter"`
			PriceHourly string  `json:"price_hourly_vat"`
			Price       string  `json:"price_vat"`
			PriceSetup  string  `json:"price_setup_vat"`
		} `json:"product"`
	}
	if err := h.list(ctx, "/order/server_market/product", &list); err != nil {
		return nil, err
	}
	var out []Offer
	for _, e := range list {
		p := e.Product
		location, _, _ := strings.Cut(p.Datacenter, "-") // FSN1-DC5
		o, ok := p.offer(hetznerAuction+strconv.FormatInt(p.ID, 10), location, currency, number(p.PriceHourly), number(p.Price), number(p.PriceSetup))
		if !ok {
			continue
		}
		o.CPU, o.Threads, o.MemoryGB, o.DiskGB = p.CPU, threadsOf(p.CPU), p.Memory, int(p.DiskSize)*max(1, p.DiskCount)
		out = append(out, o)
	}
	return out, nil
}

func (h *Hetzner) standard(ctx context.Context, currency string) ([]Offer, error) {
	var list []struct {
		Product struct {
			robotProduct
			ID     string       `json:"id"`
			Prices []robotPrice `json:"prices"`
		} `json:"product"`
	}
	if err := h.list(ctx, "/order/server/product", &list); err != nil {
		return nil, err
	}
	var out []Offer
	for _, e := range list {
		p := e.Product
		for _, price := range p.Prices {
			o, ok := p.offer(p.ID, price.Location, currency, number(price.Price.HourlyGross), number(price.Price.Gross), number(price.Setup.Gross))
			if !ok {
				continue
			}
			o.describe(p.Description)
			out = append(out, o)
		}
	}
	return out, nil
}

// describe reads the hardware from the lines of text that are all there is about it.
func (o *Offer) describe(lines []string) {
	for i, line := range lines {
		if i == 0 {
			o.CPU, o.Threads = line, threadsOf(line)
			if m := hetznerCores.FindStringSubmatch(line); m != nil && o.Threads == 0 && o.Arch == "aarch64" {
				o.Threads, _ = strconv.Atoi(m[1])
			}
			continue
		}
		if m := hetznerMemory.FindStringSubmatch(line); m != nil && o.MemoryGB == 0 && line != o.GPU {
			o.MemoryGB = number(m[1])
		}
		if m := hetznerDisk.FindStringSubmatch(line); m != nil && o.DiskGB == 0 {
			size := number(strings.ReplaceAll(m[2], ",", "."))
			if strings.EqualFold(m[3], "TB") {
				size *= 1000
			}
			o.DiskGB = int(number(m[1]) * size)
		}
	}
}

type robotKey struct {
	Key struct {
		Name        string `json:"name"`
		Type        string `json:"type"`
		Fingerprint string `json:"fingerprint"`
	} `json:"key"`
}

type robotOrder struct {
	Transaction struct {
		ID       string     `json:"id"`
		Status   string     `json:"status"` // ready, in process or cancelled
		Server   int64      `json:"server_number"`
		IP       string     `json:"server_ip"`
		Keys     []robotKey `json:"authorized_key"`
		HostKeys []robotKey `json:"host_key"`
	} `json:"transaction"`
}

// request is the ID of the request it was ordered for, "" if that wasn't the hub.
func (o robotOrder) request() string {
	for _, k := range o.Transaction.Keys {
		if id, ok := strings.CutPrefix(k.Key.Name, hetznerLabel); ok {
			return id
		}
	}
	return ""
}

func (o robotOrder) server() Server {
	t := o.Transaction
	s := Server{
		ID: "order " + t.ID, RequestID: o.request(), Kind: "bare-metal",
		Status: t.Status, Ordered: true, HostKeys: map[string]string{},
	}
	if t.Server != 0 {
		s.ID, s.IPv4, s.Ordered = strconv.FormatInt(t.Server, 10), t.IP, false
	}
	for _, k := range t.HostKeys {
		s.HostKeys[strings.ToUpper(k.Key.Type)] = k.Key.Fingerprint
	}
	return s
}

// orders are those of the last 30 days that the hub made.
func (h *Hetzner) orders(ctx context.Context) ([]robotOrder, error) {
	var out []robotOrder
	for _, path := range []string{"/order/server_market/transaction", "/order/server/transaction"} {
		var list []robotOrder
		if err := h.list(ctx, path, &list); err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return slices.DeleteFunc(out, func(o robotOrder) bool { return o.request() == "" }), nil
}

func (h *Hetzner) Create(ctx context.Context, spec Spec) (Server, error) {
	// One that isn't listed as a server might still be ordered
	orders, err := h.orders(ctx)
	if err != nil {
		return Server{}, err
	}
	for _, o := range orders {
		if o.request() != spec.RequestID {
			continue
		}
		if o.Transaction.Status == "cancelled" {
			return Server{}, &Refused{http.StatusGone, "Hetzner canceled the order " + o.Transaction.ID}
		}
		return Server{}, fmt.Errorf("it was ordered before (%s), but there is no such server", o.Transaction.ID)
	}

	signer, err := setupKey(spec.Secret)
	if err != nil {
		return Server{}, err
	}
	name := hetznerLabel + spec.RequestID
	err = h.do(ctx, http.MethodPost, "/key", url.Values{"name": {name}, "data": {authorizedKey(signer)}}, nil)
	var refused *Refused
	if errors.As(err, &refused) && robotCode(refused) == "KEY_ALREADY_EXISTS" {
		err = nil
	}
	if err != nil {
		return Server{}, fmt.Errorf("adding the SSH key: %w", err)
	}

	// No comment: with one, a person at Hetzner handles the order
	form := url.Values{
		"product_id":       {spec.Offer.Plan},
		"authorized_key[]": {fingerprint(signer.PublicKey())},
		"dist":             {hetznerRescue},
		"addon[]":          {hetznerIPv4},
	}
	path := "/order/server/transaction"
	if id, ok := strings.CutPrefix(spec.Offer.Plan, hetznerAuction); ok {
		path = "/order/server_market/transaction"
		form.Set("product_id", id)
	} else {
		form.Set("location", strings.ToUpper(spec.Offer.Location))
	}
	var o robotOrder
	if err := h.do(ctx, http.MethodPost, path, form, &o); err != nil {
		return Server{}, err
	}
	s := o.server()
	s.RequestID = spec.RequestID
	return s, nil
}

func (h *Hetzner) Servers(ctx context.Context) ([]Server, error) {
	// The orders first: one that is handed over in between isn't missed then
	orders, err := h.orders(ctx)
	if err != nil {
		return nil, err
	}
	var list []struct {
		Server struct {
			Number    int64  `json:"server_number"`
			Name      string `json:"server_name"`
			IP        string `json:"server_ip"`
			Status    string `json:"status"`
			Cancelled bool   `json:"cancelled"`
		} `json:"server"`
	}
	if err := h.list(ctx, "/server", &list); err != nil {
		return nil, err
	}
	var out []Server
	ordered := map[string]Server{} // and handed over, by ID
	for _, o := range orders {
		if s := o.server(); !s.Ordered {
			ordered[s.ID] = s
		} else if s.Status != "cancelled" {
			out = append(out, s)
		}
	}
	for _, e := range list {
		id := strconv.FormatInt(e.Server.Number, 10)
		label, labeled := strings.CutPrefix(e.Server.Name, hetznerLabel)
		s, known := ordered[id]
		if e.Server.Cancelled || (!known && !labeled) {
			continue
		}
		if !known {
			s = Server{ID: id, RequestID: label, Kind: "bare-metal"}
		} else if !labeled {
			name := url.Values{"server_name": {hetznerLabel + s.RequestID}}
			if err := h.do(ctx, http.MethodPost, "/server/"+id, name, nil); err != nil {
				return nil, fmt.Errorf("labeling server %s: %w", id, err)
			}
		}
		s.Status, s.IPv4 = e.Server.Status, e.Server.IP
		if s.Status != "ready" {
			s.IPv4 = ""
		}
		out = append(out, s)
	}
	return out, nil
}

// Delete cancels the server, which ends what it costs.
func (h *Hetzner) Delete(ctx context.Context, s Server) error {
	if s.Ordered {
		return errors.New("orders can't be taken back; the server is canceled as soon as Hetzner hands it over")
	}
	err := h.do(ctx, http.MethodPost, "/server/"+url.PathEscape(s.ID)+"/cancellation", url.Values{
		"cancellation_date": {"now"},
		"reserve_location":  {"false"},
	}, nil)
	if err = ignoreGone(err); err != nil {
		return err
	}
	// The key is of no use any more, but does no harm either
	var keys []robotKey
	if err := h.list(ctx, "/key", &keys); err != nil {
		slog.Warn("listing SSH keys at Hetzner", "err", err)
	}
	for _, k := range keys {
		if k.Key.Name == hetznerLabel+s.RequestID {
			if err := h.do(ctx, http.MethodDelete, "/key/"+url.PathEscape(k.Key.Fingerprint), nil, nil); err != nil {
				slog.Warn("deleting an SSH key at Hetzner", "key", k.Key.Name, "err", err)
			}
		}
	}
	return nil
}

func (h *Hetzner) Install(ctx context.Context, s Server, spec Spec) error {
	return h.ssh(ctx, s, spec.Secret, rescueScript(spec))
}
