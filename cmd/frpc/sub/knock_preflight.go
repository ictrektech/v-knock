package sub

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

const knockPreflightEnv = "KNOCK_HOST_PREFLIGHT_SOCKET"

func listenKnockPreflight(ctx context.Context, path string) (func(), error) {
	if !filepath.IsAbs(path) || os.Geteuid() != 0 {
		return nil, errors.New("host preflight requires a root-managed Unix socket")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("host preflight socket path is occupied")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /check", func(w http.ResponseWriter, r *http.Request) {
		check, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		if err := checkKnockHost(check); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: time.Second, WriteTimeout: 5 * time.Second,
		MaxHeaderBytes: 4096, BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close(); _ = listener.Close() }, nil
}

func checkKnockHostRelay() error {
	_, custom, err := knockRelayFile()
	if err != nil {
		return err
	}
	if !custom && os.Getenv("KNOCK_SESSION_RELAY") == "1" {
		return nil
	}
	_, _, err = loadKnockRelay()
	return err
}

func checkKnockHost(ctx context.Context) error {
	if err := checkKnockHostRelay(); err != nil {
		return err
	}
	if err := ensureKnockHostAccount(ctx); err != nil {
		return err
	}
	sshTarget := os.Getenv("KNOCK_SSH_TARGET")
	sshAddr, err := netip.ParseAddrPort(sshTarget)
	if err != nil || !sshAddr.Addr().IsLoopback() || sshAddr.Port() == 0 {
		return errors.New("the dedicated SSH listener is not configured")
	}
	webTarget := os.Getenv("KNOCK_WEB_TARGET")
	if webTarget == "" {
		webTarget = "127.0.0.1:1180"
	}
	webAddr, err := netip.ParseAddrPort(webTarget)
	if err != nil || webAddr.Port() != 1180 {
		return errors.New("the VOS endpoint is not configured")
	}
	dialer := &net.Dialer{Timeout: time.Second}
	for _, endpoint := range []netip.AddrPort{sshAddr, webAddr} {
		conn, err := dialer.DialContext(ctx, "tcp", endpoint.String())
		if err != nil {
			return err
		}
		_ = conn.Close()
	}
	return nil
}

func verifyKnockHost(ctx context.Context, path string) bool {
	if path == "" {
		return true
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
		DisableKeepAlives: true,
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: transport}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/check", nil)
	if err != nil {
		return false
	}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusNoContent
}

func knockHostSetupRequired(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}
