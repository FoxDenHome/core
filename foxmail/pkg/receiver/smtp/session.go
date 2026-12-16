package smtp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"

	"github.com/FoxDenHome/core/foxmail/pkg/mail"
	"github.com/FoxDenHome/core/foxmail/pkg/metrics"
	"github.com/FoxDenHome/core/foxmail/pkg/receiver/auth"
	"github.com/FoxDenHome/core/foxmail/pkg/sender"
	smtp "github.com/FoxDenHome/core/foxmail/internal/gosmtp"
)

// A Session is returned after EHLO.
type Session struct {
	remoteAddr net.Addr
	ctx        context.Context
	sendOpts   *sender.SendOpts
	from       string
	to         []string
	data       []byte
	srv        *SMTP

	username string
	password string
}

// Ensure we conform to smtp.Session and auth.Target
var _ smtp.Session = &Session{}
var _ auth.Target = &Session{}

func (s *Session) AuthPlain(username, password string) error {
	_ = s.Logout()
	s.username = username
	s.password = password
	return nil
}

func (s *Session) Mail(from string, opts *smtp.MailOptions) error {
	ok, err := s.srv.auth.CanSend(s, from)
	if err != nil {
		log.Printf("Error from auth.CanSend in SMTP: %v", err)
		return err
	}
	if !ok {
		log.Printf("Rejected sender %s from client %s", from, s.remoteAddr.String())
		metrics.RejectedTotal.WithLabelValues(from).Inc()
		return fmt.Errorf("not allowed to send from %s", from)
	}
	s.sendOpts.RequireTLS = opts.RequireTLS
	s.from = from
	return nil
}

func (s *Session) Rcpt(to string) error {
	s.to = append(s.to, to)
	return nil
}

func (s *Session) Data(r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	if s.from == "" {
		return errors.New("missing from")
	}
	if len(s.to) < 1 {
		return errors.New("missing to")
	}

	defer s.Reset()

	identStr := s.remoteAddr.String()
	if s.username != "" {
		identStr = fmt.Sprintf("%s (as %s)", identStr, s.username)
	}

	errs := make(map[string]error)
	for _, to := range s.to {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		toSend := mail.New(s.from, to, data)
		sender.AddHeaders(toSend)
		toSend.AddHeader("Received", fmt.Sprintf("from %s\r\n    by %s (foxMail) with ESMTP\r\n    for <%s>", identStr, s.srv.srv.Domain, to))
		err = sender.Send(s.ctx, toSend, s.sendOpts)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			errs[to] = err
			log.Printf("error sending email to %s: %v", to, err)
		}
	}

	if len(errs) > 0 {
		errStrs := make([]string, 0, len(errs))
		for to, err := range errs {
			errStrs = append(errStrs, fmt.Sprintf("%s: %s", to, err))
		}
		return errors.New(strings.Join(errStrs, "\n"))
	}
	return nil
}

func (s *Session) Reset() {
	s.to = make([]string, 0)
	s.from = ""
	s.data = nil
	s.sendOpts = &sender.SendOpts{}
}

func (s *Session) Logout() error {
	s.Reset()
	s.username = ""
	s.password = ""
	return nil
}

func (s *Session) fullReset() {
	_ = s.Logout()
}

func (s *Session) Username() string {
	return s.username
}

func (s *Session) Password() string {
	return s.password
}

func (s *Session) RemoteAddress() net.Addr {
	return s.remoteAddr
}
