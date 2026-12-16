package device

import (
	"bytes"
	"crypto/ecdh"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"math/big"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// simulateDeviceSPAKE2 mirrors the ESP32-C3 responder math to verify protocol symmetry,
// wrong-PIN rejection, and deterministic vector generation.
func simulateDeviceSPAKE2(t *testing.T, code, serverID, deviceID, pairID string, yScalar *big.Int) (yHex string, verify func(xHex, confirmHHex string) (confirmDHex string, ltk []byte, ok bool)) {
	t.Helper()
	if err := initSPAKE2Points(); err != nil {
		t.Fatal(err)
	}
	curve := elliptic.P256()
	w, err := deriveSPAKE2Scalar(code, serverID, deviceID, pairID)
	if err != nil {
		t.Fatal(err)
	}
	yGx, yGy := curve.ScalarBaseMult(yScalar.Bytes())
	wNx, wNy := curve.ScalarMult(spake2Nx, spake2Ny, w.Bytes())
	Yx, Yy := curve.Add(yGx, yGy, wNx, wNy)
	yBytes := elliptic.MarshalCompressed(curve, Yx, Yy)
	yHex = hex.EncodeToString(yBytes)

	verify = func(xHex, confirmHHex string) (string, []byte, bool) {
		xBytes, err := hex.DecodeString(xHex)
		if err != nil {
			return "", nil, false
		}
		confirmHGot, err := hex.DecodeString(confirmHHex)
		if err != nil {
			return "", nil, false
		}
		Xx, Xy := elliptic.UnmarshalCompressed(curve, xBytes)
		if Xx == nil {
			return "", nil, false
		}
		negW := new(big.Int).Sub(curve.Params().N, w)
		nwMx, nwMy := curve.ScalarMult(spake2Mx, spake2My, negW.Bytes())
		baseX, baseY := curve.Add(Xx, Xy, nwMx, nwMy)
		Zx, Zy := curve.ScalarMult(baseX, baseY, yScalar.Bytes())
		zBytes := elliptic.MarshalCompressed(curve, Zx, Zy)

		ltk, expectedConfirmH, confirmD, err := deriveSPAKE2Keys(serverID, deviceID, pairID, xBytes, yBytes, zBytes, w)
		if err != nil {
			return "", nil, false
		}
		if subtle.ConstantTimeCompare(confirmHGot, expectedConfirmH) != 1 {
			return "", nil, false
		}
		return hex.EncodeToString(confirmD), ltk, true
	}
	return yHex, verify
}

func TestSPAKE2LeadingZeroAndWrongPinRejection(t *testing.T) {
	serverID := strings.Repeat("a1", 32)
	deviceID := strings.Repeat("b2", 16)
	pairID := strings.Repeat("c3", 16)

	yScalar, err := randomP256Scalar(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	yHex, deviceVerify := simulateDeviceSPAKE2(t, "004219", serverID, deviceID, pairID, yScalar)

	// Wrong PIN must be rejected by device without leaking confirm_D.
	wrongHost, err := ComputeSPAKE2Host("904219", serverID, deviceID, pairID, yHex)
	if err != nil {
		t.Fatal(err)
	}
	if confirmD, _, ok := deviceVerify(wrongHost.XHex, wrongHost.ConfirmH); ok || confirmD != "" {
		t.Fatal("device accepted mismatched 6-digit PIN")
	}

	// Correct PIN with leading zeros must derive identical 256-bit LTK and mutual confirmation.
	rightHost, err := ComputeSPAKE2Host("004219", serverID, deviceID, pairID, yHex)
	if err != nil {
		t.Fatal(err)
	}
	confirmDHex, deviceLTK, ok := deviceVerify(rightHost.XHex, rightHost.ConfirmH)
	if !ok {
		t.Fatal("device rejected matching 6-digit PIN")
	}
	if !rightHost.VerifyDeviceConfirm(confirmDHex) {
		t.Fatal("host failed to verify device confirmation MAC")
	}
	if !bytes.Equal(rightHost.LTK, deviceLTK) || len(deviceLTK) != 32 {
		t.Fatalf("derived LTK mismatch: host=%x device=%x", rightHost.LTK, deviceLTK)
	}
}

func TestAuthSessionAndBLEEncryptedFraming(t *testing.T) {
	serverNonce := strings.Repeat("12", 16)
	serverID := strings.Repeat("34", 32)
	deviceID := strings.Repeat("56", 16)
	ltk := bytes.Repeat([]byte{0x7a}, 32)

	hostAuth, err := NewAuthSession(serverNonce, serverID, deviceID, ltk)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate ESP32-C3 AUTHINIT responder.
	devPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	devUncomp := devPriv.PublicKey().Bytes()
	devX := new(big.Int).SetBytes(devUncomp[1:33])
	devY := new(big.Int).SetBytes(devUncomp[33:65])
	ephDComp := elliptic.MarshalCompressed(elliptic.P256(), devX, devY)

	hx, hy := elliptic.UnmarshalCompressed(elliptic.P256(), hostAuth.ephHComp)
	hostPub, err := ecdh.P256().NewPublicKey(elliptic.Marshal(elliptic.P256(), hx, hy))
	if err != nil {
		t.Fatal(err)
	}
	sharedX, err := devPriv.ECDH(hostPub)
	if err != nil {
		t.Fatal(err)
	}

	h := sha256.New()
	h.Write([]byte("agentmate-v2-auth-tt\x00"))
	h.Write([]byte(serverNonce))
	h.Write([]byte{0})
	h.Write([]byte(serverID))
	h.Write([]byte{0})
	h.Write([]byte(deviceID))
	h.Write(hostAuth.ephHComp)
	h.Write(ephDComp)
	ath := h.Sum(nil)

	ikm := append(append([]byte(nil), ltk...), sharedX...)
	okm, err := hkdf.Key(sha256.New, ikm, ath, "agentmate-v2-session", 96)
	if err != nil {
		t.Fatal(err)
	}
	macD := hmac.New(sha256.New, okm[0:32])
	macD.Write([]byte("device-auth:"))
	macD.Write(ath)
	macH := hmac.New(sha256.New, okm[32:64])
	macH.Write([]byte("host-auth:"))
	macH.Write(ath)

	keys, err := hostAuth.Complete(hex.EncodeToString(ephDComp), hex.EncodeToString(macD.Sum(nil)))
	if err != nil {
		t.Fatalf("host auth complete: %v", err)
	}
	if keys.HostMAC != hex.EncodeToString(macH.Sum(nil)) {
		t.Fatal("host MAC mismatch")
	}

	// Test fragmented AES-128-GCM framing across minimum 20-byte BLE ATT MTU!
	hostCipher := newBLECipherState(true)
	devCipher := newBLECipherState(false)
	if err := hostCipher.enable(keys.H2DKey, keys.D2HKey); err != nil {
		t.Fatal(err)
	}
	if err := devCipher.enable(okm[80:96], okm[64:80]); err != nil {
		t.Fatal(err)
	}

	longAT := []byte("AT+SESSION=" + strings.Repeat("e", 32) + ",s1,7,claude,working,-,0,42,12000,200000,600,1790769600,agentmate_service,LOCAL,S1\r\n")
	chunks, err := hostCipher.packChunks(longAT, 20)
	if err != nil || len(chunks) < 5 {
		t.Fatalf("expected multiple 20B chunks, got %d err=%v", len(chunks), err)
	}

	var rx bleReassembler
	var gotFrame []byte
	var gotEnc bool
	for i, ch := range chunks {
		enc, frame, done, err := rx.feed(ch)
		if err != nil {
			t.Fatalf("chunk %d feed error: %v", i, err)
		}
		if i < len(chunks)-1 && done {
			t.Fatal("premature frame completion")
		}
		if done {
			gotEnc, gotFrame = enc, frame
		}
	}
	decrypted, err := devCipher.openFrame(gotEnc, gotFrame)
	if err != nil || !bytes.Equal(decrypted, longAT) {
		t.Fatalf("decrypted mismatch: %q err=%v", decrypted, err)
	}

	// Replay of the same encrypted frame must fail!
	if _, err := devCipher.openFrame(gotEnc, gotFrame); err == nil {
		t.Fatal("accepted replayed encrypted BLE frame")
	}
	// Plaintext injection after encryption activation must fail!
	if _, err := devCipher.openFrame(false, []byte("AT+DELETE=x,s1\r\n")); err == nil {
		t.Fatal("accepted plaintext BLE frame after encryption was enabled")
	}
}

func TestPairedStoreCrashRecoveryAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	store, err := NewPairedStore(path)
	if err != nil {
		t.Fatal(err)
	}
	devID := strings.Repeat("d4", 16)
	pendingLTK := strings.Repeat("1f", 32)
	activeLTK := strings.Repeat("2e", 32)

	if err := store.StagePendingLTK(devID, "UUID-1", "AGM-C3-d4d4", "AGM-C3", pendingLTK); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewPairedStore(path)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := reloaded.Get(devID)
	if !ok || rec.PendingLTKHex != pendingLTK || rec.LTKHex != "" {
		t.Fatalf("unexpected staged record: %+v", rec)
	}

	now := time.Now()
	if err := reloaded.CommitPairing(devID, "UUID-1", "AGM-C3-d4d4", "AGM-C3", activeLTK, now); err != nil {
		t.Fatal(err)
	}
	finalStore, err := NewPairedStore(path)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok = finalStore.Get(devID)
	if !ok || rec.LTKHex != activeLTK || rec.PendingLTKHex != "" || !rec.AutoConnect {
		t.Fatalf("unexpected committed record: %+v", rec)
	}
	if byBLE, ok := finalStore.FindByBLEIdentifier("uuid-1"); !ok || byBLE.DeviceID != devID {
		t.Fatalf("case-insensitive BLE lookup failed: %+v", byBLE)
	}
}

type fixedReader struct{ fill byte }

func (f fixedReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = f.fill
	}
	return len(p), nil
}

func TestDeterministicCrossLanguageVectors(t *testing.T) {
	serverID := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	deviceID := "fedcba9876543210fedcba9876543210"
	pairID := "11223344556677889900aabbccddeeff"
	serverNonce := "aabbccddeeff00112233445566778899"
	pin := "048219"

	// Match C's generate_random_scalar with 48 bytes of 0x42:
	rawY := bytes.Repeat([]byte{0x42}, 48)
	n := elliptic.P256().Params().N
	nm1 := new(big.Int).Sub(n, big.NewInt(1))
	yScalar := new(big.Int).SetBytes(rawY)
	yScalar.Mod(yScalar, nm1)
	yScalar.Add(yScalar, big.NewInt(1))

	yHex, devVerify := simulateDeviceSPAKE2(t, pin, serverID, deviceID, pairID, yScalar)
	hostOut, err := computeSPAKE2HostWithReader(fixedReader{0x37}, pin, serverID, deviceID, pairID, yHex)
	if err != nil {
		t.Fatal(err)
	}
	confirmD, ltk, ok := devVerify(hostOut.XHex, hostOut.ConfirmH)
	if !ok || !hostOut.VerifyDeviceConfirm(confirmD) {
		t.Fatal("deterministic SPAKE2 vector failed")
	}

	hostAuth, err := newAuthSessionWithReader(fixedReader{0x55}, serverNonce, serverID, deviceID, ltk)
	if err != nil {
		t.Fatal(err)
	}

	hostCipher := newBLECipherState(true)
	if err := hostCipher.enable(bytes.Repeat([]byte{0x11}, 16), bytes.Repeat([]byte{0x22}, 16)); err != nil {
		t.Fatal(err)
	}
	chunks, err := hostCipher.packChunks([]byte("AT+PING=74a8\r\n"), 64)
	if err != nil || len(chunks) != 1 {
		t.Fatalf("packChunks: %v", err)
	}
	t.Logf("VEC_Y=%s", yHex)
	t.Logf("VEC_X=%s", hostOut.XHex)
	t.Logf("VEC_CONF_H=%s", hostOut.ConfirmH)
	t.Logf("VEC_CONF_D=%s", confirmD)
	t.Logf("VEC_LTK=%s", hostOut.LTKHex)
	t.Logf("VEC_EPH_H=%s", hostAuth.EphHHex)
	t.Logf("VEC_CHUNK=%x", chunks[0])
}
