package dkim

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
)

func init() {
	initStorage()
	http.HandleFunc("/dkim.json", handleDKIMJSON)
}

func handleDKIMJSON(wr http.ResponseWriter, r *http.Request) {
	result := make(map[string]string)
	for _, cfg := range domainConfigs {
		result[fmt.Sprintf("%s._domainkey.%s", cfg.Selector, cfg.Domain)] = cfg.PublicKey
	}
	wr.Header().Add("Content-Type", "application/json")
	m := json.NewEncoder(wr)
	err := m.Encode(result)
	if err != nil {
		log.Printf("Error encoding dkim.json reply: %v", err)
	}
}
