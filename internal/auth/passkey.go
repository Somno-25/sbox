package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	COSEAlgES256 = -7
	COSEAlgRS256 = -257

	passkeyChallengeTTL = 3 * time.Minute
	maxActiveChallenges = 256
)

// StoredPasskey represents a verified WebAuthn credential persisted in SQLite settings.
type StoredPasskey struct {
	ID           string     `json:"id"` // base64url(rawCredentialID)
	Name         string     `json:"name"`
	PublicKeyDER string     `json:"public_key_der"` // base64url(PKIX DER public key)
	Alg          int        `json:"alg"`            // -7 (ES256) or -257 (RS256)
	SignCount    uint32     `json:"sign_count"`
	Transports   []string   `json:"transports,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
}

// PasskeyPublicView is the safe view returned to the UI.
type PasskeyPublicView struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Alg        int        `json:"alg"`
	Transports []string   `json:"transports,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// PasskeyChallenge holds a single-use WebAuthn registration or authentication challenge.
type PasskeyChallenge struct {
	Challenge string
	Purpose   string // "register" | "login"
	RPID      string
	Origin    string
	ExpiresAt time.Time
}

// PasskeyChallengeStore manages short-lived single-use WebAuthn challenges in memory.
type PasskeyChallengeStore struct {
	mu    sync.Mutex
	items map[string]PasskeyChallenge
}

func NewPasskeyChallengeStore() *PasskeyChallengeStore {
	return &PasskeyChallengeStore{
		items: make(map[string]PasskeyChallenge),
	}
}

func (s *PasskeyChallengeStore) Issue(purpose, rpID, origin string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	ch := base64.RawURLEncoding.EncodeToString(raw)

	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	for k, v := range s.items {
		if now.After(v.ExpiresAt) {
			delete(s.items, k)
		}
	}
	if len(s.items) >= maxActiveChallenges {
		// Evict oldest expired/arbitrary entries to prevent memory growth.
		for k := range s.items {
			delete(s.items, k)
			if len(s.items) < maxActiveChallenges {
				break
			}
		}
	}
	s.items[ch] = PasskeyChallenge{
		Challenge: ch,
		Purpose:   purpose,
		RPID:      rpID,
		Origin:    origin,
		ExpiresAt: now.Add(passkeyChallengeTTL),
	}
	return ch, nil
}

// Consume atomically retrieves and deletes a challenge so it can never be replayed.
func (s *PasskeyChallengeStore) Consume(challenge, expectedPurpose string) (PasskeyChallenge, bool) {
	challenge = strings.TrimSpace(challenge)
	if challenge == "" {
		return PasskeyChallenge{}, false
	}
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[challenge]
	if !ok {
		return PasskeyChallenge{}, false
	}
	delete(s.items, challenge)
	if now.After(item.ExpiresAt) || item.Purpose != expectedPurpose {
		return PasskeyChallenge{}, false
	}
	return item, true
}

// ValidateRPID checks whether host (without port) is a valid WebAuthn RP ID (domain or localhost, never a raw IP).
func ValidateRPID(host string) (string, error) {
	h := strings.TrimSpace(strings.ToLower(host))
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(h, "[]")
	if h == "" {
		return "", errors.New("empty host")
	}
	if net.ParseIP(h) != nil {
		return "", errors.New("WebAuthn Passkey 不支持纯 IP 地址，请通过域名 + HTTPS 访问，或使用「专属通行证密钥」")
	}
	return h, nil
}

type webAuthnClientData struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Origin    string `json:"origin"`
}

// VerifyWebAuthnRegistration verifies a browser navigator.credentials.create() payload
// (attestationObject + clientDataJSON) and returns a StoredPasskey ready to persist.
func VerifyWebAuthnRegistration(
	name string,
	clientDataB64 string,
	attestationObjB64 string,
	transports []string,
	expected PasskeyChallenge,
) (*StoredPasskey, error) {
	clientDataRaw, err := decodeB64URL(clientDataB64)
	if err != nil {
		return nil, fmt.Errorf("invalid clientDataJSON encoding: %w", err)
	}
	if err := verifyClientData(clientDataRaw, "webauthn.create", expected.Challenge, expected.Origin); err != nil {
		return nil, err
	}

	attRaw, err := decodeB64URL(attestationObjB64)
	if err != nil {
		return nil, fmt.Errorf("invalid attestationObject encoding: %w", err)
	}
	attVal, _, err := decodeCBOR(attRaw, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("parse attestationObject CBOR: %w", err)
	}
	attMap, ok := attVal.(map[any]any)
	if !ok {
		return nil, errors.New("attestationObject is not a CBOR map")
	}
	authData, ok := attMap["authData"].([]byte)
	if !ok || len(authData) < 55 {
		return nil, errors.New("attestationObject missing valid authData")
	}

	if err := verifyRPIDHash(authData[:32], expected.RPID); err != nil {
		return nil, err
	}
	flags := authData[32]
	if flags&0x01 == 0 {
		return nil, errors.New("authenticator did not confirm user presence")
	}
	if flags&0x40 == 0 {
		return nil, errors.New("attestation authData missing attested credential data flag")
	}

	signCount := binary.BigEndian.Uint32(authData[33:37])
	credIDLen := int(binary.BigEndian.Uint16(authData[53:55]))
	if credIDLen <= 0 || 55+credIDLen >= len(authData) {
		return nil, errors.New("invalid credential ID length in authData")
	}
	credID := authData[55 : 55+credIDLen]
	coseOffset := 55 + credIDLen

	coseVal, _, err := decodeCBOR(authData, coseOffset, 0)
	if err != nil {
		return nil, fmt.Errorf("parse COSE public key: %w", err)
	}
	coseMap, ok := coseVal.(map[any]any)
	if !ok {
		return nil, errors.New("COSE public key is not a CBOR map")
	}
	pubDER, alg, err := parseCOSEPublicKey(coseMap)
	if err != nil {
		return nil, err
	}

	label := strings.TrimSpace(name)
	if label == "" {
		label = "通行密钥"
	}
	if len(label) > 64 {
		label = label[:64]
	}

	return &StoredPasskey{
		ID:           base64.RawURLEncoding.EncodeToString(credID),
		Name:         label,
		PublicKeyDER: base64.RawURLEncoding.EncodeToString(pubDER),
		Alg:          alg,
		SignCount:    signCount,
		Transports:   transports,
		CreatedAt:    time.Now().UTC(),
	}, nil
}

// VerifyWebAuthnAssertion verifies a browser navigator.credentials.get() assertion
// against a previously registered StoredPasskey and returns the updated signCount.
func VerifyWebAuthnAssertion(
	cred StoredPasskey,
	clientDataB64 string,
	authDataB64 string,
	signatureB64 string,
	expected PasskeyChallenge,
) (uint32, error) {
	clientDataRaw, err := decodeB64URL(clientDataB64)
	if err != nil {
		return 0, fmt.Errorf("invalid clientDataJSON encoding: %w", err)
	}
	if err := verifyClientData(clientDataRaw, "webauthn.get", expected.Challenge, expected.Origin); err != nil {
		return 0, err
	}

	authData, err := decodeB64URL(authDataB64)
	if err != nil {
		return 0, fmt.Errorf("invalid authenticatorData encoding: %w", err)
	}
	if len(authData) < 37 {
		return 0, errors.New("authenticatorData too short")
	}
	if err := verifyRPIDHash(authData[:32], expected.RPID); err != nil {
		return 0, err
	}
	if authData[32]&0x01 == 0 {
		return 0, errors.New("authenticator did not confirm user presence")
	}
	newSignCount := binary.BigEndian.Uint32(authData[33:37])
	if cred.SignCount > 0 && newSignCount > 0 && newSignCount <= cred.SignCount {
		return 0, errors.New("passkey sign counter did not advance (possible cloned authenticator)")
	}

	sig, err := decodeB64URL(signatureB64)
	if err != nil || len(sig) == 0 {
		return 0, errors.New("invalid assertion signature")
	}

	pubDER, err := decodeB64URL(cred.PublicKeyDER)
	if err != nil {
		return 0, fmt.Errorf("decode stored public key: %w", err)
	}
	pubAny, err := x509.ParsePKIXPublicKey(pubDER)
	if err != nil {
		return 0, fmt.Errorf("parse stored public key: %w", err)
	}

	clientDataHash := sha256.Sum256(clientDataRaw)
	signedPayload := make([]byte, len(authData)+len(clientDataHash))
	copy(signedPayload, authData)
	copy(signedPayload[len(authData):], clientDataHash[:])
	digest := sha256.Sum256(signedPayload)

	switch cred.Alg {
	case COSEAlgES256:
		ecPub, ok := pubAny.(*ecdsa.PublicKey)
		if !ok {
			return 0, errors.New("stored key is not ECDSA")
		}
		if !ecdsa.VerifyASN1(ecPub, digest[:], sig) {
			return 0, errors.New("invalid ECDSA passkey signature")
		}
	case COSEAlgRS256:
		rsaPub, ok := pubAny.(*rsa.PublicKey)
		if !ok {
			return 0, errors.New("stored key is not RSA")
		}
		if err := rsa.VerifyPKCS1v15(rsaPub, crypto.SHA256, digest[:], sig); err != nil {
			return 0, errors.New("invalid RSA passkey signature")
		}
	default:
		return 0, fmt.Errorf("unsupported passkey algorithm: %d", cred.Alg)
	}

	return newSignCount, nil
}

func verifyClientData(raw []byte, expectedType, expectedChallenge, expectedOrigin string) error {
	var cd webAuthnClientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return fmt.Errorf("parse clientDataJSON: %w", err)
	}
	if cd.Type != expectedType {
		return fmt.Errorf("unexpected clientData type %q", cd.Type)
	}
	if subtle.ConstantTimeCompare([]byte(cd.Challenge), []byte(expectedChallenge)) != 1 {
		return errors.New("webauthn challenge mismatch")
	}
	if expectedOrigin != "" && !strings.EqualFold(strings.TrimRight(cd.Origin, "/"), strings.TrimRight(expectedOrigin, "/")) {
		return fmt.Errorf("webauthn origin mismatch: got %q, want %q", cd.Origin, expectedOrigin)
	}
	return nil
}

func verifyRPIDHash(got []byte, rpID string) error {
	want := sha256.Sum256([]byte(rpID))
	if subtle.ConstantTimeCompare(got, want[:]) != 1 {
		return errors.New("webauthn rpIdHash mismatch")
	}
	return nil
}

func decodeB64URL(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimRight(s, "=")
	return base64.RawURLEncoding.DecodeString(s)
}

func coseInt(m map[any]any, key int64) (int64, bool) {
	v, ok := m[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case uint64:
		return int64(n), true
	default:
		return 0, false
	}
}

func coseBytes(m map[any]any, key int64) ([]byte, bool) {
	v, ok := m[key]
	if !ok {
		return nil, false
	}
	b, ok := v.([]byte)
	return b, ok
}

func parseCOSEPublicKey(m map[any]any) ([]byte, int, error) {
	kty, ok := coseInt(m, 1)
	if !ok {
		return nil, 0, errors.New("COSE key missing kty")
	}
	alg, ok := coseInt(m, 3)
	if !ok {
		return nil, 0, errors.New("COSE key missing alg")
	}

	switch {
	case kty == 2 && alg == COSEAlgES256:
		crv, ok := coseInt(m, -1)
		if !ok || crv != 1 {
			return nil, 0, errors.New("unsupported EC curve (only P-256 supported)")
		}
		xb, okX := coseBytes(m, -2)
		yb, okY := coseBytes(m, -3)
		if !okX || !okY || len(xb) != 32 || len(yb) != 32 {
			return nil, 0, errors.New("invalid P-256 coordinate bytes")
		}
		x := new(big.Int).SetBytes(xb)
		y := new(big.Int).SetBytes(yb)
		curve := elliptic.P256()
		if !curve.IsOnCurve(x, y) {
			return nil, 0, errors.New("P-256 public key point is not on curve")
		}
		der, err := x509.MarshalPKIXPublicKey(&ecdsa.PublicKey{Curve: curve, X: x, Y: y})
		if err != nil {
			return nil, 0, err
		}
		return der, COSEAlgES256, nil

	case kty == 3 && alg == COSEAlgRS256:
		nb, okN := coseBytes(m, -1)
		eb, okE := coseBytes(m, -2)
		if !okN || !okE || len(nb) < 128 || len(eb) == 0 || len(eb) > 8 {
			return nil, 0, errors.New("invalid RSA COSE key parameters")
		}
		n := new(big.Int).SetBytes(nb)
		eBig := new(big.Int).SetBytes(eb)
		if !eBig.IsInt64() || eBig.Int64() < 3 {
			return nil, 0, errors.New("invalid RSA exponent")
		}
		der, err := x509.MarshalPKIXPublicKey(&rsa.PublicKey{N: n, E: int(eBig.Int64())})
		if err != nil {
			return nil, 0, err
		}
		return der, COSEAlgRS256, nil

	default:
		return nil, 0, fmt.Errorf("unsupported COSE key type/alg (kty=%d, alg=%d)", kty, alg)
	}
}

// --- Minimal Bounds-Checked CBOR Decoder (RFC 8949 subset for WebAuthn) ---

func decodeCBOR(data []byte, offset int, depth int) (any, int, error) {
	if depth > 16 {
		return nil, offset, errors.New("CBOR nesting too deep")
	}
	if offset >= len(data) {
		return nil, offset, errors.New("unexpected end of CBOR data")
	}
	ib := data[offset]
	major := ib >> 5
	ai := ib & 0x1f
	offset++

	val, nextOff, err := readCBORArg(data, offset, ai)
	if err != nil {
		return nil, offset, err
	}
	offset = nextOff

	switch major {
	case 0: // unsigned int
		return int64(val), offset, nil
	case 1: // negative int
		return -1 - int64(val), offset, nil
	case 2: // byte string
		n := int(val)
		if n < 0 || offset+n > len(data) {
			return nil, offset, errors.New("CBOR byte string out of bounds")
		}
		out := append([]byte(nil), data[offset:offset+n]...)
		return out, offset + n, nil
	case 3: // text string
		n := int(val)
		if n < 0 || offset+n > len(data) {
			return nil, offset, errors.New("CBOR text string out of bounds")
		}
		return string(data[offset : offset+n]), offset + n, nil
	case 4: // array
		n := int(val)
		if n < 0 || n > 1024 {
			return nil, offset, errors.New("CBOR array size invalid")
		}
		arr := make([]any, 0, n)
		for i := 0; i < n; i++ {
			item, next, err := decodeCBOR(data, offset, depth+1)
			if err != nil {
				return nil, offset, err
			}
			arr = append(arr, item)
			offset = next
		}
		return arr, offset, nil
	case 5: // map
		n := int(val)
		if n < 0 || n > 1024 {
			return nil, offset, errors.New("CBOR map size invalid")
		}
		m := make(map[any]any, n)
		for i := 0; i < n; i++ {
			k, nextK, err := decodeCBOR(data, offset, depth+1)
			if err != nil {
				return nil, offset, err
			}
			v, nextV, err := decodeCBOR(data, nextK, depth+1)
			if err != nil {
				return nil, nextK, err
			}
			switch kt := k.(type) {
			case string, int64, uint64, bool:
				m[kt] = v
			}
			offset = nextV
		}
		return m, offset, nil
	case 6: // semantic tag: unwrap value
		return decodeCBOR(data, offset, depth+1)
	case 7: // simple / float
		switch ai {
		case 20:
			return false, offset, nil
		case 21:
			return true, offset, nil
		case 22, 23:
			return nil, offset, nil
		default:
			return val, offset, nil
		}
	default:
		return nil, offset, fmt.Errorf("unsupported CBOR major type %d", major)
	}
}

func readCBORArg(data []byte, offset int, ai byte) (uint64, int, error) {
	switch {
	case ai < 24:
		return uint64(ai), offset, nil
	case ai == 24:
		if offset+1 > len(data) {
			return 0, offset, errors.New("truncated CBOR uint8")
		}
		return uint64(data[offset]), offset + 1, nil
	case ai == 25:
		if offset+2 > len(data) {
			return 0, offset, errors.New("truncated CBOR uint16")
		}
		return uint64(binary.BigEndian.Uint16(data[offset : offset+2])), offset + 2, nil
	case ai == 26:
		if offset+4 > len(data) {
			return 0, offset, errors.New("truncated CBOR uint32")
		}
		return uint64(binary.BigEndian.Uint32(data[offset : offset+4])), offset + 4, nil
	case ai == 27:
		if offset+8 > len(data) {
			return 0, offset, errors.New("truncated CBOR uint64")
		}
		return binary.BigEndian.Uint64(data[offset : offset+8]), offset + 8, nil
	default:
		return 0, offset, fmt.Errorf("unsupported CBOR additional info %d", ai)
	}
}
