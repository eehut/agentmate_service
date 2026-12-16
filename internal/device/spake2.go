package device

import (
	"crypto/ecdh"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sync"
)

// RFC 9382 Section 4 compressed P-256 points M and N.
const (
	spake2P256MHex = "02886e2f97ace46e55ba9dd7242579f2993b64e16ef3dcab95afd497333d8fa12f"
	spake2P256NHex = "03d8bbd6c639c62937b04d997f38c3770719c629d7014d49a24b4f98baa1292b49"
)

var (
	pinPattern     = regexp.MustCompile(`^[0-9]{6}$`)
	spake2Once     sync.Once
	spake2Mx       *big.Int
	spake2My       *big.Int
	spake2Nx       *big.Int
	spake2Ny       *big.Int
	spake2InitErr  error
	ErrAuthFailed  = errors.New("device authentication failed")
	ErrPairInvalid = errors.New("invalid pairing verification data")
)

func initSPAKE2Points() error {
	spake2Once.Do(func() {
		curve := elliptic.P256()
		mBytes, err := hex.DecodeString(spake2P256MHex)
		if err != nil {
			spake2InitErr = err
			return
		}
		nBytes, err := hex.DecodeString(spake2P256NHex)
		if err != nil {
			spake2InitErr = err
			return
		}
		spake2Mx, spake2My = elliptic.UnmarshalCompressed(curve, mBytes)
		spake2Nx, spake2Ny = elliptic.UnmarshalCompressed(curve, nBytes)
		if spake2Mx == nil || spake2Nx == nil {
			spake2InitErr = errors.New("invalid RFC 9382 P-256 generator points")
		}
	})
	return spake2InitErr
}

func ValidPinCode(code string) bool {
	return pinPattern.MatchString(code)
}

func deriveSPAKE2Scalar(code, serverID, deviceID, pairID string) (*big.Int, error) {
	if !ValidPinCode(code) || !validHex(serverID, 64) || !validHex(deviceID, 32) || !validHex(pairID, 32) {
		return nil, ErrPairInvalid
	}
	info := "agentmate-v2-w:" + serverID + ":" + deviceID + ":" + pairID
	okm, err := hkdf.Key(sha256.New, []byte(code), []byte("agentmate-v2-spake2-salt"), info, 48)
	if err != nil {
		return nil, fmt.Errorf("derive SPAKE2 scalar: %w", err)
	}
	n := elliptic.P256().Params().N
	nm1 := new(big.Int).Sub(n, big.NewInt(1))
	w := new(big.Int).SetBytes(okm)
	w.Mod(w, nm1)
	w.Add(w, big.NewInt(1))
	return w, nil
}

func randomP256Scalar(rng io.Reader) (*big.Int, error) {
	n := elliptic.P256().Params().N
	nm1 := new(big.Int).Sub(n, big.NewInt(1))
	k, err := rand.Int(rng, nm1)
	if err != nil {
		return nil, fmt.Errorf("generate P-256 scalar: %w", err)
	}
	return k.Add(k, big.NewInt(1)), nil
}

type SPAKE2HostOutput struct {
	XHex      string
	ConfirmH  string
	expectedD []byte
	LTK       []byte
	LTKHex    string
}

func (o *SPAKE2HostOutput) VerifyDeviceConfirm(confirmDHex string) bool {
	if o == nil || !validHex(confirmDHex, 64) {
		return false
	}
	got, err := hex.DecodeString(confirmDHex)
	if err != nil || len(got) != len(o.expectedD) {
		return false
	}
	return subtle.ConstantTimeCompare(got, o.expectedD) == 1
}

// ComputeSPAKE2Host executes the initiator side of RFC 9382 SPAKE2 over P-256.
func ComputeSPAKE2Host(code, serverID, deviceID, pairID, deviceYHex string) (*SPAKE2HostOutput, error) {
	return computeSPAKE2HostWithReader(rand.Reader, code, serverID, deviceID, pairID, deviceYHex)
}

func computeSPAKE2HostWithReader(rng io.Reader, code, serverID, deviceID, pairID, deviceYHex string) (*SPAKE2HostOutput, error) {
	if err := initSPAKE2Points(); err != nil {
		return nil, err
	}
	if !validHex(deviceYHex, 66) {
		return nil, ErrPairInvalid
	}
	yBytes, err := hex.DecodeString(deviceYHex)
	if err != nil {
		return nil, ErrPairInvalid
	}
	curve := elliptic.P256()
	yx, yy := elliptic.UnmarshalCompressed(curve, yBytes)
	if yx == nil {
		return nil, ErrPairInvalid
	}
	w, err := deriveSPAKE2Scalar(code, serverID, deviceID, pairID)
	if err != nil {
		return nil, err
	}
	xScalar, err := randomP256Scalar(rng)
	if err != nil {
		return nil, err
	}
	// X = x*G + w*M
	xGx, xGy := curve.ScalarBaseMult(xScalar.Bytes())
	wMx, wMy := curve.ScalarMult(spake2Mx, spake2My, w.Bytes())
	Xx, Xy := curve.Add(xGx, xGy, wMx, wMy)
	if Xx.Sign() == 0 && Xy.Sign() == 0 {
		return nil, ErrPairInvalid
	}
	xBytes := elliptic.MarshalCompressed(curve, Xx, Xy)

	// Z = x * (Y - w*N) = x * (Y + (n - w)*N)
	negW := new(big.Int).Sub(curve.Params().N, w)
	nwNx, nwNy := curve.ScalarMult(spake2Nx, spake2Ny, negW.Bytes())
	baseX, baseY := curve.Add(yx, yy, nwNx, nwNy)
	if baseX.Sign() == 0 && baseY.Sign() == 0 {
		return nil, ErrPairInvalid
	}
	Zx, Zy := curve.ScalarMult(baseX, baseY, xScalar.Bytes())
	if Zx.Sign() == 0 && Zy.Sign() == 0 {
		return nil, ErrPairInvalid
	}
	zBytes := elliptic.MarshalCompressed(curve, Zx, Zy)

	ltk, confirmH, confirmD, err := deriveSPAKE2Keys(serverID, deviceID, pairID, xBytes, yBytes, zBytes, w)
	if err != nil {
		return nil, err
	}
	return &SPAKE2HostOutput{
		XHex:      hex.EncodeToString(xBytes),
		ConfirmH:  hex.EncodeToString(confirmH),
		expectedD: confirmD,
		LTK:       ltk,
		LTKHex:    hex.EncodeToString(ltk),
	}, nil
}

func deriveSPAKE2Keys(serverID, deviceID, pairID string, xComp, yComp, zComp []byte, w *big.Int) (ltk, confirmH, confirmD []byte, err error) {
	var wFixed [32]byte
	w.FillBytes(wFixed[:])

	h := sha256.New()
	h.Write([]byte("agentmate-v2-spake2-tt\x00"))
	h.Write([]byte(serverID))
	h.Write([]byte{0})
	h.Write([]byte(deviceID))
	h.Write([]byte{0})
	h.Write([]byte(pairID))
	h.Write(xComp)
	h.Write(yComp)
	h.Write(zComp)
	h.Write(wFixed[:])
	th := h.Sum(nil)

	okm, err := hkdf.Key(sha256.New, th, []byte("agentmate-v2-pair-keys"), "ltk+confirm", 96)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("derive SPAKE2 keys: %w", err)
	}
	ltk = append([]byte(nil), okm[0:32]...)
	kConfirmH := okm[32:64]
	kConfirmD := okm[64:96]

	macH := hmac.New(sha256.New, kConfirmH)
	macH.Write([]byte("host:"))
	macH.Write(th)
	confirmH = macH.Sum(nil)

	macD := hmac.New(sha256.New, kConfirmD)
	macD.Write([]byte("device:"))
	macD.Write(th)
	confirmD = macD.Sum(nil)
	return ltk, confirmH, confirmD, nil
}

// AuthSession holds the ephemeral P-256 reconnection handshake state for a host.
type AuthSession struct {
	serverNonce string
	serverID    string
	deviceID    string
	ltk         []byte
	priv        *ecdh.PrivateKey
	ephHComp    []byte
	EphHHex     string
}

type SessionKeys struct {
	HostMAC string
	H2DKey  []byte
	D2HKey  []byte
}

func NewAuthSession(serverNonce, serverID, deviceID string, ltk []byte) (*AuthSession, error) {
	return newAuthSessionWithReader(rand.Reader, serverNonce, serverID, deviceID, ltk)
}

func newAuthSessionWithReader(rng io.Reader, serverNonce, serverID, deviceID string, ltk []byte) (*AuthSession, error) {
	if !validHex(serverNonce, 32) || !validHex(serverID, 64) || !validHex(deviceID, 32) || len(ltk) != 32 {
		return nil, errors.New("invalid authentication parameters")
	}
	priv, err := ecdh.P256().GenerateKey(rng)
	if err != nil {
		return nil, fmt.Errorf("generate ephemeral P-256 key: %w", err)
	}
	uncompressed := priv.PublicKey().Bytes() // 65 bytes: 0x04 || X(32) || Y(32)
	x := new(big.Int).SetBytes(uncompressed[1:33])
	y := new(big.Int).SetBytes(uncompressed[33:65])
	comp := elliptic.MarshalCompressed(elliptic.P256(), x, y)
	return &AuthSession{
		serverNonce: serverNonce,
		serverID:    serverID,
		deviceID:    deviceID,
		ltk:         append([]byte(nil), ltk...),
		priv:        priv,
		ephHComp:    comp,
		EphHHex:     hex.EncodeToString(comp),
	}, nil
}

func (s *AuthSession) Complete(ephDHex, macDHex string) (*SessionKeys, error) {
	if !validHex(ephDHex, 66) || !validHex(macDHex, 64) {
		return nil, ErrAuthFailed
	}
	ephDComp, err := hex.DecodeString(ephDHex)
	if err != nil {
		return nil, ErrAuthFailed
	}
	macDBytes, err := hex.DecodeString(macDHex)
	if err != nil {
		return nil, ErrAuthFailed
	}
	curve := elliptic.P256()
	dx, dy := elliptic.UnmarshalCompressed(curve, ephDComp)
	if dx == nil {
		return nil, ErrAuthFailed
	}
	uncompressed := elliptic.Marshal(curve, dx, dy)
	peerPub, err := ecdh.P256().NewPublicKey(uncompressed)
	if err != nil {
		return nil, ErrAuthFailed
	}
	sharedX, err := s.priv.ECDH(peerPub)
	if err != nil {
		return nil, ErrAuthFailed
	}

	h := sha256.New()
	h.Write([]byte("agentmate-v2-auth-tt\x00"))
	h.Write([]byte(s.serverNonce))
	h.Write([]byte{0})
	h.Write([]byte(s.serverID))
	h.Write([]byte{0})
	h.Write([]byte(s.deviceID))
	h.Write(s.ephHComp)
	h.Write(ephDComp)
	ath := h.Sum(nil)

	ikm := make([]byte, 0, 64)
	ikm = append(ikm, s.ltk...)
	ikm = append(ikm, sharedX...)

	okm, err := hkdf.Key(sha256.New, ikm, ath, "agentmate-v2-session", 96)
	if err != nil {
		return nil, fmt.Errorf("derive session keys: %w", err)
	}
	kMacD := okm[0:32]
	kMacH := okm[32:64]
	kH2D := append([]byte(nil), okm[64:80]...)
	kD2H := append([]byte(nil), okm[80:96]...)

	expectedMacD := hmac.New(sha256.New, kMacD)
	expectedMacD.Write([]byte("device-auth:"))
	expectedMacD.Write(ath)
	if subtle.ConstantTimeCompare(macDBytes, expectedMacD.Sum(nil)) != 1 {
		return nil, ErrAuthFailed
	}

	hostMac := hmac.New(sha256.New, kMacH)
	hostMac.Write([]byte("host-auth:"))
	hostMac.Write(ath)
	return &SessionKeys{
		HostMAC: hex.EncodeToString(hostMac.Sum(nil)),
		H2DKey:  kH2D,
		D2HKey:  kD2H,
	}, nil
}
