package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net"
	"testing"
	"time"
)

func cborHead(major byte, n uint64) []byte {
	prefix := major << 5
	switch {
	case n < 24:
		return []byte{prefix | byte(n)}
	case n <= 0xff:
		return []byte{prefix | 24, byte(n)}
	case n <= 0xffff:
		var b [3]byte
		b[0] = prefix | 25
		binary.BigEndian.PutUint16(b[1:], uint16(n))
		return b[:]
	default:
		var b [5]byte
		b[0] = prefix | 26
		binary.BigEndian.PutUint32(b[1:], uint32(n))
		return b[:]
	}
}

func cborInt(v int64) []byte {
	if v >= 0 {
		return cborHead(0, uint64(v))
	}
	return cborHead(1, uint64(-1-v))
}

func cborBytes(b []byte) []byte {
	return append(cborHead(2, uint64(len(b))), b...)
}

func cborText(s string) []byte {
	return append(cborHead(3, uint64(len(s))), []byte(s)...)
}

func TestPasskeyES256RegistrationAndLogin(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	priv.X.FillBytes(xBytes)
	priv.Y.FillBytes(yBytes)

	rpID := "panel.example.com"
	origin := "https://panel.example.com:18080"
	store := NewPasskeyChallengeStore()

	// 1. Issue registration challenge
	regCh, err := store.Issue("register", rpID, origin)
	if err != nil {
		t.Fatalf("issue reg challenge: %v", err)
	}
	regExpected, ok := store.Consume(regCh, "register")
	if !ok {
		t.Fatalf("expected valid reg challenge")
	}
	// Replay must fail
	if _, replayOK := store.Consume(regCh, "register"); replayOK {
		t.Fatalf("expected replayed reg challenge to fail")
	}

	// Build COSE_Key map (5 pairs: 1:2, 3:-7, -1:1, -2:x, -3:y)
	var cose bytes.Buffer
	cose.Write(cborHead(5, 5))
	cose.Write(cborInt(1))
	cose.Write(cborInt(2))
	cose.Write(cborInt(3))
	cose.Write(cborInt(COSEAlgES256))
	cose.Write(cborInt(-1))
	cose.Write(cborInt(1))
	cose.Write(cborInt(-2))
	cose.Write(cborBytes(xBytes))
	cose.Write(cborInt(-3))
	cose.Write(cborBytes(yBytes))

	// Build authData
	rpHash := sha256.Sum256([]byte(rpID))
	credID := []byte("test-credential-id-1234")
	var authData bytes.Buffer
	authData.Write(rpHash[:])
	authData.WriteByte(0x41) // UP (0x01) | AT (0x40)
	_ = binary.Write(&authData, binary.BigEndian, uint32(1))
	authData.Write(make([]byte, 16)) // AAGUID
	_ = binary.Write(&authData, binary.BigEndian, uint16(len(credID)))
	authData.Write(credID)
	authData.Write(cose.Bytes())

	// Build attestationObject CBOR map {"fmt":"none","attStmt":{},"authData":...}
	var attObj bytes.Buffer
	attObj.Write(cborHead(5, 3))
	attObj.Write(cborText("fmt"))
	attObj.Write(cborText("none"))
	attObj.Write(cborText("attStmt"))
	attObj.Write(cborHead(5, 0))
	attObj.Write(cborText("authData"))
	attObj.Write(cborBytes(authData.Bytes()))

	regClientData, _ := json.Marshal(map[string]string{
		"type":      "webauthn.create",
		"challenge": regCh,
		"origin":    origin,
	})

	stored, err := VerifyWebAuthnRegistration(
		"My MacBook Touch ID",
		base64.RawURLEncoding.EncodeToString(regClientData),
		base64.RawURLEncoding.EncodeToString(attObj.Bytes()),
		[]string{"internal"},
		regExpected,
	)
	if err != nil {
		t.Fatalf("VerifyWebAuthnRegistration failed: %v", err)
	}
	if stored.ID != base64.RawURLEncoding.EncodeToString(credID) || stored.Alg != COSEAlgES256 {
		t.Fatalf("unexpected stored passkey: %+v", stored)
	}

	// 2. Issue login challenge & verify real ECDSA assertion
	loginCh, err := store.Issue("login", rpID, origin)
	if err != nil {
		t.Fatalf("issue login challenge: %v", err)
	}
	loginExpected, ok := store.Consume(loginCh, "login")
	if !ok {
		t.Fatalf("expected valid login challenge")
	}

	loginClientData, _ := json.Marshal(map[string]string{
		"type":      "webauthn.get",
		"challenge": loginCh,
		"origin":    origin,
	})
	var loginAuthData bytes.Buffer
	loginAuthData.Write(rpHash[:])
	loginAuthData.WriteByte(0x05) // UP | UV
	_ = binary.Write(&loginAuthData, binary.BigEndian, uint32(2))

	cdHash := sha256.Sum256(loginClientData)
	signed := append(append([]byte(nil), loginAuthData.Bytes()...), cdHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign assertion: %v", err)
	}

	newCount, err := VerifyWebAuthnAssertion(
		*stored,
		base64.RawURLEncoding.EncodeToString(loginClientData),
		base64.RawURLEncoding.EncodeToString(loginAuthData.Bytes()),
		base64.RawURLEncoding.EncodeToString(sig),
		loginExpected,
	)
	if err != nil {
		t.Fatalf("VerifyWebAuthnAssertion failed: %v", err)
	}
	if newCount != 2 {
		t.Fatalf("expected signCount=2, got %d", newCount)
	}

	// Tampered signature must fail
	badSig := append([]byte(nil), sig...)
	badSig[len(badSig)-1] ^= 0xff
	if _, err := VerifyWebAuthnAssertion(
		*stored,
		base64.RawURLEncoding.EncodeToString(loginClientData),
		base64.RawURLEncoding.EncodeToString(loginAuthData.Bytes()),
		base64.RawURLEncoding.EncodeToString(badSig),
		loginExpected,
	); err == nil {
		t.Fatalf("expected tampered signature to fail")
	}
}

func TestValidateRPIDRejectsIPs(t *testing.T) {
	if _, err := ValidateRPID("188.239.22.220:18080"); err == nil {
		t.Fatalf("expected IPv4 RP ID to be rejected")
	}
	if _, err := ValidateRPID("[::1]:18080"); err == nil {
		t.Fatalf("expected IPv6 RP ID to be rejected")
	}
	rp, err := ValidateRPID("panel.example.com:18080")
	if err != nil || rp != "panel.example.com" {
		t.Fatalf("expected valid domain RP ID, got %q err=%v", rp, err)
	}
}

func TestSafeOutboundDialBlocksMetadataIPs(t *testing.T) {
	for _, blocked := range []string{"169.254.169.254", "100.100.100.200", "0.0.0.0", "fe80::1"} {
		if !IsBlockedMetadataIP(net.ParseIP(blocked)) {
			t.Fatalf("expected %s to be blocked", blocked)
		}
	}
	if IsBlockedMetadataIP(net.ParseIP("127.0.0.1")) {
		t.Fatalf("expected 127.0.0.1 to remain allowed for local services")
	}
	dial := SafeOutboundDialContext(2 * time.Second)
	if _, err := dial(context.Background(), "tcp", "169.254.169.254:80"); err == nil {
		t.Fatalf("expected dial to 169.254.169.254:80 to be blocked")
	}
}
