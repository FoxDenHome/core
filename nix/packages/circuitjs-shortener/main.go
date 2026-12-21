// circuitjs-shortener answers CircuitJS's "Create short URL" (GET /shorturl?v=<circuit>):
// it makes a foxCaves link to the circuit, which expires after 30 days, and answers the
// short URL as text. It runs beside circuitjs's nginx, which proxies /shorturl here.
//
// The foxCaves account comes from FOXCAVES_USERNAME and FOXCAVES_API_KEY.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const linkExpiry = 30 * 24 * time.Hour

type shortener struct {
	api    string
	user   string
	key    string
	client *http.Client
	now    func() time.Time
}

// What foxCaves' POST /api/v1/links answers: the link, or an error
type linkResponse struct {
	URL     string `json:"url"`
	Message string `json:"message"`
}

func (s *shortener) shorten(ctx context.Context, target string) (string, error) {
	body, err := json.Marshal(map[string]string{
		"target":     target,
		"expires_at": s.now().Add(linkExpiry).UTC().Format("2006-01-02T15:04:05.000Z07:00"),
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(s.user, s.key)

	res, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	var link linkResponse
	decodeErr := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&link)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		message := link.Message
		if message == "" {
			message = res.Status
		}
		return "", fmt.Errorf("foxCaves: %s", message)
	}
	if decodeErr != nil {
		return "", fmt.Errorf("foxCaves' answer: %w", decodeErr)
	}
	if link.URL == "" {
		return "", errors.New("foxCaves answered no url")
	}
	return link.URL, nil
}

// The first v in the query, decoded like decodeURIComponent: a "+" stays a "+" (CircuitJS's
// compressed circuits use it), unlike url.Values
func queryArg(rawQuery, name string) (string, error) {
	for part := range strings.SplitSeq(rawQuery, "&") {
		key, value, _ := strings.Cut(part, "=")
		if key == name {
			return url.PathUnescape(value)
		}
	}
	return "", nil
}

func (s *shortener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	circuit, err := queryArg(r.URL.RawQuery, "v")
	if err != nil || circuit == "" {
		http.Error(w, "Missing or empty 'v' parameter", http.StatusBadRequest)
		return
	}

	// nginx passes the scheme and host the page was loaded from
	scheme := r.Header.Get("X-Forwarded-Proto")
	if scheme != "https" {
		scheme = "http"
	}
	short, err := s.shorten(r.Context(), scheme+"://"+r.Host+"/circuitjs.html"+circuit)
	if err != nil {
		log.Printf("shortening failed: %v", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	_, _ = io.WriteString(w, short)
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8090", "address to listen on")
	api := flag.String("api", "https://foxcav.es/api/v1/links", "foxCaves' links API")
	flag.Parse()

	s := &shortener{
		api:    *api,
		user:   os.Getenv("FOXCAVES_USERNAME"),
		key:    os.Getenv("FOXCAVES_API_KEY"),
		client: &http.Client{Timeout: 30 * time.Second},
		now:    time.Now,
	}
	if s.user == "" || s.key == "" {
		log.Print("FOXCAVES_USERNAME or FOXCAVES_API_KEY is not set: shortening will fail")
	}

	mux := http.NewServeMux()
	mux.Handle("/shorturl", s)
	server := &http.Server{
		Addr:              *listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("listening on %s", *listen)
	log.Fatal(server.ListenAndServe())
}
