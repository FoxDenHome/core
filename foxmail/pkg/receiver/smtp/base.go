package smtp

import (
	"log"
	"time"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
	"github.com/FoxDenHome/core/foxmail/pkg/metrics"
	"github.com/FoxDenHome/core/foxmail/pkg/receiver/auth"
	smtp "github.com/FoxDenHome/core/foxmail/internal/gosmtp"
)

type SMTP struct {
	srv  *smtp.Server
	auth auth.Authenticator
}

func New(cfg *config.SmtpReceiver) *SMTP {
	s := &SMTP{
		auth: auth.Get(),
	}
	s.srv = smtp.NewServer(s)
	s.srv.Addr = cfg.Listener
	s.srv.Domain = cfg.Domain
	s.srv.Greeting = cfg.Greeting
	s.srv.ReadTimeout = 10 * time.Second
	s.srv.WriteTimeout = 10 * time.Second
	s.srv.MaxMessageBytes = 1024 * 1024
	s.srv.MaxRecipients = 50
	s.srv.AllowInsecureAuth = true
	s.srv.AuthDisabled = !s.auth.SupportsUserPassword()
	return s
}

func (s *SMTP) ListenAndServe() error {
	pwAuthStr := "ON"
	if s.srv.AuthDisabled {
		pwAuthStr = "OFF"
	}
	log.Printf("Listening for incoming SMTP on %s (auth %s)", s.srv.Addr, pwAuthStr)
	return s.srv.ListenAndServe()
}

func (s *SMTP) NewSession(conn *smtp.Conn) (smtp.Session, error) {
	sess := &Session{
		remoteAddr: conn.Conn().RemoteAddr(),
		ctx:        conn.Context(),
		srv:        s,
	}
	sess.fullReset()
	metrics.ConnectionsTotal.WithLabelValues("smtp").Inc()
	return sess, nil
}
