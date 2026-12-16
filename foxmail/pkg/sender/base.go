package sender

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
	"github.com/FoxDenHome/core/foxmail/pkg/mail"
	"github.com/FoxDenHome/core/foxmail/pkg/mail/dkim"
	"github.com/FoxDenHome/core/foxmail/pkg/mail/mtasts"
	"github.com/FoxDenHome/core/foxmail/pkg/metrics"
)

type SendOpts struct {
	RequireTLS bool
}

func Send(ctx context.Context, mail *mail.Mail, opts *SendOpts) error {
	if opts == nil {
		opts = &SendOpts{}
	}

	mxHosts, err := mail.MXHosts()
	if err != nil {
		return err
	}

	policy, err := mtasts.GetPolicy(mail.ToDomain())
	if err != nil {
		return err
	}

	if policy != nil {
		mail.AddHeader(
			"foxMail-MTA-STS",
			fmt.Sprintf(
				"version=%s mode=%s enforce=%v required=%v mx=%d",
				policy.Version,
				policy.Mode,
				policy.IsEnforced(),
				policy.IsRequired(),
				len(policy.MX),
			),
		)
	}

	signed, err := dkim.Signed(mail)
	if err != nil {
		return err
	}

	for _, host := range mxHosts {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if !policy.IsAllowed(host) {
			log.Printf("found MX record for MTA-STS invalid host %s on domain %s", host, policy.Domain)
			continue
		}

		err = nextSend(ctx, opts, mail.From(), mail.To(), signed, host)
		if err == nil {
			metrics.DeliveredTotal.WithLabelValues(mail.From()).Inc()
			return nil
		} else if errors.Is(err, context.Canceled) {
			return nil
		} else {
			log.Printf("failed to send E-Mail from %s via %s: %v", mail.From(), host, err)
			metrics.SendErrorsTotal.WithLabelValues(mail.From(), host).Inc()
		}
	}

	if err == nil {
		return fmt.Errorf("no valid MX hosts found for %s", mail.ToDomain())
	}
	return err
}

func AddHeaders(mail *mail.Mail) {
	for k, v := range config.Get().Sender.Headers {
		mail.AddHeader(k, v)
	}
}
