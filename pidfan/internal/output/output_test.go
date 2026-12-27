package output

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenLinkHub(t *testing.T) {
	manual := true
	speeds := map[int]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/devices/HUB", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"code":200,"device":{"devices":{"15":{"temperature":43.2,"rpm":2700},"7":{"temperature":0}}}}`)
	})
	mux.HandleFunc("POST /api/speed/manual", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DeviceID  string `json:"deviceId"`
			ChannelID int    `json:"channelId"`
			Value     int    `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.DeviceID != "HUB" {
			t.Errorf("bad request %+v: %v", body, err)
		}
		if !manual {
			_, _ = io.WriteString(w, `{"code":405,"status":0,"message":"manual flag"}`)
			return
		}
		speeds[body.ChannelID] = body.Value
		_, _ = io.WriteString(w, `{"code":200,"status":1,"message":"ok"}`)
	})
	server := httptest.NewServer(mux)
	hub := OpenLinkHub{URL: server.URL + "/", Device: "HUB"}

	hub.Refresh(t.Context())
	if v, err := hub.Read("15"); err != nil || v != 43.2 {
		t.Fatalf("%v, %v", v, err)
	}
	for _, channel := range []string{"7", "99"} { // not read yet, not there
		if _, err := hub.Read(channel); err == nil {
			t.Errorf("channel %s: no error", channel)
		}
	}
	if err := hub.Set(t.Context(), []int{13, 14}, 41.6); err != nil || speeds[13] != 42 || speeds[14] != 42 {
		t.Fatalf("%v, %v", speeds, err)
	}
	manual = false
	if hub.Set(t.Context(), []int{13}, 50) == nil {
		t.Fatal("no error without manual mode")
	}

	server.Close()
	hub.Refresh(t.Context())
	if _, err := hub.Read("15"); err == nil {
		t.Fatal("kept a temperature from before OpenLinkHub stopped")
	}
}

func TestECRequest(t *testing.T) {
	if ecIoctl != 0xC014EC00 {
		t.Fatalf("ioctl %#x", ecIoctl)
	}
	got := ecRequest(ecCmdSetFanDuty, []byte{42, 0, 0, 0})
	want := []byte{0, 0, 0, 0, 0x24, 0, 0, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0xff, 0, 0, 0, 42, 0, 0, 0}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x", got)
	}
}
