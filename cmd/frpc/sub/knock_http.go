package sub

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var loadKnockHTTP = sync.OnceValues(func() (*http.Client, error) {
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	path := knockManagedFile("KNOCK_API_CA_FILE")
	if path == "" {
		return client, nil
	}
	pem, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return client, nil
	}
	if err != nil {
		return nil, errors.New("cannot read the managed Knock CA certificate")
	}
	roots, err := x509.SystemCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("cannot load the managed Knock CA certificate")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	client.Transport = transport
	return client, nil
})

// A provisioned IP applies only to the HTTPS control URL. The request URL
// continues to carry the hostname for TLS validation and HTTP routing.
func knockHTTPForControl(base *url.URL) (*http.Client, func(), error) {
	client, err := loadKnockHTTP()
	if err != nil {
		return nil, nil, err
	}
	urlFile := knockManagedFile("KNOCK_API_URL_FILE")
	if urlFile == "" || base.Scheme != "https" {
		return client, func() {}, nil
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(urlFile), "control-ip"))
	if errors.Is(err, os.ErrNotExist) {
		return client, func() {}, nil
	}
	if err != nil {
		return nil, nil, errors.New("cannot read the managed Knock control IP")
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(string(raw)))
	if err != nil || ip.Zone() != "" {
		return nil, nil, errors.New("invalid managed Knock control IP")
	}
	configured := knockHTTPAtIP(client, base, ip)
	return configured, configured.CloseIdleConnections, nil
}

func knockHTTPAtIP(client *http.Client, base *url.URL, ip netip.Addr) *http.Client {
	port := base.Port()
	if port == "" {
		port = "443"
	}
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	direct := transport.(*http.Transport).Clone()
	direct.Proxy = nil
	dial := direct.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	origin := net.JoinHostPort(base.Hostname(), port)
	direct.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == origin {
			address = net.JoinHostPort(ip.String(), port)
		}
		return dial(ctx, network, address)
	}
	configured := *client
	configured.Transport = direct
	return &configured
}
