package sub

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
)

func TestKnockControlIPKeepsTLSHostname(t *testing.T) {
	var expectedHost string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != expectedHost {
			t.Errorf("Host = %s, want %s", r.Host, expectedHost)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	controlIP := netip.MustParseAddr(endpoint.Hostname())
	port := endpoint.Port()
	expectedHost = net.JoinHostPort(server.Certificate().DNSNames[0], port)
	endpoint.Host = expectedHost

	client := knockHTTPAtIP(server.Client(), endpoint, controlIP)
	defer client.CloseIdleConnections()
	response, err := client.Get(endpoint.String())
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("HTTP status = %d", response.StatusCode)
	}

	endpoint.Host = net.JoinHostPort("wrong-name.invalid", port)
	wrong := knockHTTPAtIP(server.Client(), endpoint, controlIP)
	defer wrong.CloseIdleConnections()
	if response, err := wrong.Get(endpoint.String()); err == nil {
		response.Body.Close()
		t.Fatal("accepted the certificate for the wrong hostname")
	}
}
