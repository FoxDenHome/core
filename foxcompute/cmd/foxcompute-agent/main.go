// foxcompute-agent tells the hub what this machine is and how busy it is, and
// passes on which claims need a login to foxcompute-logins. It only makes
// outgoing requests, and has no rights itself.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	neturl "net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/collect"
	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

func main() {
	hub := flag.String("hub", "https://compute.foxden.network", "URL of the hub")
	tokenFile := flag.String("token-file", "", "file with the agent token")
	hostname := flag.String("hostname", "", "name to report as, if not the host name")
	metaFile := flag.String("meta", "", "JSON file with what the machine offers (report.Meta)")
	interval := flag.Duration("interval", 15*time.Second, "time between reports")
	disks := flag.String("disks", "/,/home,/tmp", "comma-separated paths whose filesystems to report")
	dmi := flag.String("dmi", "/sys/firmware/dmi/tables/DMI", "SMBIOS table (or a copy, as only root can read it)")
	pciIDs := flag.String("pci-ids", "/usr/share/misc/pci.ids", "pci.ids, for GPU names")
	nvidiaSMI := flag.String("nvidia-smi", "", "path of nvidia-smi")
	ordersFile := flag.String("orders", "", "file to write the claims that need a login to")
	untrusted := flag.Bool("untrusted", false, "foxcompute-logins can keep claims off the network here")
	loginsFile := flag.String("logins", "", "file foxcompute-logins writes what became of them to")
	claimUIDs := flag.Int("claim-uids", 0, "on a Mac, the UID that login N of the claims is N above")
	once := flag.Bool("print", false, "print one report and exit")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var meta report.Meta
	if *metaFile != "" {
		b, err := os.ReadFile(*metaFile)
		if err == nil {
			err = json.Unmarshal(b, &meta)
		}
		if err != nil {
			fatal("reading -meta", err)
		}
	}
	c := collect.New(collect.Options{
		Hostname:  *hostname,
		Disks:     strings.Split(*disks, ","),
		DMI:       *dmi,
		PCIIDs:    *pciIDs,
		NvidiaSMI: *nvidiaSMI,
		ClaimUIDs: *claimUIDs,
	})
	collectOne := func() report.Report {
		r := c.Collect(ctx)
		r.Meta = meta
		r.Meta.CanUntrusted = *untrusted
		if b, err := os.ReadFile(*loginsFile); err == nil {
			if err := json.Unmarshal(b, &r.Logins); err != nil {
				slog.Error("reading the logins", "err", err)
			}
		}
		if *loginsFile != "" {
			if _, err := os.Stat(filepath.Join(filepath.Dir(*loginsFile), report.Blocked)); err == nil {
				r.Meta.Logins, r.Logins = 0, nil
			}
		}
		return r
	}
	collectOne() // the first one has no rates yet

	if *once {
		time.Sleep(time.Second)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(collectOne()); err != nil {
			fatal("printing", err)
		}
		return
	}

	token, err := os.ReadFile(*tokenFile)
	if err != nil {
		fatal("reading -token-file", err)
	}
	auth := "Bearer " + strings.TrimSpace(string(token))
	url := strings.TrimSuffix(*hub, "/") + "/agent/report"
	client := &http.Client{Timeout: 10 * time.Second}

	// Agents wait for their logins, so these don't
	changed := make(chan struct{}, 1)
	if *ordersFile != "" {
		host := collectOne().Hostname
		go followOrders(ctx, strings.TrimSuffix(*hub, "/")+"/agent/orders", auth, host, *ordersFile)
		go watch(ctx, *loginsFile, changed)
	}

	failing := false
	next := time.NewTimer(time.Second)
	for {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
		case <-changed:
		}
		err := send(ctx, client, url, auth, collectOne())
		if ctx.Err() != nil {
			return
		}
		// Only what changes: a laptop away from home would log this all day
		if err != nil && !failing {
			slog.Warn("reports are not getting through", "err", err)
		} else if err == nil && failing {
			slog.Info("reports are getting through again")
		}
		failing = err != nil
		next.Reset(*interval)
	}
}

func send(ctx context.Context, client *http.Client, url, auth string, r report.Report) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// followOrders keeps the file as the hub says. If the hub can't be reached, the
// file stays, and the claims in it end when they were going to.
func followOrders(ctx context.Context, url, auth, host, file string) {
	client := &http.Client{Timeout: time.Minute}
	hash := ""
	for ctx.Err() == nil {
		o, err := getOrders(ctx, client, url+"?"+neturl.Values{"node": {host}, "hash": {hash}}.Encode(), auth)
		if err == nil && o.Hash != hash {
			var b []byte
			if b, err = json.Marshal(o); err == nil {
				if err = os.WriteFile(file+".new", b, 0o600); err == nil {
					err = os.Rename(file+".new", file)
				}
			}
			if err != nil {
				slog.Error("writing the orders", "err", err)
			} else {
				hash = o.Hash
			}
		}
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
}

func getOrders(ctx context.Context, client *http.Client, url, auth string) (report.Orders, error) {
	var o report.Orders
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return o, err
	}
	req.Header.Set("Authorization", auth)
	resp, err := client.Do(req)
	if err != nil {
		return o, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return o, errors.New(resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&o); err != nil {
		return o, err
	}
	if o.Hash == "" { // some other JSON: an empty list would end all claims
		return o, errors.New("no orders in the answer")
	}
	return o, nil
}

func watch(ctx context.Context, file string, changed chan<- struct{}) {
	var last []byte
	for ctx.Err() == nil {
		if b, err := os.ReadFile(file); err == nil && !bytes.Equal(b, last) {
			last = b
			select {
			case changed <- struct{}{}:
			default:
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func fatal(what string, err error) {
	slog.Error(what, "err", err)
	os.Exit(1)
}
