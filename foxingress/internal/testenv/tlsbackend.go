package testenv

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"testing"
	"time"
)

// TLSBackend is an HTTPS origin server. foxIngress only sniffs the SNI and
// forwards the bytes untouched, so a real handshake terminating here is what
// proves the ClientHello was replayed verbatim.
type TLSBackend struct {
	TCPBackend
	roots *x509.CertPool
}

// RootCAs trusts this backend's self-signed certificate.
func (b *TLSBackend) RootCAs() *x509.CertPool {
	return b.roots
}

// Client returns an HTTPS client that trusts this backend and sends every
// request to addr, while still taking its SNI and certificate validation from
// the hostname in the URL. That is what lets a test drive SNI routing without
// touching DNS.
func (b *TLSBackend) Client(t *testing.T, addr string) *http.Client {
	t.Helper()

	return &http.Client{
		Transport: &http.Transport{
			DialTLSContext: func(ctx context.Context, network, target string) (net.Conn, error) {
				serverName, _, err := net.SplitHostPort(target)
				if err != nil {
					serverName = target
				}

				dialer := &tls.Dialer{Config: &tls.Config{
					RootCAs:    b.roots,
					ServerName: serverName,
					MinVersion: tls.VersionTLS12,
				}}
				return dialer.DialContext(ctx, network, addr)
			},
			DisableKeepAlives: true,
		},
		Timeout: 10 * time.Second,
	}
}

// StartTLSBackend starts an HTTPS origin whose certificate is valid for the
// given DNS names. It records the SNI server name of every handshake.
func StartTLSBackend(t *testing.T, name string, proxyProtocol bool, dnsNames ...string) *TLSBackend {
	t.Helper()

	b := &TLSBackend{}
	cert, roots := selfSignedCert(t, dnsNames)
	b.roots = roots

	ln := listenLoopback(t)
	b.host, b.port = splitHostPort(t, ln.Addr())

	serveLn := ln
	if proxyProtocol {
		serveLn = &proxyStripListener{Listener: ln, rec: &b.recorder}
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			b.addHost(hello.ServerName)
			return nil, nil
		},
		Certificates: []tls.Certificate{cert},
	}

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Backend", name)
			_, _ = fmt.Fprintf(w, "%s|%s", name, r.URL.Path)
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveAndClose(t, srv, tls.NewListener(serveLn, tlsCfg))

	return b
}

func selfSignedCert(t *testing.T, dnsNames []string) (tls.Certificate, *x509.CertPool) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate test key: %v", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "foxIngress test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              dnsNames,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create test certificate: %v", err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse test certificate: %v", err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(leaf)

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}
