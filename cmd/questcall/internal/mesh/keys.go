package mesh

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/yggdrasil-network/yggdrasil-go/src/address"
)

// DeviceIdentity holds the persistent Ed25519 keypair and derived Yggdrasil IPv6 address.
type DeviceIdentity struct {
	PrivateKeyHex string             `json:"private_key"`
	PublicKeyHex  string             `json:"public_key"`
	YggIPv6       string             `json:"ygg_ipv6"`
	PrivateKey    ed25519.PrivateKey `json:"-"`
	PublicKey     ed25519.PublicKey  `json:"-"`
}

type storedKeyFile struct {
	PrivateKey string `json:"private_key"`
}

// GenerateIdentity creates a fresh Ed25519 identity and derived Yggdrasil 0200::/7 address.
func GenerateIdentity() (DeviceIdentity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return DeviceIdentity{}, fmt.Errorf("generate ed25519 key: %w", err)
	}
	return identityFromPrivateKey(priv, pub), nil
}

// LoadOrCreateIdentity loads device_key.json from path or generates and persists a new keypair atomically.
func LoadOrCreateIdentity(path string) (DeviceIdentity, error) {
	if data, err := os.ReadFile(path); err == nil {
		var sf storedKeyFile
		if err := json.Unmarshal(data, &sf); err != nil {
			return DeviceIdentity{}, fmt.Errorf("parse device key %q: %w", path, err)
		}
		raw, err := hex.DecodeString(strings.TrimSpace(sf.PrivateKey))
		if err != nil || len(raw) != ed25519.PrivateKeySize {
			return DeviceIdentity{}, fmt.Errorf("invalid ed25519 private key in %q", path)
		}
		priv := ed25519.PrivateKey(raw)
		pub := priv.Public().(ed25519.PublicKey)
		return identityFromPrivateKey(priv, pub), nil
	} else if !os.IsNotExist(err) {
		return DeviceIdentity{}, fmt.Errorf("read device key %q: %w", path, err)
	}

	id, err := GenerateIdentity()
	if err != nil {
		return DeviceIdentity{}, err
	}
	if err := saveIdentityAtomic(path, id); err != nil {
		return DeviceIdentity{}, err
	}
	return id, nil
}

func identityFromPrivateKey(priv ed25519.PrivateKey, pub ed25519.PublicKey) DeviceIdentity {
	return DeviceIdentity{
		PrivateKeyHex: hex.EncodeToString(priv),
		PublicKeyHex:  hex.EncodeToString(pub),
		YggIPv6:       DeriveIPv6(pub),
		PrivateKey:    priv,
		PublicKey:     pub,
	}
}

func saveIdentityAtomic(path string, id DeviceIdentity) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(storedKeyFile{PrivateKey: id.PrivateKeyHex}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-key-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// DeriveIPv6 computes the Yggdrasil 0200::/7 IPv6 address for an Ed25519 public key.
func DeriveIPv6(pub ed25519.PublicKey) string {
	if len(pub) != ed25519.PublicKeySize {
		return ""
	}
	addr := address.AddrForKey(pub)
	if addr == nil {
		return ""
	}
	return net.IP(addr[:]).String()
}

// ParsePublicKeyHex parses a 64-character hex Ed25519 public key.
func ParsePublicKeyHex(pubHex string) (ed25519.PublicKey, error) {
	cleaned := strings.ToLower(strings.TrimSpace(pubHex))
	raw, err := hex.DecodeString(cleaned)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid public key %q", pubHex)
	}
	return ed25519.PublicKey(raw), nil
}

// FormatInviteLink creates a shareable questcall://pair/<pubkey>[@<peerURI>] token.
func FormatInviteLink(pubHex, peerURI string) string {
	pubHex = strings.ToLower(strings.TrimSpace(pubHex))
	peerURI = strings.TrimSpace(peerURI)
	if peerURI == "" {
		return "questcall://pair/" + pubHex
	}
	return fmt.Sprintf("questcall://pair/%s@%s", pubHex, peerURI)
}

// ParseInviteLink decodes a questcall://pair/<pubkey>[@<peerURI>] token.
func ParseInviteLink(link string) (pubHex, peerURI string, err error) {
	trimmed := strings.TrimSpace(link)
	if !strings.HasPrefix(trimmed, "questcall://pair/") {
		return "", "", fmt.Errorf("invite link must start with questcall://pair/")
	}
	body := strings.TrimPrefix(trimmed, "questcall://pair/")
	if idx := strings.IndexByte(body, '@'); idx >= 0 {
		pubHex = strings.ToLower(strings.TrimSpace(body[:idx]))
		peerURI = strings.TrimSpace(body[idx+1:])
	} else {
		pubHex = strings.ToLower(strings.TrimSpace(body))
	}
	if _, err := ParsePublicKeyHex(pubHex); err != nil {
		return "", "", err
	}
	if peerURI != "" {
		u, parseErr := url.Parse(peerURI)
		if parseErr != nil || u.Scheme == "" || u.Host == "" {
			return "", "", fmt.Errorf("invalid peer URI %q", peerURI)
		}
	}
	return pubHex, peerURI, nil
}
