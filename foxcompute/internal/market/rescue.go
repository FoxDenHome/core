package market

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

//go:embed rescue.sh
var rescueTemplate string

// rescueScript is what Install runs in the rescue system.
func rescueScript(spec Spec) string {
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return strings.NewReplacer(
		"@HOSTNAME@", spec.Name, // the hub only takes a-z, 0-9 and -
		"@KEYS@", encode(strings.Join(spec.SSHKeys, "\n")+"\n"),
		"@USERDATA@", encode(spec.UserData),
	).Replace(rescueTemplate)
}

// setupKey is the key a server is ordered with. It only gets into its rescue system.
func setupKey(secret string) (ssh.Signer, error) {
	if secret == "" {
		return nil, errors.New("no secret to make the SSH key from")
	}
	seed := sha256.Sum256([]byte("foxcompute setup key\x00" + secret))
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed[:]))
}

func authorizedKey(s ssh.Signer) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))
}

// fingerprint is in the form Robot has those of our keys in.
func fingerprint(k ssh.PublicKey) string { return ssh.FingerprintLegacyMD5(k) }

// isKey tells whether a fingerprint is that of a key. Robot has SHA256 ones without the
// usual prefix for host keys, though its documentation shows MD5.
func isKey(k ssh.PublicKey, print string) bool {
	return strings.TrimPrefix(print, "SHA256:") == strings.TrimPrefix(ssh.FingerprintSHA256(k), "SHA256:") ||
		strings.TrimPrefix(print, "MD5:") == fingerprint(k)
}

// The algorithms for the types of keys, as Robot calls them
var hostKeyAlgorithms = []struct {
	kind string
	algs []string
}{
	{"ED25519", []string{ssh.KeyAlgoED25519}},
	{"ECDSA", []string{ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521}},
	{"RSA", []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}},
}

// runSSH feeds a script to bash on the server, as root.
func runSSH(ctx context.Context, s Server, secret, script string) error {
	return runSSHAt(ctx, net.JoinHostPort(s.IPv4, "22"), s.HostKeys, secret, script)
}

func runSSHAt(ctx context.Context, addr string, hostKeys map[string]string, secret, script string) error {
	var algs []string
	for _, a := range hostKeyAlgorithms {
		if hostKeys[a.kind] != "" {
			algs = append(algs, a.algs...)
		}
	}
	if len(algs) == 0 {
		// The script has the server's token, so not without knowing who gets it
		return errors.New("the provider hasn't told the server's SSH host key")
	}
	signer, err := setupKey(secret)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close() //nolint:errcheck
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	c, chans, reqs, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
		User:              "root",
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyAlgorithms: algs,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			for _, f := range hostKeys {
				if isKey(key, f) {
					return nil
				}
			}
			return fmt.Errorf("its SSH host key %s isn't the one the provider told", ssh.FingerprintSHA256(key))
		},
	})
	if err != nil {
		return err
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close() //nolint:errcheck
	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close() //nolint:errcheck
	var out bytes.Buffer
	session.Stdin, session.Stdout, session.Stderr = strings.NewReader(script), &out, &out
	if err := session.Run("bash -s"); err != nil {
		msg := strings.TrimSpace(out.String())
		return fmt.Errorf("%w: %s", err, msg[max(0, len(msg)-500):])
	}
	return nil
}
