// Package secretbox is the project's symmetric-encryption helper.
// Stores secrets (e.g. OAuth client secrets) in the DB as
// AES-256-GCM ciphertext with a random 12-byte nonce prepended,
// all base64-url-encoded for easy column storage.
//
// The master key is sourced in this priority order:
//  1. Env var COCO_IAM_MASTER_KEY — 32 raw bytes base64-std-
//     encoded.
//  2. The key file given to UseKeyFile. The server creates it with a
//     random key at the first start.
//  3. A key derived from the constant "coco-iam-dev-master", only for
//     tests. Everybody can read it in the source code. Values that
//     older versions encrypted with it can still be decrypted.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// DevMasterKeySeed is the string fed through SHA-256 to produce
// the dev-fallback key. Exported so test code can assert it.
const DevMasterKeySeed = "coco-iam-dev-master"

// EnvVarMasterKey names the env var the operator sets in prod.
const EnvVarMasterKey = "COCO_IAM_MASTER_KEY"

var (
	ErrMissingKey        = errors.New("secretbox: master key not configured and dev fallback disabled")
	ErrDecrypt           = errors.New("secretbox: decrypt failed")
	ErrCiphertextMalformed = errors.New("secretbox: ciphertext malformed")
)

// DisableDevFallback lets tests or prod startup code turn the
// fallback off — after calling this, a missing env var means
// ErrMissingKey on every operation instead of a silent derive.
var DisableDevFallback bool

var (
	once sync.Once
	key  []byte
	keyErr error
)

func loadKey() ([]byte, error) {
	once.Do(func() {
		if raw := os.Getenv(EnvVarMasterKey); raw != "" {
			decoded, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				keyErr = fmt.Errorf("secretbox: COCO_IAM_MASTER_KEY must be base64: %w", err)
				return
			}
			if len(decoded) != 32 {
				keyErr = fmt.Errorf("secretbox: COCO_IAM_MASTER_KEY must decode to 32 bytes, got %d", len(decoded))
				return
			}
			key = decoded
			return
		}
		if keyFile != "" {
			key, keyErr = readOrCreateKeyFile(keyFile)
			return
		}
		if DisableDevFallback {
			keyErr = ErrMissingKey
			return
		}
		key = devKey()
	})
	return key, keyErr
}

func devKey() []byte {
	sum := sha256.Sum256([]byte(DevMasterKeySeed))
	return sum[:]
}

var keyFile string

// UseKeyFile sets the file for the master key and checks that a key can be
// loaded. Call it at the start, before the first Encrypt or Decrypt. The env
// var wins over the file.
func UseKeyFile(path string) error {
	keyFile = path
	_, err := loadKey()
	return err
}

func readOrCreateKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		fresh := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, fresh); err != nil {
			return nil, fmt.Errorf("secretbox: create key: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("secretbox: create key folder: %w", err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, fmt.Errorf("secretbox: create key file: %w", err)
		}
		_, werr := f.WriteString(base64.StdEncoding.EncodeToString(fresh))
		if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
			return nil, fmt.Errorf("secretbox: write key file: %w", err)
		}
		return fresh, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secretbox: read key file: %w", err)
	}
	// Never replace a damaged file: the stored secrets need the old key.
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(k) != 32 {
		return nil, fmt.Errorf("secretbox: %s does not contain a valid key", path)
	}
	return k, nil
}

// resetForTest clears the lazily-loaded key so tests can switch
// env-var states between cases. Package-internal only.
func resetForTest() {
	once = sync.Once{}
	key = nil
	keyErr = nil
	keyFile = ""
}

// Encrypt returns the base64-url-encoded ciphertext of plaintext
// under the master key. Nonce is freshly random per call.
func Encrypt(plaintext string) (string, error) {
	k, err := loadKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return "", fmt.Errorf("secretbox: cipher init: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("secretbox: gcm init: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("secretbox: nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Decrypt is the inverse of Encrypt. Returns ErrDecrypt when the
// ciphertext is authentic but the wrong key is used (or the
// value has been tampered with), and ErrCiphertextMalformed for
// structural problems.
//
// A value that an older version encrypted with the known key of the
// source code is decrypted too.
func Decrypt(ciphertextB64 string) (string, error) {
	k, err := loadKey()
	if err != nil {
		return "", err
	}
	plain, err := decryptWith(k, ciphertextB64)
	if errors.Is(err, ErrDecrypt) {
		if old, oldErr := decryptWith(devKey(), ciphertextB64); oldErr == nil {
			return old, nil
		}
	}
	return plain, err
}

func decryptWith(k []byte, ciphertextB64 string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(ciphertextB64)
	if err != nil {
		return "", fmt.Errorf("%w: base64: %v", ErrCiphertextMalformed, err)
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return "", fmt.Errorf("secretbox: cipher init: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("secretbox: gcm init: %w", err)
	}
	if len(raw) < gcm.NonceSize() {
		return "", fmt.Errorf("%w: too short", ErrCiphertextMalformed)
	}
	nonce, payload := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, payload, nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDecrypt, err)
	}
	return string(plain), nil
}

// encryptedMark is the start of a value from EncryptMarked. It separates it
// from a clear text value of an older version.
const encryptedMark = "encrypted:v1:"

// EncryptMarked is Encrypt for columns that held clear text before. An empty
// value stays empty.
func EncryptMarked(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	sealed, err := Encrypt(plaintext)
	if err != nil {
		return "", err
	}
	return encryptedMark + sealed, nil
}

// DecryptMarked is the inverse of EncryptMarked. A clear text value of an
// older version is returned as it is.
func DecryptMarked(stored string) (string, error) {
	sealed, ok := strings.CutPrefix(stored, encryptedMark)
	if !ok {
		return stored, nil
	}
	return Decrypt(sealed)
}

// MaskSecret returns a UI-safe placeholder for a secret value.
// We never round-trip the actual secret through admin list
// responses; the admin UI shows this mask + an "update secret"
// flow for rotation.
func MaskSecret() string { return "••••••••" }
