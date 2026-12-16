package encryption

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
)

type FileCryptor struct {
	identities []age.Identity
	recipient  age.Recipient
	hybrid     bool
}

// NewFileCryptor parses fileKey, the age identity new files are encrypted
// to, and oldFileKeys, identities only used to decrypt files written before
// fileKey was introduced. Both X25519 (AGE-SECRET-KEY-1...) and hybrid
// post-quantum (AGE-SECRET-KEY-PQ-1...) identities are accepted.
func NewFileCryptor(fileKey string, oldFileKeys []string) (*FileCryptor, error) {
	identity, err := parseIdentity(fileKey)
	if err != nil {
		return nil, fmt.Errorf("tape file key: %w", err)
	}

	c := &FileCryptor{identities: []age.Identity{identity}}
	switch id := identity.(type) {
	case *age.HybridIdentity:
		c.recipient = id.Recipient()
		c.hybrid = true
	case *age.X25519Identity:
		c.recipient = id.Recipient()
	default:
		return nil, fmt.Errorf("tape file key: unsupported identity type %T", identity)
	}

	for i, oldFileKey := range oldFileKeys {
		oldIdentity, err := parseIdentity(oldFileKey)
		if err != nil {
			return nil, fmt.Errorf("old tape file key %d: %w", i, err)
		}
		c.identities = append(c.identities, oldIdentity)
	}
	return c, nil
}

// NewFileCryptorEncryptOnly returns a FileCryptor that encrypts to a single
// hybrid post-quantum recipient (age1pq1...) and cannot decrypt.
func NewFileCryptorEncryptOnly(recipientStr string) (*FileCryptor, error) {
	recipients, err := age.ParsePostQuantumRecipients(strings.NewReader(recipientStr))
	if err != nil {
		return nil, err
	}
	if len(recipients) != 1 {
		return nil, fmt.Errorf("expected exactly one recipient, got %d", len(recipients))
	}
	return &FileCryptor{
		recipient: recipients[0],
		hybrid:    true,
	}, nil
}

func parseIdentity(s string) (age.Identity, error) {
	identities, err := age.ParseIdentities(strings.NewReader(s))
	if err != nil {
		return nil, err
	}
	if len(identities) != 1 {
		return nil, fmt.Errorf("expected exactly one identity, got %d", len(identities))
	}
	return identities[0], nil
}

// IsPostQuantum reports whether new files are encrypted to a hybrid
// post-quantum recipient.
func (c *FileCryptor) IsPostQuantum() bool {
	return c.hybrid
}

// Encrypt encrypts src into dest. If progress is not nil, the plaintext is
// copied to it as it is read.
func (c *FileCryptor) Encrypt(src, dest string, progress io.Writer) error {
	err := c.encrypt(src, dest, progress)
	if err != nil {
		_ = os.Remove(dest)
		return err
	}

	return generateXattr(src, dest)
}

func (c *FileCryptor) EncryptMkdirAll(src, dest string, progress io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return c.Encrypt(src, dest, progress)
}

// Decrypt decrypts src into dest. If progress is not nil, the ciphertext is
// copied to it as it is read.
func (c *FileCryptor) Decrypt(src, dest string, progress io.Writer) error {
	err := c.decrypt(src, dest, progress)
	if err != nil {
		_ = os.Remove(dest)
		return err
	}

	return retrieveXattr(src, dest)
}

func (c *FileCryptor) DecryptMkdirAll(src, dest string, progress io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return c.Decrypt(src, dest, progress)
}

func (c *FileCryptor) encrypt(src, dest string, progress io.Writer) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = srcFile.Close() }()

	destFile, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer func() { _ = destFile.Close() }()

	writer, err := age.Encrypt(destFile, c.recipient)
	if err != nil {
		return err
	}

	var reader io.Reader = srcFile
	if progress != nil {
		reader = io.TeeReader(srcFile, progress)
	}

	_, err = io.Copy(writer, reader)
	if err != nil {
		return err
	}
	// Writes the final chunk, so its error must not be dropped
	if err = writer.Close(); err != nil {
		return err
	}
	// LTFS may only report write errors on close
	return destFile.Close()
}

func (c *FileCryptor) decrypt(src, dest string, progress io.Writer) error {
	if len(c.identities) == 0 {
		return errors.New("this FileCryptor instance is not configured for decryption")
	}

	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = srcFile.Close() }()

	destFile, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer func() { _ = destFile.Close() }()

	var srcReader io.Reader = srcFile
	if progress != nil {
		srcReader = io.TeeReader(srcFile, progress)
	}

	reader, err := age.Decrypt(srcReader, c.identities...)
	if err != nil {
		return err
	}

	_, err = io.Copy(destFile, reader)
	if err != nil {
		return err
	}
	return destFile.Close()
}
