package encryption

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
)

// generateX25519Identity makes a pre-post-quantum key, like the ones tapes
// written before the migration to hybrid keys are encrypted to.
func generateX25519Identity() (*age.X25519Identity, error) {
	return age.GenerateX25519Identity() //nolint:staticcheck // deliberately testing legacy X25519 keys
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	x25519, err := generateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	hybrid, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{x25519.String(), hybrid.String()} {
		cryptor, err := NewFileCryptor(key, nil)
		if err != nil {
			t.Fatal(err)
		}
		testRoundTrip(t, cryptor)
	}
}

func testRoundTrip(t *testing.T, cryptor *FileCryptor) {
	t.Helper()

	sizes := []int{0, 1, 64 << 10, 64<<10 + 1, 5<<20 + 12345}
	for _, size := range sizes {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		enc := filepath.Join(dir, "enc")
		dec := filepath.Join(dir, "dec")

		data := make([]byte, size)
		_, _ = rand.Read(data)
		if err := os.WriteFile(src, data, 0o644); err != nil {
			t.Fatal(err)
		}

		var encProgress, decProgress bytes.Buffer
		if err := cryptor.encrypt(src, enc, &encProgress); err != nil {
			t.Fatalf("size %d: encrypt: %v", size, err)
		}
		if err := cryptor.decrypt(enc, dec, &decProgress); err != nil {
			t.Fatalf("size %d: decrypt: %v", size, err)
		}

		got, err := os.ReadFile(dec)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("size %d: round trip mismatch", size)
		}
		if encProgress.Len() != size {
			t.Fatalf("size %d: encrypt progress reported %d bytes", size, encProgress.Len())
		}
		encInfo, err := os.Stat(enc)
		if err != nil {
			t.Fatal(err)
		}
		if int64(decProgress.Len()) != encInfo.Size() {
			t.Fatalf("size %d: decrypt progress reported %d bytes, ciphertext is %d", size, decProgress.Len(), encInfo.Size())
		}
	}
}

func writeEncrypted(t *testing.T, cryptor *FileCryptor, dir, name string, data []byte) string {
	t.Helper()
	src := filepath.Join(dir, name+".src")
	enc := filepath.Join(dir, name+".enc")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cryptor.encrypt(src, enc, nil); err != nil {
		t.Fatal(err)
	}
	return enc
}

func headerHas(t *testing.T, path, stanza string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	header, _, _ := bytes.Cut(data, []byte("\n---"))
	return bytes.Contains(header, []byte("\n-> "+stanza+" "))
}

// TestMigrateToHybrid checks that after moving an X25519 key to the old keys
// and adding a hybrid key, files from before and after decrypt and new files
// are encrypted only to the hybrid key.
func TestMigrateToHybrid(t *testing.T) {
	oldIdentity, err := generateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	newIdentity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	before, err := NewFileCryptor(oldIdentity.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if before.IsPostQuantum() {
		t.Fatal("X25519 cryptor reports post-quantum")
	}
	after, err := NewFileCryptor(newIdentity.String(), []string{oldIdentity.String()})
	if err != nil {
		t.Fatal(err)
	}
	if !after.IsPostQuantum() {
		t.Fatal("hybrid cryptor does not report post-quantum")
	}
	newOnly, err := NewFileCryptor(newIdentity.String(), nil)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	oldData := []byte("written before the migration")
	newData := []byte("written after the migration")
	oldEnc := writeEncrypted(t, before, dir, "old", oldData)
	newEnc := writeEncrypted(t, after, dir, "new", newData)

	if !headerHas(t, oldEnc, "X25519") {
		t.Fatal("old file has no X25519 stanza")
	}
	if !headerHas(t, newEnc, "mlkem768x25519") || headerHas(t, newEnc, "X25519") {
		t.Fatal("new file is not encrypted only to the hybrid key")
	}

	for _, tc := range []struct {
		name string
		enc  string
		data []byte
	}{{"old", oldEnc, oldData}, {"new", newEnc, newData}} {
		dec := filepath.Join(dir, tc.name+".dec")
		if err := after.decrypt(tc.enc, dec, nil); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got, err := os.ReadFile(dec)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, tc.data) {
			t.Fatalf("%s: round trip mismatch", tc.name)
		}
	}

	if err := newOnly.decrypt(oldEnc, filepath.Join(dir, "old.fail"), nil); err == nil {
		t.Fatal("old file decrypted without the old key")
	}
}

func TestEncryptOnlyHybrid(t *testing.T) {
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	cryptor, err := NewFileCryptorEncryptOnly(identity.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	if !cryptor.IsPostQuantum() {
		t.Fatal("hybrid recipient does not report post-quantum")
	}
	enc := writeEncrypted(t, cryptor, t.TempDir(), "f", []byte("data"))
	if !headerHas(t, enc, "mlkem768x25519") {
		t.Fatal("file not encrypted to the hybrid recipient")
	}
}

func TestNewFileCryptorRejectsBadKeys(t *testing.T) {
	identity, err := generateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileCryptor("", nil); err == nil {
		t.Fatal("accepted an empty key")
	}
	if _, err := NewFileCryptor(identity.String()+"\n"+identity.String(), nil); err == nil {
		t.Fatal("accepted two keys in tape-file-key")
	}
	if _, err := NewFileCryptor(identity.String(), []string{"AGE-SECRET-KEY-1BOGUS"}); err == nil {
		t.Fatal("accepted a malformed old key")
	}
}

func TestEncryptOnlyRejectsX25519(t *testing.T) {
	identity, err := generateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileCryptorEncryptOnly(identity.Recipient().String()); err == nil {
		t.Fatal("accepted an X25519 recipient")
	}
}
