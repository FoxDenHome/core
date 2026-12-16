package dkim

import (
	"bytes"
	"fmt"
	"time"

	"github.com/FoxDenHome/core/foxmail/pkg/mail"
	"github.com/FoxDenHome/core/foxmail/pkg/util"
	dkim "github.com/emersion/go-msgauth/dkim"
)

type domainCfg struct {
	dkim.SignOptions
	Ttl             time.Duration
	IdentifierLocal string
	PublicKey       string
}

var domainConfigs map[string]*domainCfg

func Signed(mail *mail.Mail) ([]byte, error) {
	signer := domainConfigs[util.MailToDomain(mail.From())]
	if signer == nil {
		return mail.Data(), nil
	}

	signOpts := &signer.SignOptions
	if signer.Ttl > 0 || signer.IdentifierLocal != "" {
		signOptsCopy := signer.SignOptions
		if signer.Ttl > 0 {
			signOptsCopy.Expiration = time.Now().Add(signer.Ttl)
		}
		if signer.IdentifierLocal != "" {
			signOptsCopy.Identifier = fmt.Sprintf("%s@%s", signer.IdentifierLocal, signer.Domain)
		}
		signOpts = &signOptsCopy
	}

	var signedBuf bytes.Buffer
	err := dkim.Sign(&signedBuf, bytes.NewReader(mail.Data()), signOpts)
	if err != nil {
		return nil, err
	}
	return signedBuf.Bytes(), nil
}
