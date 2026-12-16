package dkim

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
	dkim "github.com/emersion/go-msgauth/dkim"
)

func getDKIMPubFile(dkimCfg config.SenderDkim, domain string) string {
	return path.Join(config.DataDir, "dkim", "public", fmt.Sprintf("%s-%s.db", dkimCfg.Selector, domain))
}

func getDKIMPrivFile(dkimCfg config.SenderDkim, domain string) string {
	return path.Join(config.DataDir, "dkim", "private", fmt.Sprintf("%s-%s.pem", dkimCfg.Selector, domain))
}

func formatDKIMPub(pubKey crypto.PublicKey) (string, error) {
	// Save public key (DNS TXT record format)
	pkixPub, err := x509.MarshalPKIXPublicKey(pubKey)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v=DKIM1; k=rsa; p=%s", base64.StdEncoding.EncodeToString(pkixPub)), nil
}

func generateDKIMKey(dkimCfg config.SenderDkim, domain string) error {
	keyBits := 2048
	if dkimCfg.RSAKeyBits > 0 {
		keyBits = dkimCfg.RSAKeyBits
	}
	dkimKey, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		return err
	}

	// Save private key
	fh, err := os.OpenFile(getDKIMPrivFile(dkimCfg, domain), os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	err = pem.Encode(fh, &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(dkimKey),
	})
	_ = fh.Close()
	if err != nil {
		return err
	}

	// Save public key (DNS TXT record format)
	pubKey, err := formatDKIMPub(&dkimKey.PublicKey)
	if err != nil {
		return err
	}
	fh, err = os.Create(getDKIMPubFile(dkimCfg, domain))
	if err != nil {
		return err
	}

	// TODO: Split TXT record so this is actually valid BIND
	_, err = fmt.Fprintf(fh, "%s._domainkey IN TXT \"%s\"\n", dkimCfg.Selector, pubKey)
	_ = fh.Close()
	return err
}

func getDKIMKey(dkimCfg config.SenderDkim, domain string) (crypto.Signer, error) {
	dkimFile := getDKIMPrivFile(dkimCfg, domain)
	_, err := os.Stat(dkimFile)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}

		err = generateDKIMKey(dkimCfg, domain)
		if err != nil {
			return nil, err
		}
	}

	data, err := os.ReadFile(dkimFile)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "RSA PRIVATE KEY" {
		return nil, errors.New("no or invalid PEM block")
	}
	sig, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	return sig, nil
}

func initStorage() {
	dkimDir := path.Join(config.DataDir, "dkim")
	dkimPrivateDir := path.Join(dkimDir, "private")
	dkimPublicDir := path.Join(dkimDir, "public")

	err := os.MkdirAll(dkimDir, 0o755)
	if err != nil {
		panic(err)
	}
	err = os.MkdirAll(dkimPrivateDir, 0o700)
	if err != nil {
		panic(err)
	}
	err = os.Chmod(dkimPrivateDir, 0o700)
	if err != nil {
		panic(err)
	}
	err = os.MkdirAll(dkimPublicDir, 0o755)
	if err != nil {
		panic(err)
	}

	dkimCfg := config.Get().Sender.Dkim

	domainConfigs = make(map[string]*domainCfg)
	for _, dom := range dkimCfg.Domains {
		signer := dkim.SignOptions{
			Domain:     strings.ToLower(dom),
			Selector:   dkimCfg.Selector,
			HeaderKeys: dkimCfg.Headers,
		}
		if dkimCfg.Canonicalization.Header != "" {
			signer.HeaderCanonicalization = dkim.Canonicalization(dkimCfg.Canonicalization.Header)
		}
		if dkimCfg.Canonicalization.Body != "" {
			signer.BodyCanonicalization = dkim.Canonicalization(dkimCfg.Canonicalization.Body)
		}
		signer.Signer, err = getDKIMKey(dkimCfg, signer.Domain)
		if err != nil {
			panic(err)
		}
		pubKey, err := formatDKIMPub(signer.Signer.Public())
		if err != nil {
			panic(err)
		}
		domainConfigs[signer.Domain] = &domainCfg{
			SignOptions:     signer,
			Ttl:             dkimCfg.Ttl,
			IdentifierLocal: dkimCfg.Identifier,
			PublicKey:       pubKey,
		}
	}
}
