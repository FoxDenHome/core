package cast

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// launchPollInterval spaces GET_STATUS requests while an app starts, and
// launchTimeout bounds the wait.
const (
	launchPollInterval = 500 * time.Millisecond
	launchTimeout      = 30 * time.Second
)

// ReceiverStatus is the receiver platform's RECEIVER_STATUS.
type ReceiverStatus struct {
	Applications []Application `json:"applications"`
	Volume       Volume        `json:"volume"`
}

// Application is a running receiver app.
type Application struct {
	AppID        string `json:"appId"`
	DisplayName  string `json:"displayName"`
	SessionID    string `json:"sessionId"`
	TransportID  string `json:"transportId"`
	StatusText   string `json:"statusText"`
	IsIdleScreen bool   `json:"isIdleScreen"`
	Namespaces   []struct {
		Name string `json:"name"`
	} `json:"namespaces"`
}

// Volume is the device volume.
type Volume struct {
	Level float64 `json:"level"`
	Muted bool    `json:"muted"`
}

// app returns the running app with appID, if any.
func (s *ReceiverStatus) app(appID string) *Application {
	for i := range s.Applications {
		if s.Applications[i].AppID == appID {
			return &s.Applications[i]
		}
	}
	return nil
}

// session returns the running app with sessionID, if any.
func (s *ReceiverStatus) session(sessionID string) *Application {
	for i := range s.Applications {
		if s.Applications[i].SessionID == sessionID {
			return &s.Applications[i]
		}
	}
	return nil
}

func parseReceiverStatus(m *message) (*ReceiverStatus, error) {
	var body struct {
		Status ReceiverStatus `json:"status"`
	}
	if err := json.Unmarshal(m.payload, &body); err != nil {
		return nil, fmt.Errorf("cast: RECEIVER_STATUS: %w", err)
	}
	return &body.Status, nil
}

func (c *Client) receiverRequest(ctx context.Context, payload map[string]any) (*ReceiverStatus, error) {
	m, err := c.request(ctx, namespaceReceiver, platformReceiverID, payload)
	if err != nil {
		return nil, err
	}
	if m.Type != typeReceiverStatus {
		return nil, fmt.Errorf("cast: unexpected %s reply to %s", m.Type, payload["type"])
	}
	return parseReceiverStatus(m)
}

// ReceiverStatus asks the device which apps are running.
func (c *Client) ReceiverStatus(ctx context.Context) (*ReceiverStatus, error) {
	return c.receiverRequest(ctx, map[string]any{"type": typeGetStatus})
}

// Launch starts appID, or returns it if it is already running, once it has
// a transport to talk to.
func (c *Client) Launch(ctx context.Context, appID string) (*Application, error) {
	ctx, cancel := context.WithTimeout(ctx, launchTimeout)
	defer cancel()
	status, err := c.ReceiverStatus(ctx)
	if err != nil {
		return nil, err
	}
	if app := status.app(appID); app != nil && app.TransportID != "" {
		return app, nil
	}
	status, err = c.receiverRequest(ctx, map[string]any{"type": typeLaunch, "appId": appID})
	if err != nil {
		return nil, fmt.Errorf("launch %s: %w", appID, err)
	}
	// The reply may predate the app's start; later statuses list it.
	for {
		if app := status.app(appID); app != nil && app.TransportID != "" {
			return app, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("launch %s: %w", appID, ctx.Err())
		case <-time.After(launchPollInterval):
		}
		if status, err = c.ReceiverStatus(ctx); err != nil {
			return nil, err
		}
	}
}

// StopApp stops the app session sessionID, returning the device to its
// idle screen.
func (c *Client) StopApp(ctx context.Context, sessionID string) error {
	_, err := c.receiverRequest(ctx, map[string]any{"type": typeStop, "sessionId": sessionID})
	return err
}
