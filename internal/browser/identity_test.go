package browser

import (
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"testing"
)

func TestIdentityConstants(t *testing.T) {
	if HostName != "com.fazai.browser" {
		t.Fatalf("HostName = %q", HostName)
	}
	const wantID = "ffjknmdagadmjdipnkiijkgplmoianch"
	if ExtensionID != wantID {
		t.Fatalf("ExtensionID = %q, want %q", ExtensionID, wantID)
	}
}

func TestExtensionIDIsDerivedFromManifestKey(t *testing.T) {
	der, err := base64.StdEncoding.DecodeString(ManifestKey)
	if err != nil {
		t.Fatalf("manifest key is not base64: %v", err)
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatalf("manifest key is not SPKI: %v", err)
	}
	if _, ok := pub.(*rsa.PublicKey); !ok {
		t.Fatalf("manifest key is %T, want an RSA public key", pub)
	}

	// Chromium extension IDs are the first 128 bits of the key's SHA-256 digest, with each
	// hexadecimal nibble represented as a-p instead of 0-f.
	sum := sha256.Sum256(der)
	id := make([]byte, 0, 32)
	for _, b := range sum[:16] {
		id = append(id, 'a'+b>>4, 'a'+(b&0x0f))
	}
	if string(id) != ExtensionID {
		t.Fatalf("derived ID %q does not match ExtensionID %q", id, ExtensionID)
	}
}
