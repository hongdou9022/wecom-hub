package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// CookieName is the H5 session cookie name.
const CookieName = "wecom_hub_session"

// PBKDF2Rounds matches the Python implementation (hashlib.pbkdf2_hmac sha256, 120000).
const PBKDF2Rounds = 120000

// GenPIN generates a cryptographically random numeric PIN.
func GenPIN(digits int) string {
	if digits <= 0 {
		digits = 6
	}
	var b strings.Builder
	for i := 0; i < digits; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(10))
		if err != nil {
			b.WriteByte('0')
			continue
		}
		b.WriteByte(byte('0' + n.Int64()))
	}
	return b.String()
}

// NewSalt returns a 16-byte random salt as hex (32 chars), same as token_hex(16).
func NewSalt() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// HashPIN derives the PBKDF2-HMAC-SHA256 hash (hex) for pin and saltHex.
func HashPIN(pin, saltHex string) (hash, salt string) {
	salt = saltHex
	if salt == "" {
		salt, _ = NewSalt()
	}
	saltBytes, err := hex.DecodeString(salt)
	if err != nil {
		saltBytes = []byte(salt)
	}
	derived := pbkdf2SHA256([]byte(pin), saltBytes, PBKDF2Rounds, 32)
	return hex.EncodeToString(derived), salt
}

// VerifyPIN compares a PIN against a stored hash/salt in constant time.
func VerifyPIN(pin, hashHex, saltHex string) bool {
	if hashHex == "" || saltHex == "" {
		return false
	}
	got, _ := HashPIN(pin, saltHex)
	return subtle.ConstantTimeCompare([]byte(got), []byte(hashHex)) == 1
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	numBlocks := (keyLen + hashLen - 1) / hashLen
	dk := make([]byte, 0, numBlocks*hashLen)
	u := make([]byte, hashLen)
	var block [4]byte
	for blockIdx := 1; blockIdx <= numBlocks; blockIdx++ {
		prf.Reset()
		prf.Write(salt)
		block[0] = byte(blockIdx >> 24)
		block[1] = byte(blockIdx >> 16)
		block[2] = byte(blockIdx >> 8)
		block[3] = byte(blockIdx)
		prf.Write(block[:])
		t := prf.Sum(nil)
		copy(u, t)
		for i := 1; i < iter; i++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// SessionSecret derives the HMAC key for session tokens.
func SessionSecret(cfgSecret, apiKey string) string {
	if strings.TrimSpace(cfgSecret) != "" {
		return cfgSecret
	}
	sum := sha256.Sum256([]byte(apiKey + "|wecom-hub-h5"))
	return hex.EncodeToString(sum[:])
}

// Session is the verified token payload.
type Session struct {
	UID  string
	Name string
	Exp  int64
}

type sessionPayload struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
	Exp  int64  `json:"exp"`
}

// MakeToken builds a signed session token: base64url(payload) + "." + hex(HMAC-SHA256).
func MakeToken(secret, uid, name string, ttl time.Duration) (string, error) {
	payload := sessionPayload{UID: uid, Name: name, Exp: time.Now().Add(ttl).Unix()}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(encoded))
	return encoded + "." + hex.EncodeToString(mac.Sum(nil)), nil
}

// ParseToken verifies signature and expiry.
func ParseToken(secret, token string) (*Session, error) {
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return nil, errors.New("malformed token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("malformed token payload")
	}
	provided, err := hex.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("malformed token signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0]))
	expected := mac.Sum(nil)
	if !hmac.Equal(provided, expected) {
		return nil, errors.New("bad signature")
	}
	var p sessionPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.UID == "" || p.Exp < time.Now().Unix() {
		return nil, errors.New("expired or invalid token")
	}
	return &Session{UID: p.UID, Name: p.Name, Exp: p.Exp}, nil
}

// ParseIntLoose mirrors Python int(value) for JSON numbers/strings, used for minutes parsing.
func ParseIntLoose(v any, def int) int {
	switch x := v.(type) {
	case nil:
		return def
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
		if f, err := x.Float64(); err == nil {
			return int(f)
		}
	case string:
		s := strings.TrimSpace(x)
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f)
		}
	}
	return def
}
