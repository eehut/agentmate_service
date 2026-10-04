package remote

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"agentmate/internal/securestore"
)

type Access struct {
	ServerID    string `json:"server_id"`
	Token       string `json:"token"`
	Certificate string `json:"certificate"`
	PrivateKey  string `json:"private_key"`
}
type AccessInfo struct {
	Port        string `json:"port"`
	Token       string `json:"token"`
	Fingerprint string `json:"fingerprint"`
}

func LoadAccess(path string) (Access, tls.Certificate, error) {
	var access Access
	err := securestore.Read(path, &access)
	if os.IsNotExist(err) {
		key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			return access, tls.Certificate{}, e
		}
		serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if e != nil {
			return access, tls.Certificate{}, e
		}
		now := time.Now()
		template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "AgentMate proxy endpoint"}, NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(5, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, e := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if e != nil {
			return access, tls.Certificate{}, e
		}
		rawKey, e := x509.MarshalPKCS8PrivateKey(key)
		if e != nil {
			return access, tls.Certificate{}, e
		}
		access = Access{ServerID: RandomID(), Token: RandomID(), Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: rawKey}))}
		err = securestore.Write(path, access)
	}
	if err != nil {
		return access, tls.Certificate{}, fmt.Errorf("load proxy access: %w", err)
	}
	if len(access.ServerID) != 64 || len(access.Token) != 64 {
		return access, tls.Certificate{}, fmt.Errorf("invalid proxy access configuration")
	}
	cert, err := tls.X509KeyPair([]byte(access.Certificate), []byte(access.PrivateKey))
	if err != nil {
		return access, cert, fmt.Errorf("load proxy certificate: %w", err)
	}
	return access, cert, nil
}
func DefaultAccessPath(home string) string { return filepath.Join(home, ".agentmate", "server.json") }
func Fingerprint(cert tls.Certificate) string {
	hash := sha256.Sum256(cert.Certificate[0])
	return hex.EncodeToString(hash[:])
}

func PinnedTLS(fingerprint string) (*tls.Config, error) {
	expected, err := hex.DecodeString(fingerprint)
	if err != nil || len(expected) != sha256.Size {
		return nil, fmt.Errorf("SHA-256 certificate fingerprint required")
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true, // Verification is replaced by an exact, out-of-band certificate pin.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return fmt.Errorf("server certificate missing")
			}
			cert := cs.PeerCertificates[0]
			hash := sha256.Sum256(cert.Raw)
			if !equal(hash[:], expected) {
				return fmt.Errorf("server certificate fingerprint mismatch")
			}
			now := time.Now()
			if now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
				return fmt.Errorf("server certificate outside validity period")
			}
			if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
				return fmt.Errorf("invalid self-signed certificate: %w", err)
			}
			return nil
		}}, nil
}
