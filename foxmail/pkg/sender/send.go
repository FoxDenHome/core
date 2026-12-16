package sender

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"

	smtp "github.com/FoxDenHome/core/foxmail/internal/gosmtp"
	"golang.org/x/net/proxy"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
)

type SendDialer interface {
	proxy.Dialer
	proxy.ContextDialer
}

var sendDialer SendDialer

// TODO: MTA-STS support

func nextSend(ctx context.Context, opts *SendOpts, from string, to string, data []byte, host string) error {
	cfg := config.Get().Sender

	if sendDialer == nil {
		var dialer SendDialer = &net.Dialer{}
		if cfg.Proxy != "" {
			proxyUrl, proxyErr := url.Parse(cfg.Proxy)
			if proxyErr != nil {
				return fmt.Errorf("failed to parse proxy URL proxy dialer %s: %w", cfg.Proxy, proxyErr)
			}
			dialerRaw, proxyErr := proxy.FromURL(proxyUrl, dialer)
			if proxyErr != nil {
				return fmt.Errorf("failed to create proxy dialer %s: %w", cfg.Proxy, proxyErr)
			}
			dialer = dialerRaw.(SendDialer)
		}
		sendDialer = dialer
	}

	conn, err := sendDialer.DialContext(ctx, "tcp", fmt.Sprintf("%s:25", host))
	if err != nil {
		return fmt.Errorf("failed to Dial %s: %w", host, err)
	}

	clt, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("failed to NewClient %s: %w", host, err)
	}
	defer func() {
		_ = clt.Close()
	}()

	err = clt.Hello(cfg.Domain)
	if err != nil {
		return fmt.Errorf("failed to Hello %s: %w", host, err)
	}

	if hasTls, _ := clt.Extension("STARTTLS"); hasTls {
		err = clt.StartTLS(&tls.Config{
			ServerName: host,
		})
		if err != nil {
			return fmt.Errorf("failed to StartTLS %s: %w", host, err)
		}
	} else if cfg.RequireTLS || opts.RequireTLS {
		return fmt.Errorf("server %s does not support TLS, but required", host)
	}

	err = clt.SendMail(from, []string{to}, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("failed to SendMail %s: %w", host, err)
	}
	return nil
}
