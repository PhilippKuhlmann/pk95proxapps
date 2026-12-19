package engine

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

// DeployerKey is the ed25519 key pair the program signs in with to the containers it created. The file
// is that of 1.x and is read every time: nothing to keep in step when a new pair is made.
type DeployerKey struct {
	Path string
	mu   sync.Mutex
}

const keyComment = "pk95proxapps-deployer"

// Signer reads the private key; the first use creates it.
func (k *DeployerKey) Signer() (ssh.Signer, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	raw, err := os.ReadFile(k.Path)
	if os.IsNotExist(err) {
		if raw, err = k.create(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, fmt.Errorf("Deployer-Schlüssel lesen: %w", err) // never replace a key that exists
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s enthält keinen privaten Schlüssel.", k.Path)
	}
	return signer, nil
}

// Public is the public key as it stands in authorized_keys.
func (k *DeployerKey) Public() (string, error) {
	s, err := k.Signer()
	if err != nil {
		return "", err
	}
	return public(s), nil
}

func public(s ssh.Signer) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) + " " + keyComment
}

// Regenerate makes a new pair. Containers that exist keep the old one.
func (k *DeployerKey) Regenerate() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, err := k.create()
	return err
}

func (k *DeployerKey) create() ([]byte, error) {
	dir := filepath.Dir(k.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("Verzeichnis %s konnte nicht angelegt werden.", dir)
	}
	_ = os.Chmod(dir, 0o700)
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(private, keyComment)
	if err != nil {
		return nil, err
	}
	raw := pem.EncodeToMemory(block)
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return nil, err
	}
	// beside the old one first: a full disk must not cost the key
	tmp := k.Path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return nil, fmt.Errorf("%s konnte nicht geschrieben werden.", tmp)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, k.Path); err != nil {
		return nil, err
	}
	return raw, os.WriteFile(k.Path+".pub", []byte(public(signer)+"\n"), 0o644)
}
