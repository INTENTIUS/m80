package tokens

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
)

// TLSConfig is for a listener that serves VM endpoints over HTTPS, as the
// service hands them out: https://<uuid>.lambda-microvm.<region>.on.aws/.
//
// The certificate is self-signed and minted in memory, so a client has to
// skip verification (curl -k), as KubeMicroVM's suite already does. For an
// endpoint-shaped name it covers *.lambda-microvm.<region>.on.aws, minted
// once per region on first use, so a client that checks the name against
// the certificate finds it matching whatever region it asked for. Any other
// name, or none, gets a certificate for localhost and the loopback addresses.
func TLSConfig() (*tls.Config, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	c := &certs{key: key, byName: map[string]*tls.Certificate{}}
	if _, err := c.get(""); err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return c.get(hello.ServerName)
		},
	}, nil
}

// certs caches one certificate per name it covers, all on one key.
type certs struct {
	key *ecdsa.PrivateKey

	mu     sync.Mutex
	byName map[string]*tls.Certificate
}

// CertificateName is the name the certificate presented for serverName
// covers: the region's wildcard for an endpoint host, localhost otherwise.
func CertificateName(serverName string) string {
	parts := strings.Split(strings.ToLower(strings.TrimSuffix(serverName, ".")), ".")
	if len(parts) == 5 && parts[0] != "" && parts[1] == "lambda-microvm" && parts[2] != "" &&
		parts[3] == "on" && parts[4] == "aws" {
		return "*.lambda-microvm." + parts[2] + ".on.aws"
	}
	return "localhost"
}

func (c *certs) get(serverName string) (*tls.Certificate, error) {
	name := CertificateName(serverName)
	c.mu.Lock()
	defer c.mu.Unlock()
	if cert, ok := c.byName[name]; ok {
		return cert, nil
	}
	cert, err := c.mint(name)
	if err != nil {
		return nil, err
	}
	c.byName[name] = cert
	return cert, nil
}

func (c *certs) mint(name string) (*tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name, Organization: []string{"m80 emulator, self-signed"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(1, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{name},
	}
	if name == "localhost" {
		tmpl.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &c.key.PublicKey, c.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: c.key, Leaf: leaf}, nil
}
