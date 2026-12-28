package app

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"time"
)

const (
	// jwtBackdate keeps a JWT valid at GitHub while the local clock runs ahead of GitHub's.
	jwtBackdate = time.Minute
	// jwtLifetime stays below the ten minutes GitHub allows, for a local clock that runs ahead.
	jwtLifetime = 9 * time.Minute
)

// parseKey returns the RSA key of the first PEM block of key. Its errors leave out the ones of the
// parsers, which describe what they read.
func parseKey(key []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(key)
	if block == nil {
		return nil, refused("Key", "is not a PEM block")
	}

	if private, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return private, nil
	}

	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, refused("Key", "is not a private key in PKCS#1 or PKCS#8 form")
	}

	private, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, refused("Key", "is not an RSA key")
	}

	return private, nil
}

// signJWT returns the JWT, signed with RS256, that authenticates the App id at now.
func signJWT(key *rsa.PrivateKey, id string, now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{
		"iss": id,
		"iat": now.Add(-jwtBackdate).Unix(),
		"exp": now.Add(jwtLifetime).Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("github: signing the JWT of the App: %w", err)
	}

	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))

	signature, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("github: signing the JWT of the App: %w", err)
	}

	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}
