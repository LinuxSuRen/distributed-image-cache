package cluster

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/hashicorp/raft"
)

type tlsStreamLayer struct {
	listener  net.Listener
	advertise net.Addr
	client    *tls.Config
}

func newTLSTransport(bind, advertise, certFile, keyFile, caFile string) (*raft.NetworkTransport, error) {
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load raft tls certificate: %w", err)
	}
	roots, err := loadCertPool(caFile)
	if err != nil {
		return nil, err
	}
	serverConfig := &tls.Config{Certificates: []tls.Certificate{certificate}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS13}
	listener, err := tls.Listen("tcp", bind, serverConfig)
	if err != nil {
		return nil, fmt.Errorf("listen raft tls: %w", err)
	}
	clientConfig := &tls.Config{Certificates: []tls.Certificate{certificate}, RootCAs: roots, MinVersion: tls.VersionTLS13}
	layer := &tlsStreamLayer{listener: listener, advertise: parseAdvertise(advertise, listener.Addr()), client: clientConfig}
	return raft.NewNetworkTransport(layer, 3, 10*time.Second, nil), nil
}

func loadCertPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read raft tls ca: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("parse raft tls ca: no certificates found")
	}
	return pool, nil
}
func parseAdvertise(value string, fallback net.Addr) net.Addr {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	address, err := net.ResolveTCPAddr("tcp", value)
	if err != nil {
		return fallback
	}
	return address
}
func (s *tlsStreamLayer) Accept() (net.Conn, error) { return s.listener.Accept() }
func (s *tlsStreamLayer) Close() error              { return s.listener.Close() }
func (s *tlsStreamLayer) Addr() net.Addr            { return s.advertise }
func (s *tlsStreamLayer) Dial(address raft.ServerAddress, timeout time.Duration) (net.Conn, error) {
	host, _, err := net.SplitHostPort(string(address))
	if err != nil {
		host = string(address)
	}
	config := s.client.Clone()
	config.ServerName = host
	return tls.DialWithDialer(&net.Dialer{Timeout: timeout}, "tcp", string(address), config)
}
