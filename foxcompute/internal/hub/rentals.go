package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/market"
)

// Orphan is a server with our label that no request knows.
type Orphan struct {
	Provider string `json:"provider"`
	ServerID string `json:"server_id"`
	Request  string `json:"request"`
	IPv4     string `json:"ipv4"`
}

const (
	missingLooks = 3
	cantDelete   = "deleting it doesn't work yet: "
)

var serverName = regexp.MustCompile(`^[a-z][a-z0-9-]{1,38}[a-z0-9]$`)

func cost(price float64, hours int) float64 {
	return math.Ceil(price*float64(hours)*100) / 100
}

func (h *Hub) withinLimits(o market.Offer, hours int) error {
	l := h.cfg.Limits
	switch {
	case hours < 1 || hours > l.Hours:
		return fmt.Errorf("a server can be asked for for 1 to %d hours", l.Hours)
	case o.PriceHourly > l.Hourly:
		return fmt.Errorf("%.3f %s an hour is over the limit of %.2f", o.PriceHourly, o.Currency, l.Hourly)
	case cost(o.PriceHourly, hours) > l.TotalCost:
		return fmt.Errorf("%.2f %s in all is over the limit of %.2f", cost(o.PriceHourly, hours), o.Currency, l.TotalCost)
	}
	return nil
}

// RequestServer puts a server up for approval. Nothing is rented yet.
func (h *Hub) RequestServer(ctx context.Context, token, agent, reason, name, offerID string, hours int) (Rental, error) {
	if strings.TrimSpace(agent) == "" || strings.TrimSpace(reason) == "" {
		return Rental{}, errors.New("say who you are and why you need it: a person decides on that")
	}
	if !serverName.MatchString(name) {
		return Rental{}, errors.New("the name needs 3 to 40 of a-z, 0-9 and -, starting with a letter")
	}
	offer, err := h.cfg.Market.Offer(ctx, offerID, 10*time.Minute)
	if err != nil {
		return Rental{}, err
	}
	if !h.cfg.Market.Provider(offer.Provider).CanRent() {
		return Rental{}, fmt.Errorf("the hub has no credentials for %s", offer.Provider)
	}
	if !offer.Available {
		return Rental{}, errors.New("the provider has none of these there now")
	}
	if err := h.withinLimits(offer, hours); err != nil {
		return Rental{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	pending := 0
	for _, r := range h.st.Rentals {
		if r.Name == name && (r.active() || r.State == RentalPending) {
			return Rental{}, fmt.Errorf("there already is a server or request called %s", name)
		}
		if r.State == RentalPending {
			pending++
		}
	}
	if h.st.Nodes[name] != nil || h.hasMachineToken(name) {
		return Rental{}, fmt.Errorf("there already is a machine called %s", name)
	}
	if pending >= 10 {
		return Rental{}, errors.New("10 requests are waiting for approval already")
	}
	r := &Rental{
		ID: newID("r"), Token: token, Agent: short(agent), Reason: short(reason), Name: name,
		Offer: offer, Hours: hours, MaxCost: cost(offer.PriceHourly, hours),
		State: RentalPending, Created: h.cfg.Now().UTC(),
	}
	h.st.Rentals = append(h.st.Rentals, r)
	if err := h.save(); err != nil {
		return Rental{}, err
	}
	h.notify(r, fmt.Sprintf("Server request: %s for %d h, up to %.2f %s", offer.Plan, hours, r.MaxCost, offer.Currency), reason)
	return *r, nil
}

func (h *Hub) notify(r *Rental, subject, reason string) {
	if h.cfg.Notify == nil {
		return
	}
	o := r.Offer
	body := fmt.Sprintf("%s (%s) asks for this:\n\n%s\n\nServer: %s, %s %s in %s\n%d threads, %.0f GB RAM, %d GB disk\n%.4f %s an hour\n\nDecide at %s\n",
		short(r.Agent), r.Token, short(reason), r.Name, o.Provider, o.Plan, o.Location, o.Threads, o.MemoryGB, o.DiskGB, o.PriceHourly, o.Currency, h.cfg.PublicURL)
	go h.cfg.Notify(subject, body)
}

// Approve rents what was asked for. maxCost is what the person saw, so that
// they never agree to more than that.
func (h *Hub) Approve(ctx context.Context, id, by string, maxCost float64) error {
	h.mu.Lock()
	r := h.rental(id)
	if r == nil || r.State != RentalPending {
		h.mu.Unlock()
		return errors.New("there's no such request waiting")
	}
	offerID, hours := r.Offer.ID, r.Hours
	h.mu.Unlock()

	offer, err := h.cfg.Market.Offer(ctx, offerID, 0)
	if err != nil {
		return err
	}
	if !offer.Available {
		return errors.New("the provider has none of these there any more")
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if r.State != RentalPending {
		return errors.New("someone else just decided on it")
	}
	if c := cost(offer.PriceHourly, hours); c > maxCost {
		r.Offer, r.MaxCost = offer, c
		h.saveOrLog()
		return fmt.Errorf("the price went up to %.2f %s in all; look again and approve that", c, offer.Currency)
	}
	if err := h.withinLimits(offer, hours); err != nil {
		return err
	}
	active := 0
	for _, o := range h.st.Rentals {
		if o.active() {
			active++
		}
	}
	if active >= h.cfg.Limits.Servers {
		return fmt.Errorf("%d servers are rented already, which is the limit", active)
	}
	old := *r
	now := h.cfg.Now().UTC()
	r.Offer, r.State, r.DecidedBy, r.Decided = offer, RentalCreating, by, now
	r.Expires = now.Add(time.Duration(hours) * time.Hour)
	if err := h.save(); err != nil {
		*r = old
		return err
	}
	slog.Info("server approved", "request", id, "by", by, "offer", offer.ID, "hours", hours)
	return nil
}

func (h *Hub) Reject(id, by, why string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rental(id)
	if r == nil || r.State != RentalPending {
		return errors.New("there's no such request waiting")
	}
	r.State, r.DecidedBy, r.Decided, r.Message = RentalRejected, by, h.cfg.Now().UTC(), short(why)
	return h.save()
}

func (h *Hub) owned(token, id string) (*Rental, error) {
	r := h.rental(id)
	if r == nil || (token != "" && r.Token != token) {
		return nil, notFound(fmt.Sprintf("no server request %q of yours", id))
	}
	return r, nil
}

// RequestExtension asks for more time.
func (h *Hub) RequestExtension(token, id string, hours int, reason string) (Rental, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.owned(token, id)
	if err != nil {
		return Rental{}, err
	}
	if r.State != RentalRunning {
		return *r, fmt.Errorf("the server is %s", r.State)
	}
	if strings.TrimSpace(reason) == "" {
		return *r, errors.New("say why")
	}
	if err := h.withinLimits(r.Offer, hours); err != nil {
		return *r, err
	}
	r.ExtendHours, r.ExtendReason = hours, short(reason)
	if err := h.save(); err != nil {
		return *r, err
	}
	h.notify(r, fmt.Sprintf("%s: %d more hours, up to %.2f %s", r.Name, hours, cost(r.Offer.PriceHourly, hours), r.Offer.Currency), reason)
	return *r, nil
}

// DecideExtension is a person's answer. hours is what they saw.
func (h *Hub) DecideExtension(id, by string, hours int, yes bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rental(id)
	if r == nil || r.ExtendHours == 0 || r.ExtendHours != hours {
		return errors.New("the extension asked for has changed; look again")
	}
	if yes {
		if r.State != RentalRunning {
			return fmt.Errorf("the server is %s", r.State)
		}
		r.Expires = r.Expires.Add(time.Duration(hours) * time.Hour)
		r.Hours += hours
		r.MaxCost += cost(r.Offer.PriceHourly, hours)
		slog.Info("server extended", "request", id, "by", by, "hours", hours)
	}
	r.ExtendHours, r.ExtendReason = 0, ""
	return h.save()
}

// EndServer deletes a server, or takes back a request for one. An empty token
// is a person, who may end anyone's.
func (h *Hub) EndServer(token, id, why string) (Rental, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.owned(token, id)
	if err != nil {
		return Rental{}, err
	}
	switch r.State {
	case RentalPending:
		r.State = RentalCanceled
	case RentalCreating, RentalRunning:
		r.State = RentalDeleting
	default:
		return *r, nil
	}
	r.Message = why
	return *r, h.save()
}

// WaitServer returns once a person has decided and the server is up (or never
// will be), or ctx is done.
func (h *Hub) WaitServer(ctx context.Context, token, id string) (Rental, error) {
	return wait(ctx, h, func() (Rental, bool, error) {
		r, err := h.owned(token, id)
		if err != nil {
			return Rental{}, true, err
		}
		ready := r.State == RentalRunning && r.ExtendHours == 0 && h.st.Nodes[r.Name] != nil
		return *r, ready || (r.State != RentalPending && r.State != RentalCreating && r.State != RentalRunning), nil
	})
}

// Work makes the providers have the servers they should: it creates approved
// ones, deletes expired ones, and looks for ones nobody knows. Servers are found
// by their label, so a crash or a lost answer doesn't rent one twice.
func (h *Hub) Work(ctx context.Context) {
	h.work.Lock()
	defer h.work.Unlock()
	h.expire()
	var orphans []Orphan
	for _, p := range h.cfg.Market.Providers {
		if !p.CanRent() {
			continue
		}
		servers, err := p.Servers(ctx)
		if err != nil {
			slog.Error("listing rented servers", "provider", p.Name(), "err", err)
			orphans = append(orphans, h.orphansOf(p.Name())...)
			continue
		}
		orphans = append(orphans, h.workOn(ctx, p, servers)...)
	}
	h.mu.Lock()
	h.orphans = orphans
	h.mu.Unlock()
}

func (h *Hub) orphansOf(provider string) (out []Orphan) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, o := range h.orphans {
		if o.Provider == provider {
			out = append(out, o)
		}
	}
	return out
}

func (h *Hub) expire() {
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := false
	now := h.cfg.Now()
	for _, r := range h.st.Rentals {
		if (r.State == RentalCreating || r.State == RentalRunning) && !now.Before(r.Expires) {
			r.State, r.Message, changed = RentalDeleting, "its time was up", true
		}
	}
	// Old requests are of no use to anyone
	count := len(h.st.Rentals)
	h.st.Rentals = slices.DeleteFunc(h.st.Rentals, func(r *Rental) bool {
		return !r.active() && r.State != RentalPending && now.Sub(r.Created) > 90*24*time.Hour
	})
	if changed || count != len(h.st.Rentals) {
		h.saveOrLog()
	}
}

func (h *Hub) workOn(ctx context.Context, p market.Provider, servers []market.Server) (orphans []Orphan) {
	h.mu.Lock()
	var todo []Rental
	for _, r := range h.st.Rentals {
		if r.Offer.Provider == p.Name() && r.active() {
			todo = append(todo, *r)
		}
	}
	for _, s := range servers {
		if r := h.rental(s.RequestID); r == nil || !r.active() {
			orphans = append(orphans, Orphan{p.Name(), s.ID, s.RequestID, s.IPv4})
		}
	}
	tried := maps.Clone(h.st.NodeTokens)
	h.mu.Unlock()

	for _, r := range todo {
		var found []market.Server
		for _, s := range servers {
			if s.RequestID == r.ID {
				found = append(found, s)
			}
		}
		// A provider's list can lag behind. Only believe that a server isn't
		// there after a few looks, unless there was no try to make it yet.
		if len(found) > 0 {
			delete(h.missing, r.ID)
		} else if tried[r.ID] != "" {
			if h.missing[r.ID]++; h.missing[r.ID] < missingLooks {
				continue
			}
			delete(h.missing, r.ID)
		}
		log := slog.With("request", r.ID, "server", r.Name)
		switch r.State {
		case RentalCreating:
			if len(found) == 0 {
				s, err := h.create(ctx, p, r)
				if err != nil {
					log.Error("creating the server", "err", err)
					continue
				}
				log.Info("server created", "id", s.ID)
				found = append(found, s)
			}
			if found[0].Ordered {
				// Waiting for the provider costs nothing, and isn't what the time was asked for
				h.update(r.ID, func(r *Rental) {
					r.Expires = h.cfg.Now().UTC().Add(time.Duration(r.Hours) * time.Hour)
				})
			} else if found[0].IPv4 != "" {
				if err := h.install(ctx, p, r, found[0]); err != nil {
					log.Error("setting the server up", "err", err)
					h.problem(r.ID, "setting it up doesn't work yet: "+err.Error())
					continue
				}
				h.update(r.ID, func(r *Rental) {
					if r.State == RentalCreating {
						r.State = RentalRunning
					}
					r.ServerID, r.IPv4 = found[0].ID, found[0].IPv4
					if r.State == RentalRunning {
						r.Message = ""
					}
					delete(h.st.SetupSecrets, r.ID)
				})
			}
		case RentalRunning:
			if len(found) == 0 {
				h.gone(r.ID, "it was deleted at the provider")
			}
		case RentalDeleting:
			if len(found) == 0 {
				h.gone(r.ID, "")
			}
			for _, s := range found {
				if err := p.Delete(ctx, s); err != nil {
					log.Error("deleting the server", "err", err)
					h.problem(r.ID, cantDelete+err.Error())
				} else {
					log.Info("server deleted", "id", s.ID) // and gone once it isn't listed any more
				}
			}
		}
	}
	return orphans
}

func (h *Hub) update(id string, f func(*Rental)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.rental(id); r != nil {
		f(r)
		h.saveOrLog()
	}
}

// problem shows people and agents what goes wrong, until the next try works.
func (h *Hub) problem(id, what string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.rental(id); r != nil && r.active() && r.Message != short(what) {
		r.Message = short(what)
		h.saveOrLog()
	}
}

func (h *Hub) gone(id, why string) {
	h.update(id, func(r *Rental) {
		r.State = RentalDeleted
		if why != "" || strings.HasPrefix(r.Message, cantDelete) {
			r.Message = why
		}
		h.forget(r)
	})
}

// forget drops a rented machine with the claims on it. h.mu is held.
func (h *Hub) forget(r *Rental) {
	delete(h.st.NodeTokens, r.ID)
	delete(h.st.SetupSecrets, r.ID)
	delete(h.st.Settings, r.Name)
	if n := h.st.Nodes[r.Name]; n != nil && n.Rental == r.ID {
		delete(h.st.Nodes, r.Name)
		for _, c := range h.claimsOn(r.Name) {
			c.State, c.Ended = ClaimExpired, h.cfg.Now().UTC()
		}
	}
}

// spec is what a server is made and set up with: always the same for one request, as
// long as it isn't set up.
func (h *Hub) spec(r Rental) (market.Spec, error) {
	keys, err := h.cfg.SSHKeys()
	if err != nil {
		return market.Spec{}, fmt.Errorf("getting the SSH keys: %w", err)
	}
	if len(keys) == 0 {
		return market.Spec{}, errors.New("there are no SSH keys, so nobody could log in")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cur := h.rental(r.ID)
	if cur == nil || cur.State != RentalCreating {
		return market.Spec{}, errors.New("it was ended meanwhile")
	}
	secret := h.st.SetupSecrets[r.ID]
	if secret == "" {
		var hash string
		secret, hash = newSecret()
		h.st.SetupSecrets[r.ID], h.st.NodeTokens[r.ID] = secret, hash
		if err := h.save(); err != nil {
			return market.Spec{}, err
		}
	}
	return market.Spec{
		RequestID: r.ID,
		Name:      r.Name,
		Offer:     r.Offer,
		UserData:  userData(h.cfg.PublicURL, secret, keys),
		Secret:    secret,
		SSHKeys:   keys,
	}, nil
}

// install puts a system on servers that come without one.
func (h *Hub) install(ctx context.Context, p market.Provider, r Rental, s market.Server) error {
	installer, ok := p.(market.Installer)
	if !ok {
		return nil
	}
	spec, err := h.spec(r)
	if err != nil {
		return err
	}
	return installer.Install(ctx, s, spec)
}

func (h *Hub) create(ctx context.Context, p market.Provider, r Rental) (market.Server, error) {
	spec, err := h.spec(r)
	if err != nil {
		return market.Server{}, err
	}
	s, err := p.Create(ctx, spec)
	var refused *market.Refused
	if errors.As(err, &refused) && refused.Status != 429 {
		h.update(r.ID, func(r *Rental) {
			r.State, r.Message = RentalFailed, refused.Error()
			h.forget(r)
		})
	}
	return s, err
}
