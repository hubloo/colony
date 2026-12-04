package generated

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"

	"github.com/hubloo/colony/internal/colonyfile"
)

// passwordAlphabet leaves out the characters a reader mistakes for others (0 O 1 l I).
const passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// Make makes a value of a format, within the bounds colony validate checks: hex, base64 and
// base64url of bytes, a password of length, a uuid (version 4), or a private key in PEM (PKCS #8).
func Make(g colonyfile.Generated) (string, error) {
	switch g.Format {
	case "hex", "base64", "base64url":
		if g.Bytes < colonyfile.MinGenerated || g.Bytes > colonyfile.MaxGeneratedBytes {
			return "", fmt.Errorf("%w: %s of %d bytes, from %d to %d", ErrOutOfBounds, g.Format, g.Bytes, colonyfile.MinGenerated, colonyfile.MaxGeneratedBytes)
		}
		b := random(g.Bytes)
		switch g.Format {
		case "hex":
			return hex.EncodeToString(b), nil
		case "base64":
			return base64.StdEncoding.EncodeToString(b), nil
		default:
			return base64.RawURLEncoding.EncodeToString(b), nil
		}
	case "password":
		if g.Length < colonyfile.MinGenerated || g.Length > colonyfile.MaxGeneratedLength {
			return "", fmt.Errorf("%w: a password of %d characters, from %d to %d", ErrOutOfBounds, g.Length, colonyfile.MinGenerated, colonyfile.MaxGeneratedLength)
		}
		return password(g.Length)
	case "uuid":
		b := random(16)
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
	case "ec-p256-pem":
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", fmt.Errorf("make an ec key: %w", err)
		}
		return pemOf(key)
	case "rsa-2048-pem":
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return "", fmt.Errorf("make an rsa key: %w", err)
		}
		return pemOf(key)
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownFormat, g.Format)
}

// random gives n random bytes; crypto/rand never fails to.
func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func password(length int) (string, error) {
	out := make([]byte, length)
	limit := big.NewInt(int64(len(passwordAlphabet)))
	for i := range out {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", fmt.Errorf("make a password: %w", err)
		}
		out[i] = passwordAlphabet[n.Int64()]
	}
	return string(out), nil
}

func pemOf(key any) (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", fmt.Errorf("encode a key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}
