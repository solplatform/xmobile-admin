package ha1

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// DigestHA1 returns the Digest hash for Flexisip SOCI (algorithm MD5 or SHA-256).
func DigestHA1(login, domain, password, algorithm string) (string, error) {
	material := login + ":" + domain + ":" + password
	switch strings.ToUpper(strings.TrimSpace(algorithm)) {
	case "", "MD5":
		sum := md5.Sum([]byte(material))
		return hex.EncodeToString(sum[:]), nil
	case "SHA-256":
		sum := sha256.Sum256([]byte(material))
		return hex.EncodeToString(sum[:]), nil
	case "CLRTXT":
		return password, nil
	default:
		return "", fmt.Errorf("unsupported algorithm %q", algorithm)
	}
}

// Verify checks clear password against stored password column for algorithm.
func Verify(login, domain, clearPassword, stored, algorithm string) bool {
	got, err := DigestHA1(login, domain, clearPassword, algorithm)
	if err != nil {
		return false
	}
	return strings.EqualFold(got, stored)
}
